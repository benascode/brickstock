package app

import (
	"bytes"
	"compress/gzip"
	"context"
	"database/sql"
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	catalogURL     = "https://cdn.rebrickable.com/media/downloads/"
	catalogMaxAge  = 7 * 24 * time.Hour
	catalogMinAge  = 24 * time.Hour // the source allows one download a day
	maxCatalogFile = 512 << 20
	maxImage       = 10 << 20
)

var errTooSoon = errors.New("catalog was updated less than a day ago")

// Catalog keeps a local copy of the public set catalog and the set images, so
// the app works without internet access.
type Catalog struct {
	store    *Store
	baseURL  string // of the catalog files
	imageURL string // images must be below this address
	images   string
	client   *http.Client
	mu       sync.Mutex // held while the catalog files are replaced or read
	files    string     // folder of the catalog files
	pictures string
	broken   map[string]time.Time // pictures that could not be used
	delay    time.Duration        // between two pictures
	wake     chan struct{}
}

func sameHost(req *http.Request, via []*http.Request) error {
	if first := via[0].URL; len(via) > 5 || req.URL.Scheme != first.Scheme || req.URL.Host != first.Host {
		return fmt.Errorf("redirect to %s refused", req.URL.Redacted())
	}
	return nil
}

func newCatalog(store *Store, data string) *Catalog {
	return &Catalog{
		store:    store,
		baseURL:  catalogURL,
		imageURL: "https://cdn.rebrickable.com/",
		images:   filepath.Join(data, "images"),
		files:    filepath.Join(data, "catalog"),
		pictures: filepath.Join(data, "pictures"),
		broken:   map[string]time.Time{},
		delay:    100 * time.Millisecond,
		wake:     make(chan struct{}, 1),
		client:   &http.Client{Timeout: 2 * time.Minute, CheckRedirect: sameHost},
	}
}

// Run updates the catalog when it is old and fetches missing images.
func (c *Catalog) Run(ctx context.Context) {
	for {
		wait := time.Hour
		updated, err := c.UpdatedAt(ctx)
		if err == nil && time.Since(updated) > catalogMaxAge {
			err = c.Update(ctx)
		}
		if err != nil && !errors.Is(err, errTooSoon) && ctx.Err() == nil {
			slog.Warn("catalog update failed, trying again later", "error", err)
			wait = 10 * time.Minute
		}
		if err := c.completeFiles(ctx); err != nil && ctx.Err() == nil {
			slog.Warn("cannot download the catalog files, trying again later", "error", err)
			wait = 10 * time.Minute
		} else if err := c.ImportParts(ctx); err != nil && ctx.Err() == nil {
			slog.Warn("cannot import part lists, trying again later", "error", err)
			wait = 10 * time.Minute
		}
		c.fetchMissingImages(ctx)
		c.fetchPictures(ctx)
		select {
		case <-ctx.Done():
			return
		case <-c.wake:
		case <-time.After(wait):
		}
	}
}

// Wake tells Run that there is a new set.
func (c *Catalog) Wake() {
	select {
	case c.wake <- struct{}{}:
	default:
	}
}

// UpdatedAt returns the time of the last update, or the zero time.
func (c *Catalog) UpdatedAt(ctx context.Context) (time.Time, error) {
	v, err := c.store.meta(ctx, "catalog_updated_at")
	if err != nil || v == "" {
		return time.Time{}, err
	}
	return time.Parse(time.RFC3339, v)
}

// Update replaces the catalog with the current one.
func (c *Catalog) Update(ctx context.Context) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if t, err := c.UpdatedAt(ctx); err != nil {
		return err
	} else if time.Since(t) < catalogMinAge {
		return errTooSoon
	}

	// Download everything first: the transaction must not wait for the network.
	themes := map[string][2]string{} // id: name, parent
	if err := c.refreshFiles(ctx); err != nil {
		return err
	}
	err := c.readCSV("themes", func(r []string) error {
		themes[r[0]] = [2]string{r[1], r[2]}
		return nil
	})
	if err != nil {
		return err
	}
	var sets []CatalogSet
	err = c.readCSV("sets", func(r []string) error {
		year, err1 := strconv.Atoi(r[2])
		parts, err2 := strconv.Atoi(r[4])
		if err := errors.Join(err1, err2); err != nil {
			return err
		}
		if _, ok := themes[r[3]]; !ok {
			return fmt.Errorf("unknown theme %q", r[3])
		}
		sets = append(sets, CatalogSet{SetNum: r[0], Name: r[1], Year: year, Theme: themeName(themes, r[3]), NumParts: parts, ImgURL: r[5]})
		return nil
	})
	if err != nil {
		return err
	}
	if len(sets) == 0 {
		return errors.New("the downloaded catalog is empty")
	}

	err = c.store.tx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, "DELETE FROM catalog_sets"); err != nil {
			return err
		}
		ins, err := tx.PrepareContext(ctx, `INSERT INTO catalog_sets
			(set_num, name, year, theme, num_parts, img_url) VALUES (?, ?, ?, ?, ?, ?)`)
		if err != nil {
			return err
		}
		defer ins.Close()
		for _, s := range sets {
			if _, err := ins.ExecContext(ctx, s.SetNum, s.Name, s.Year, s.Theme, s.NumParts, s.ImgURL); err != nil {
				return fmt.Errorf("set %s: %w", s.SetNum, err)
			}
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO meta (key, value) VALUES ('catalog_updated_at', ?)
			ON CONFLICT (key) DO UPDATE SET value = excluded.value`, time.Now().UTC().Format(time.RFC3339))
		return err
	})
	if err == nil {
		slog.Info("catalog updated", "sets", len(sets))
	}
	return err
}

// themeName joins a theme with its parents: "Technic / Competition".
func themeName(themes map[string][2]string, id string) string {
	name := themes[id][0]
	for depth := 0; depth < 5; depth++ {
		id = themes[id][1]
		if id == "" {
			break
		}
		name = themes[id][0] + " / " + name
	}
	return name
}

// request sends a GET request. Every status but 200 is an error.
func request(ctx context.Context, client *http.Client, url string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "brickstock")
	res, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	if res.StatusCode != http.StatusOK {
		return nil, errors.Join(fmt.Errorf("get %s: %s", url, res.Status), res.Body.Close())
	}
	return res, nil
}

func get(ctx context.Context, client *http.Client, url string, limit int64) ([]byte, error) {
	res, err := request(ctx, client, url)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	data, err := io.ReadAll(io.LimitReader(res.Body, limit+1))
	if err == nil && int64(len(data)) > limit {
		err = fmt.Errorf("get %s: larger than %d bytes", url, limit)
	}
	return data, err
}

// catalogFiles belong together: the part lists of a set are spread over
// several files. They stay on disk because they are too large for the
// database, ImportParts copies the lists of the sets in the inventory.
var catalogFiles = []string{
	"themes", "sets", "inventories", "inventory_minifigs", "inventory_parts", "parts", "colors", "minifigs", "elements",
}

// catalogColumns are the columns the app reads, in the order readCSV passes
// them on.
var catalogColumns = map[string][]string{
	"themes":             {"id", "name", "parent_id"},
	"sets":               {"set_num", "name", "year", "theme_id", "num_parts", "img_url"},
	"inventories":        {"id", "version", "set_num"},
	"inventory_minifigs": {"inventory_id", "fig_num", "quantity"},
	"inventory_parts":    {"inventory_id", "part_num", "color_id", "quantity", "is_spare", "img_url"},
	"parts":              {"part_num", "name"},
	"colors":             {"id", "name", "rgb"},
	"minifigs":           {"fig_num", "name", "img_url"},
	"elements":           {"element_id", "part_num", "color_id"},
}

func csvPath(dir, name string) string { return filepath.Join(dir, name+".csv.gz") }

func isFile(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular()
}

// checkCSV makes sure that the app can use a file before it replaces the old
// one. Reading everything also checks the checksum at the end.
func checkCSV(name string, data []byte) error {
	rows := 0
	err := parseCSV(name, bytes.NewReader(data), func(r []string) error {
		rows++
		for i, column := range catalogColumns[name] {
			switch column {
			case "version", "year", "num_parts", "quantity":
				if _, err := strconv.Atoi(r[i]); err != nil {
					return err
				}
			}
		}
		return nil
	})
	if err == nil && rows == 0 {
		err = errors.New("no entries")
	}
	return err
}

// refreshFiles downloads all catalog files and then replaces the old ones, so
// that readers never see files of different days. After a failure it goes on
// with the files it already has.
func (c *Catalog) refreshFiles(ctx context.Context) error {
	staging := c.files + ".new"
	if err := os.MkdirAll(staging, 0o700); err != nil {
		return err
	}
	for _, name := range catalogFiles {
		path := csvPath(staging, name)
		if info, err := os.Stat(path); err == nil && time.Since(info.ModTime()) < catalogMinAge {
			continue
		}
		data, err := get(ctx, c.client, c.baseURL+name+".csv.gz", maxCatalogFile)
		if err != nil {
			return err
		}
		if err := checkCSV(name, data); err != nil {
			return fmt.Errorf("%s is damaged: %w", name, err)
		}
		if err := writeFile(path, data); err != nil {
			return err
		}
	}
	old := c.files + ".old"
	if err := os.RemoveAll(old); err != nil {
		return err
	}
	if err := os.Rename(c.files, old); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if err := os.Rename(staging, c.files); err != nil {
		return errors.Join(err, os.Rename(old, c.files))
	}
	return os.RemoveAll(old)
}

// completeFiles downloads the catalog files if an older version of the app has
// not stored all of them.
func (c *Catalog) completeFiles(ctx context.Context) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, name := range catalogFiles {
		if !isFile(csvPath(c.files, name)) {
			return c.refreshFiles(ctx)
		}
	}
	return nil
}

// readCSV reads a catalog file and calls row with its catalogColumns.
func (c *Catalog) readCSV(name string, row func([]string) error) error {
	f, err := os.Open(csvPath(c.files, name))
	if err != nil {
		return err
	}
	defer f.Close()
	return parseCSV(name, f, row)
}

func parseCSV(name string, file io.Reader, row func([]string) error) error {
	columns := catalogColumns[name]
	zr, err := gzip.NewReader(file)
	if err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}
	limited := &io.LimitedReader{R: zr, N: maxCatalogFile}
	r := csv.NewReader(limited)
	r.ReuseRecord = true
	header, err := r.Read()
	if err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}
	position := map[string]int{}
	for i, h := range header {
		position[h] = i
	}
	index := make([]int, len(columns))
	for i, col := range columns {
		p, ok := position[col]
		if !ok {
			return fmt.Errorf("%s: column %s is missing", name, col)
		}
		index[i] = p
	}
	values := make([]string, len(columns))
	for {
		rec, err := r.Read()
		if errors.Is(err, io.EOF) {
			if limited.N == 0 {
				return fmt.Errorf("%s: larger than %d bytes", name, maxCatalogFile)
			}
			return nil
		}
		if err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
		for i, p := range index {
			values[i] = rec[p]
		}
		if err := row(values); err != nil {
			line, _ := r.FieldPos(0)
			return fmt.Errorf("%s line %d: %w", name, line, err)
		}
	}
}

var safeSetNum = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)

// ImagePath returns the file of a set image, or "" for an unusable number.
func (c *Catalog) ImagePath(setNum string) string {
	if !safeSetNum.MatchString(setNum) {
		return ""
	}
	return filepath.Join(c.images, setNum+".img")
}

// FetchImage stores the image of a set unless it is there already.
func (c *Catalog) FetchImage(ctx context.Context, s CatalogSet) error {
	path := c.ImagePath(s.SetNum)
	if path == "" || s.ImgURL == "" {
		return nil
	}
	if _, err := os.Stat(path); err == nil {
		return nil
	}
	return c.fetchImage(ctx, s.ImgURL, path)
}

func (c *Catalog) fetchImage(ctx context.Context, url, path string) error {
	if !strings.HasPrefix(url, c.imageURL) {
		return fmt.Errorf("unexpected image address %q", url)
	}
	data, err := get(ctx, c.client, url, maxImage)
	if err != nil {
		return err
	}
	switch t := http.DetectContentType(data); t {
	case "image/jpeg", "image/png", "image/webp", "image/gif":
	default:
		return fmt.Errorf("%s is not an image but %s", url, t)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	return writeFile(path, data)
}

// writeFile writes through a temporary file, so readers never see half of it.
func writeFile(path string, data []byte) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".tmp-*")
	if err != nil {
		return err
	}
	_, err = f.Write(data)
	err = errors.Join(err, f.Close())
	if err == nil {
		err = os.Rename(f.Name(), path)
	}
	if err != nil {
		return errors.Join(err, os.Remove(f.Name()))
	}
	return nil
}

func (c *Catalog) fetchMissingImages(ctx context.Context) {
	sets, err := c.store.Sets(ctx, Filter{})
	if err != nil {
		slog.Warn("cannot list sets", "error", err)
		return
	}
	for _, s := range sets {
		if ctx.Err() != nil {
			return
		}
		if err := c.FetchImage(ctx, s.CatalogSet); err != nil {
			slog.Warn("cannot fetch image", "set", s.SetNum, "error", err)
		}
	}
}
