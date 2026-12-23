package app

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// Part is a position of the part list of a set. A part that occurs in a
// minifigure and elsewhere in the set has a position for each.
type Part struct {
	ID       int64
	Fig      string // number of the minifigure, or empty
	FigName  string
	PartNum  string
	Name     string
	Color    string
	RGB      string
	Quantity int
	ImgURL   string
	Ordered  int // pieces on their way
	Counted  bool
	Found    int // valid if Counted
}

// Missing returns how many pieces are known to be missing.
func (p Part) Missing() int {
	if !p.Counted {
		return 0
	}
	return p.Quantity - p.Found
}

// State is open, complete or missing.
func (p Part) State() string {
	switch {
	case !p.Counted:
		return "open"
	case p.Missing() > 0:
		return "missing"
	}
	return "complete"
}

// PictureURL returns the address of the local picture.
func (p Part) PictureURL() string { return "/pictures/" + pictureKey(p.ImgURL) }

// Fig is a minifigure of a set.
type Fig struct {
	Num, Name, ImgURL string
	Quantity          int
	Parts             []Part
}

// PictureURL returns the address of the local picture.
func (f Fig) PictureURL() string { return "/pictures/" + pictureKey(f.ImgURL) }

// Progress sums up the count of a set, in pieces.
type Progress struct {
	Total   int `json:"total"`
	Counted int `json:"counted"`
	Missing int `json:"missing"`
}

func (p *Progress) add(part Part) {
	p.Total += part.Quantity
	if part.Counted {
		p.Counted += part.Quantity
		p.Missing += part.Missing()
	}
}

// PartsImported reports whether the part list of a set is there.
func (s *Store) PartsImported(ctx context.Context, setNum string) (ok bool, err error) {
	err = s.db.QueryRow(ctx, "SELECT EXISTS (SELECT 1 FROM part_imports WHERE set_num = $1)", setNum).Scan(&ok)
	return ok, err
}

const selectParts = `SELECT p.id, p.fig_num, coalesce(f.name, ''), p.part_num, p.name, p.color, p.rgb, p.quantity, p.img_url,
	(SELECT coalesce(sum(i.quantity), 0) FROM order_items i WHERE i.set_id = s.id AND i.part_id = p.id AND NOT i.received),
	c.found IS NOT NULL, coalesce(c.found, 0)
	FROM sets s JOIN set_parts p ON p.set_num = s.set_num
	LEFT JOIN set_figs f ON f.set_num = p.set_num AND f.fig_num = p.fig_num
	LEFT JOIN part_counts c ON c.set_id = s.id AND c.part_id = p.id `

func scanPart(r pgx.Rows, p *Part) error {
	return r.Scan(&p.ID, &p.Fig, &p.FigName, &p.PartNum, &p.Name, &p.Color, &p.RGB, &p.Quantity, &p.ImgURL, &p.Ordered, &p.Counted, &p.Found)
}

// Parts lists the parts of a physical set with its counts.
func (s *Store) Parts(ctx context.Context, setID int64) ([]Part, error) {
	rows, err := s.db.Query(ctx, selectParts+"WHERE s.id = $1 ORDER BY p.color, p.name, p.id", setID)
	return collect(rows, err, scanPart)
}

// Figs lists the minifigures of a set, without their parts.
func (s *Store) Figs(ctx context.Context, setNum string) ([]Fig, error) {
	rows, err := s.db.Query(ctx, `SELECT fig_num, name, img_url, quantity FROM set_figs
		WHERE set_num = $1 ORDER BY name, fig_num`, setNum)
	return collect(rows, err, func(r pgx.Rows, f *Fig) error { return r.Scan(&f.Num, &f.Name, &f.ImgURL, &f.Quantity) })
}

// CountPart stores how many pieces of a position are there, at most the
// quantity of the position. A number below 0 makes it open again. It fails with
// errCounted if the count is not the one that the person has seen (empty: open),
// so nobody overwrites the count of somebody else.
func (s *Store) CountPart(ctx context.Context, setID, partID int64, found int, seen string) error {
	return s.tx(ctx, func(tx pgx.Tx) error { // one after the other
		var quantity int
		var now string
		if err := tx.QueryRow(ctx, `SELECT p.quantity, coalesce(c.found::text, '')
			FROM sets s JOIN set_parts p ON p.set_num = s.set_num
			LEFT JOIN part_counts c ON c.set_id = s.id AND c.part_id = p.id
			WHERE s.id = $1 AND p.id = $2`, setID, partID).Scan(&quantity, &now); err != nil {
			return dbError(err)
		}
		wanted := ""
		if found >= 0 {
			found = min(found, quantity)
			wanted = strconv.Itoa(found)
		}
		switch {
		case now == wanted: // two people with the same number agree
			return nil
		case now != seen:
			return errCounted
		case wanted == "":
			_, err := tx.Exec(ctx, "DELETE FROM part_counts WHERE set_id = $1 AND part_id = $2", setID, partID)
			return err
		}
		_, err := tx.Exec(ctx, `INSERT INTO part_counts (set_id, part_id, found) VALUES ($1, $2, $3)
			ON CONFLICT (set_id, part_id) DO UPDATE SET found = excluded.found`, setID, partID, found)
		return err
	})
}

// CountRest marks all open positions as complete. With fig or color only those
// of the minifigure or color.
func (s *Store) CountRest(ctx context.Context, setID int64, fig, color string) error {
	_, err := s.exec(ctx, `INSERT INTO part_counts (set_id, part_id, found)
		SELECT s.id, p.id, p.quantity FROM sets s JOIN set_parts p ON p.set_num = s.set_num
		WHERE s.id = $1 AND ($2 = '' OR p.fig_num = $2) AND ($3 = '' OR p.color = $3)
		ON CONFLICT (set_id, part_id) DO NOTHING`, setID, fig, color)
	return err
}

// ResetCount makes all positions of a set open again.
func (s *Store) ResetCount(ctx context.Context, setID int64) error {
	_, err := s.exec(ctx, "DELETE FROM part_counts WHERE set_id = $1", setID)
	return err
}

// setsWithoutParts returns the numbers of sets whose part list is missing. A
// list that was not in the catalog is looked for again after each update.
func (s *Store) setsWithoutParts(ctx context.Context) ([]string, error) {
	rows, err := s.db.Query(ctx, `SELECT DISTINCT set_num FROM sets
		WHERE set_num NOT IN (SELECT set_num FROM part_imports) OR (
			set_num NOT IN (SELECT set_num FROM set_parts)
			AND (SELECT imported_at FROM part_imports i WHERE i.set_num = sets.set_num)
				< (SELECT value::timestamptz FROM meta WHERE key = 'catalog_updated_at'))`)
	return collect(rows, err, func(r pgx.Rows, n *string) error { return r.Scan(n) })
}

// pictures returns the addresses of all part and minifigure pictures.
func (s *Store) pictures(ctx context.Context) ([]string, error) {
	rows, err := s.db.Query(ctx, `SELECT img_url FROM set_figs WHERE img_url <> '' AND set_num IN (SELECT set_num FROM sets)
		UNION SELECT img_url FROM set_parts WHERE img_url <> '' AND set_num IN (SELECT set_num FROM sets)`)
	return collect(rows, err, func(r pgx.Rows, u *string) error { return r.Scan(u) })
}

type partKey struct{ fig, part, color string }

type partList struct {
	parts map[partKey]*Part
	figs  map[string]*Fig
}

// ImportParts copies the part lists of new sets from the catalog files. A
// copy keeps the counts valid when the catalog changes.
func (c *Catalog) ImportParts(ctx context.Context) error {
	setNums, err := c.store.setsWithoutParts(ctx)
	if err != nil || len(setNums) == 0 {
		return err
	}
	lists := map[string]*partList{}
	for _, n := range setNums {
		lists[n] = &partList{map[partKey]*Part{}, map[string]*Fig{}}
	}

	// A set or minifigure can have several inventories, the first one counts.
	type inventory struct {
		id      string
		version int
	}
	first := map[string]inventory{}
	err = c.readCSV("inventories", func(r []string) error {
		if lists[r[2]] == nil && !strings.HasPrefix(r[2], "fig-") {
			return nil
		}
		version, err := strconv.Atoi(r[1])
		if old, ok := first[r[2]]; !ok || version < old.version {
			first[r[2]] = inventory{r[0], version}
		}
		return err
	})
	if err != nil {
		return err
	}

	// use says where the parts of an inventory belong.
	type use struct {
		list  *partList
		fig   string
		times int
	}
	uses := map[string][]use{}
	for _, n := range setNums {
		if inv, ok := first[n]; ok {
			uses[inv.id] = []use{{lists[n], "", 1}}
		}
	}
	figInventories := map[string][]use{}
	err = c.readCSV("inventory_minifigs", func(r []string) error {
		for _, u := range uses[r[0]] {
			quantity, err := strconv.Atoi(r[2])
			if err != nil {
				return err
			}
			u.list.figs[r[1]] = &Fig{Num: r[1], Name: r[1], Quantity: quantity}
			id := first[r[1]].id
			figInventories[id] = append(figInventories[id], use{u.list, r[1], quantity})
		}
		return nil
	})
	if err != nil {
		return err
	}
	for id, u := range figInventories {
		uses[id] = append(uses[id], u...)
	}

	err = c.readCSV("inventory_parts", func(r []string) error {
		if r[4] == "True" {
			return nil
		}
		for _, u := range uses[r[0]] {
			quantity, err := strconv.Atoi(r[3])
			if err != nil {
				return err
			}
			key := partKey{u.fig, r[1], r[2]}
			p := u.list.parts[key]
			if p == nil {
				p = &Part{Name: r[1], Color: r[2], ImgURL: r[5]}
				u.list.parts[key] = p
			}
			p.Quantity += quantity * u.times
		}
		return nil
	})
	if err != nil {
		return err
	}
	if err := c.namePartLists(lists); err != nil {
		return err
	}
	if err := c.store.savePartLists(ctx, lists); err != nil {
		return err
	}
	slog.Info("part lists imported", "sets", len(lists))
	return nil
}

// namePartLists fills in the names of parts, colors and minifigures.
func (c *Catalog) namePartLists(lists map[string]*partList) error {
	parts, colors, figs := map[string][]*Part{}, map[string][]*Part{}, map[string][]*Fig{}
	for _, l := range lists {
		for k, p := range l.parts {
			parts[k.part] = append(parts[k.part], p)
			colors[k.color] = append(colors[k.color], p)
		}
		for n, f := range l.figs {
			figs[n] = append(figs[n], f)
		}
	}
	return errors.Join(
		c.readCSV("parts", func(r []string) error {
			for _, p := range parts[r[0]] {
				p.Name = r[1]
			}
			return nil
		}),
		c.readCSV("colors", func(r []string) error {
			for _, p := range colors[r[0]] {
				p.Color, p.RGB = r[1], r[2]
			}
			return nil
		}),
		c.readCSV("minifigs", func(r []string) error {
			for _, f := range figs[r[0]] {
				f.Name, f.ImgURL = r[1], r[2]
			}
			return nil
		}),
	)
}

func (s *Store) savePartLists(ctx context.Context, lists map[string]*partList) error {
	return s.tx(ctx, func(tx pgx.Tx) error {
		for setNum, l := range lists {
			// An earlier import may have found minifigures but no parts.
			if _, err := tx.Exec(ctx, "DELETE FROM set_figs WHERE set_num = $1", setNum); err != nil {
				return err
			}
			for _, f := range l.figs {
				if _, err := tx.Exec(ctx, `INSERT INTO set_figs (set_num, fig_num, name, img_url, quantity)
					VALUES ($1, $2, $3, $4, $5)`, setNum, f.Num, f.Name, f.ImgURL, f.Quantity); err != nil {
					return err
				}
			}
			for k, p := range l.parts {
				if _, err := tx.Exec(ctx, `INSERT INTO set_parts
					(set_num, fig_num, part_num, color_id, name, color, rgb, img_url, quantity)
					VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)`, setNum, k.fig, k.part, k.color,
					p.Name, p.Color, p.RGB, p.ImgURL, p.Quantity); err != nil {
					return fmt.Errorf("set %s part %s: %w", setNum, k.part, err)
				}
			}
			if _, err := tx.Exec(ctx, `INSERT INTO part_imports (set_num, imported_at) VALUES ($1, now())
				ON CONFLICT (set_num) DO UPDATE SET imported_at = excluded.imported_at`,
				setNum); err != nil {
				return err
			}
		}
		return nil
	})
}

// Pictures of parts are shared between sets, so they are stored by address.

func pictureKey(url string) string {
	sum := sha256.Sum256([]byte(url))
	return hex.EncodeToString(sum[:16])
}

func (c *Catalog) picturePath(key string) string { return filepath.Join(c.pictures, key+".img") }

// fetchPictures loads missing pictures until there is other work.
func (c *Catalog) fetchPictures(ctx context.Context) {
	urls, err := c.store.pictures(ctx)
	if err != nil {
		if ctx.Err() == nil {
			slog.Warn("cannot list pictures", "error", err)
		}
		return
	}
	failed := 0
	for _, u := range urls {
		if ctx.Err() != nil || len(c.wake) > 0 {
			return
		}
		path := c.picturePath(pictureKey(u))
		if _, err := os.Stat(path); err == nil || time.Since(c.broken[u]) < catalogMinAge {
			continue
		}
		err := c.fetchImage(ctx, u, path)
		var offline *url.Error
		var disk *fs.PathError
		if errors.As(err, &offline) || errors.As(err, &disk) {
			if ctx.Err() == nil {
				slog.Warn("cannot load pictures, trying again later", "error", err)
			}
			return
		}
		if err != nil { // only this picture is bad
			c.broken[u] = time.Now()
			failed++
		}
		select {
		case <-ctx.Done():
		case <-time.After(c.delay):
		}
	}
	if failed > 0 {
		slog.Warn("some pictures could not be loaded", "count", failed)
	}
}

// Handlers

var pictureKeyPattern = regexp.MustCompile(`^[0-9a-f]{32}$`)

func (s *server) picture(w http.ResponseWriter, r *http.Request, _ *User) error {
	key := r.PathValue("key")
	if !pictureKeyPattern.MatchString(key) {
		return errNotFound
	}
	return serveImage(w, r, s.catalog.picturePath(key))
}

type partsData struct {
	Set      Set
	Ready    bool
	Show     string
	Color    string
	Shows    []option
	Colors   []partColor
	Progress Progress
	Figs     []Fig
	Parts    []Part // the ones outside of minifigures
}

// partColor is a color of a set, so that everybody can count another one.
type partColor struct {
	Name, RGB string
	Open      int // pieces that are not counted yet
}

var shows = []option{{"", "All"}, {"open", "Open"}, {"missing", "Missing"}}

func (s *server) listParts(w http.ResponseWriter, r *http.Request, u *User) error {
	v, err := s.setOf(r)
	if err != nil {
		return err
	}
	d := partsData{Set: v, Show: r.FormValue("show"), Color: r.FormValue("color"), Shows: shows}
	if d.Ready, err = s.store.PartsImported(r.Context(), v.SetNum); err != nil {
		return err
	}
	figs, err := s.store.Figs(r.Context(), v.SetNum)
	if err != nil {
		return err
	}
	parts, err := s.store.Parts(r.Context(), v.ID)
	if err != nil {
		return err
	}
	ofFig := map[string][]Part{}
	for _, p := range parts {
		d.Progress.add(p)
		if n := len(d.Colors); n == 0 || d.Colors[n-1].Name != p.Color { // sorted by color
			d.Colors = append(d.Colors, partColor{Name: p.Color, RGB: p.RGB})
		}
		if !p.Counted {
			d.Colors[len(d.Colors)-1].Open += p.Quantity
		}
		if (d.Show == "" || p.State() == d.Show) && (d.Color == "" || p.Color == d.Color) {
			ofFig[p.Fig] = append(ofFig[p.Fig], p)
		}
	}
	d.Parts = ofFig[""]
	for _, f := range figs {
		if f.Parts = ofFig[f.Num]; len(f.Parts) > 0 {
			d.Figs = append(d.Figs, f)
		}
	}
	return s.render(w, r, u, http.StatusOK, "parts", translate(languageOf(r, u), "Parts:")+" "+v.Name, d)
}

func (s *server) progress(ctx context.Context, setID int64) (Progress, error) {
	c, err := s.countOf(ctx, setID)
	return c.Progress, err
}

// count is the state of a set for the script of the page. Several people can
// count at the same time, so it has everything, not only the own change.
type count struct {
	Progress Progress       `json:"progress"`
	Open     map[string]int `json:"open"`               // color: pieces that are not counted yet
	Found    map[int64]int  `json:"found"`              // position: pieces, only what is counted
	Conflict bool           `json:"conflict,omitempty"` // not saved, somebody else has counted the part
}

func (s *server) countOf(ctx context.Context, setID int64) (count, error) {
	c := count{Open: map[string]int{}, Found: map[int64]int{}}
	parts, err := s.store.Parts(ctx, setID)
	for _, p := range parts {
		c.Progress.add(p)
		if p.Counted {
			c.Found[p.ID] = p.Found
			c.Open[p.Color] += 0
		} else {
			c.Open[p.Color] += p.Quantity
		}
	}
	return c, err
}

func (s *server) sendCount(w http.ResponseWriter, r *http.Request, setID int64, conflict bool) error {
	c, err := s.countOf(r.Context(), setID)
	if err != nil {
		return err
	}
	c.Conflict = conflict
	w.Header().Set("Content-Type", "application/json")
	if conflict {
		w.WriteHeader(http.StatusConflict)
	}
	return json.NewEncoder(w).Encode(c)
}

// showCount tells an open page what the others have counted.
func (s *server) showCount(w http.ResponseWriter, r *http.Request, _ *User) error {
	v, err := s.setOf(r)
	if err != nil {
		return err
	}
	return s.sendCount(w, r, v.ID, false)
}

// countPart stores a count. The script of the page asks for JSON and updates
// the page itself, without it the browser returns to the same position.
func (s *server) countPart(w http.ResponseWriter, r *http.Request, _ *User) error {
	v, err := s.setOf(r)
	if err != nil {
		return err
	}
	partID, err := strconv.ParseInt(r.PathValue("part"), 10, 64)
	if err != nil {
		return errNotFound
	}
	value := strings.TrimSpace(r.FormValue("found"))
	if all := r.FormValue("all"); all != "" {
		value = all
	}
	if value == "" && !r.PostForm.Has("found") {
		return badRequest("A number is missing.")
	}
	found := -1
	if value != "" {
		if found, err = strconv.Atoi(value); err != nil || found < 0 {
			return badRequest("Enter a number of 0 or more.")
		}
	}
	err = s.store.CountPart(r.Context(), v.ID, partID, found, r.PostForm.Get("seen"))
	script := r.Header.Get("Accept") == "application/json"
	if script && errors.Is(err, errCounted) {
		return s.sendCount(w, r, v.ID, true)
	}
	if err != nil {
		return err
	}
	if !script {
		return redirect(w, r, partsURL(v, r)+"#p"+strconv.FormatInt(partID, 10))
	}
	return s.sendCount(w, r, v.ID, false)
}

// partsURL returns to the part list with the filter that was active.
func partsURL(v Set, r *http.Request) string {
	show := r.FormValue("show")
	if label(shows, show) == "" {
		show = ""
	}
	return partsLink(v, show, r.FormValue("color"))
}

func partsLink(v Set, show, color string) string {
	q := url.Values{}
	if show != "" {
		q.Set("show", show)
	}
	if color != "" {
		q.Set("color", color)
	}
	if len(q) == 0 {
		return v.URL() + "/parts"
	}
	return v.URL() + "/parts?" + q.Encode()
}

func (s *server) countFig(w http.ResponseWriter, r *http.Request, _ *User) error {
	v, err := s.setOf(r)
	if err != nil {
		return err
	}
	if err := s.store.CountRest(r.Context(), v.ID, r.PathValue("fig"), r.FormValue("color")); err != nil {
		return err
	}
	return redirect(w, r, partsURL(v, r))
}

func (s *server) countRest(w http.ResponseWriter, r *http.Request, _ *User) error {
	v, err := s.setOf(r)
	if err != nil {
		return err
	}
	if err := s.store.CountRest(r.Context(), v.ID, "", r.FormValue("color")); err != nil {
		return err
	}
	return redirect(w, r, partsURL(v, r))
}

func (s *server) resetCount(w http.ResponseWriter, r *http.Request, _ *User) error {
	v, err := s.setOf(r)
	if err != nil {
		return err
	}
	if err := s.store.ResetCount(r.Context(), v.ID); err != nil {
		return err
	}
	return redirect(w, r, v.URL()+"/parts")
}

type missingSet struct {
	Set    Set
	Pieces int
	Parts  []Part
}

func (s *server) listMissing(w http.ResponseWriter, r *http.Request, u *User) error {
	sets, err := s.store.Sets(r.Context(), Filter{Missing: true})
	if err != nil {
		return err
	}
	var list []missingSet
	for _, v := range sets {
		parts, err := s.store.Parts(r.Context(), v.ID)
		if err != nil {
			return err
		}
		m := missingSet{Set: v}
		for _, p := range parts {
			if p.Missing() > 0 {
				m.Pieces += p.Missing()
				m.Parts = append(m.Parts, p)
			}
		}
		list = append(list, m)
	}
	return s.render(w, r, u, http.StatusOK, "missing", "Missing parts", list)
}
