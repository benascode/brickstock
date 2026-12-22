package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"database/sql"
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
	"time"
)

const (
	maxInstruction = 1 << 30
	maxPage        = 20 << 20

	retryAfter = 6 * time.Hour
)

// States of the search for instructions. A set without a state is new.
const (
	searchPending = "pending"
	searchDone    = "done"
	searchNone    = "none" // the manufacturer has no instructions
	searchFailed  = "failed"
)

var errNotPDF = errors.New("not a PDF file")

// Instruction is a building instruction. All copies of a set share it.
type Instruction struct {
	ID        int64
	SetNum    string
	Title     string
	Extra     bool   // does not show how to build the set
	SourceURL string // empty for uploads
	File      string
	Size      int64
}

// Megabytes returns the size for the user.
func (i Instruction) Megabytes() string {
	return strings.Replace(fmt.Sprintf("%.1f MB", float64(i.Size)/1e6), ".", ",", 1)
}

// Instructions lists the instructions of a set.
func (s *Store) Instructions(ctx context.Context, setNum string) ([]Instruction, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, set_num, title, extra, source_url, file, size
		FROM instructions WHERE set_num = ? ORDER BY id`, setNum)
	return collect(rows, err, func(r *sql.Rows, i *Instruction) error {
		return r.Scan(&i.ID, &i.SetNum, &i.Title, &i.Extra, &i.SourceURL, &i.File, &i.Size)
	})
}

// Instruction returns one instruction.
func (s *Store) Instruction(ctx context.Context, id int64) (i Instruction, err error) {
	err = s.db.QueryRowContext(ctx, `SELECT id, set_num, title, extra, source_url, file, size
		FROM instructions WHERE id = ?`, id).Scan(&i.ID, &i.SetNum, &i.Title, &i.Extra, &i.SourceURL, &i.File, &i.Size)
	return i, dbError(err)
}

func (s *Store) addInstruction(ctx context.Context, i Instruction) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO instructions (set_num, title, extra, source_url, file, size)
		VALUES (?, ?, ?, ?, ?, ?)`, i.SetNum, i.Title, i.Extra, i.SourceURL, i.File, i.Size)
	return dbError(err)
}

// InstructionSearch returns the state of the search for a set.
func (s *Store) InstructionSearch(ctx context.Context, setNum string) (string, error) {
	var state string
	err := s.db.QueryRowContext(ctx, "SELECT state FROM instruction_searches WHERE set_num = ?", setNum).Scan(&state)
	if errors.Is(err, sql.ErrNoRows) {
		return searchPending, nil
	}
	return state, err
}

func (s *Store) setInstructionSearch(ctx context.Context, setNum, state string) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO instruction_searches (set_num, state, checked_at) VALUES (?, ?, ?)
		ON CONFLICT (set_num) DO UPDATE SET state = excluded.state, checked_at = excluded.checked_at`,
		setNum, state, time.Now().Unix())
	return err
}

// nextInstructionSearch returns a set of the inventory that is new, was
// requested or failed a while ago, or "" if there is none.
func (s *Store) nextInstructionSearch(ctx context.Context) (setNum string, err error) {
	err = s.db.QueryRowContext(ctx, `SELECT s.set_num FROM sets s
		LEFT JOIN instruction_searches i ON i.set_num = s.set_num
		WHERE i.state IS NULL OR i.state = 'pending' OR (i.state = 'failed' AND i.checked_at < ?)
		ORDER BY i.state = 'failed', s.id DESC LIMIT 1`, time.Now().Add(-retryAfter).Unix()).Scan(&setNum)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return setNum, err
}

// numberReused reports whether several sets have the number of setNum.
func (s *Store) numberReused(ctx context.Context, setNum string) (reused bool, err error) {
	number, _, _ := strings.Cut(setNum, "-")
	err = s.db.QueryRowContext(ctx, "SELECT count(*) > 1 FROM catalog_sets WHERE set_num GLOB ? || '-*'", number).Scan(&reused)
	return reused, err
}

// Library stores the building instructions as files.
type Library struct {
	store   *Store
	dir     string
	pageURL string // followed by the set number
	pdfURL  string // instructions must be below this address
	client  *http.Client
	wake    chan struct{}
	delay   time.Duration // between two downloads
}

func newLibrary(store *Store, data string) *Library {
	return &Library{
		store:   store,
		dir:     filepath.Join(data, "instructions"),
		pageURL: "https://www.lego.com/de-ch/service/building-instructions/",
		pdfURL:  "https://assets.prod.dbix.i.lego.com/pdf/",
		client:  &http.Client{Timeout: 30 * time.Minute, CheckRedirect: sameHost},
		wake:    make(chan struct{}, 1),
		delay:   2 * time.Second,
	}
}

// Wake tells Run to look for new work now.
func (l *Library) Wake() {
	select {
	case l.wake <- struct{}{}:
	default:
	}
}

// Run fetches the instructions of the sets in the inventory, one at a time.
func (l *Library) Run(ctx context.Context) {
	for ctx.Err() == nil {
		setNum, err := l.store.nextInstructionSearch(ctx)
		if err != nil && ctx.Err() == nil {
			slog.Error("cannot look for missing instructions", "error", err)
		}
		if setNum == "" {
			select {
			case <-ctx.Done():
			case <-l.wake:
			case <-time.After(time.Hour):
			}
			continue
		}
		state, err := l.Search(ctx, setNum)
		if ctx.Err() != nil {
			return // stays pending
		}
		if err != nil {
			slog.Warn("cannot fetch instructions, trying again later", "set", setNum, "error", err)
		}
		if err := l.store.setInstructionSearch(ctx, setNum, state); err != nil {
			slog.Error("cannot store the search result", "set", setNum, "error", err)
		}
		l.pause(ctx)
	}
}

func (l *Library) pause(ctx context.Context) {
	select {
	case <-ctx.Done():
	case <-time.After(l.delay):
	}
}

type link struct {
	title, url string
	extra      bool
}

var (
	pdfPattern      = regexp.MustCompile(`"pdfUrl":"([^"]+)"`)
	yearPattern     = regexp.MustCompile(`"setNumber":"[0-9]+","year":"([0-9]{4})"`)
	languagePattern = regexp.MustCompile(`_([A-Z]{2,4})_BI_`)
	setNumPattern   = regexp.MustCompile(`^([0-9]+)-[0-9]+$`)
)

// findLinks reads the instructions from the page of a set. Booklets in
// languages other than German and English are left out, found counts them too.
func findLinks(page []byte, prefix string) (links []link, found int) {
	seen := map[string]bool{}
	main, extra := 0, 0
	// Every part but the first starts with the value of this field.
	for _, part := range bytes.Split(page, []byte(`"isAdditionalInfoBooklet":`))[1:] {
		m := pdfPattern.FindSubmatch(part)
		if m == nil {
			continue
		}
		url := string(m[1])
		if !strings.HasPrefix(url, prefix) {
			continue
		}
		found++
		if seen[url] {
			continue
		}
		seen[url] = true
		language := ""
		if l := languagePattern.FindStringSubmatch(url); l != nil {
			language = l[1]
		}
		switch {
		case bytes.HasPrefix(part, []byte("false")):
			main++
			links = append(links, link{"Bauanleitung " + strconv.Itoa(main), url, false})
		case language == "DE" || language == "EN":
			links = append(links, link{"Zusatzheft " + language, url, true})
		case language == "":
			extra++
			links = append(links, link{"Zusatzheft " + strconv.Itoa(extra), url, true})
		}
	}
	return links, found
}

// sameSet reports whether the page belongs to this set. The manufacturer has
// used some numbers again for another set years later, but shows only one.
func (l *Library) sameSet(ctx context.Context, setNum string, page []byte) (bool, error) {
	reused, err := l.store.numberReused(ctx, setNum)
	if err != nil || !reused {
		return !reused, err
	}
	c, err := l.store.CatalogSet(ctx, setNum)
	if errors.Is(err, errNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	m := yearPattern.FindSubmatch(page)
	if m == nil {
		return false, nil
	}
	year, err := strconv.Atoi(string(m[1]))
	// The catalog and the manufacturer may disagree by a year.
	return year >= c.Year-1 && year <= c.Year+1, err
}

// Search looks for the instructions of a set at the manufacturer and stores
// the ones that are not there yet.
func (l *Library) Search(ctx context.Context, setNum string) (string, error) {
	m := setNumPattern.FindStringSubmatch(setNum)
	if m == nil {
		return searchNone, nil // books and gear have other numbers
	}
	page, err := get(ctx, l.client, l.pageURL+m[1], maxPage)
	if err != nil {
		return searchFailed, err
	}
	if ok, err := l.sameSet(ctx, setNum, page); err != nil {
		return searchFailed, err
	} else if !ok {
		return searchNone, nil
	}
	links, found := findLinks(page, l.pdfURL)
	if found == 0 {
		if bytes.Contains(page, []byte(l.pdfURL)) {
			return searchFailed, errors.New("the page has instructions in an unknown format")
		}
		return searchNone, nil
	}
	known, err := l.store.Instructions(ctx, setNum)
	if err != nil {
		return searchFailed, err
	}
	have := map[string]bool{}
	for _, i := range known {
		_, err := os.Stat(l.path(i))
		if i.SourceURL != "" && errors.Is(err, fs.ErrNotExist) {
			// The file was lost: load it again.
			if err := l.Delete(ctx, i); err != nil {
				return searchFailed, err
			}
			continue
		}
		have[i.SourceURL] = true
	}
	var failed error
	for _, link := range links {
		if have[link.url] {
			continue
		}
		l.pause(ctx)
		if ctx.Err() != nil {
			return searchFailed, ctx.Err()
		}
		failed = errors.Join(failed, l.download(ctx, setNum, link))
	}
	if failed != nil {
		return searchFailed, failed
	}
	return searchDone, nil
}

func (l *Library) download(ctx context.Context, setNum string, from link) error {
	res, err := request(ctx, l.client, from.url)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if err := l.Add(ctx, Instruction{SetNum: setNum, Title: from.title, Extra: from.extra, SourceURL: from.url}, res.Body); err != nil {
		return fmt.Errorf("%s: %w", from.url, err)
	}
	return nil
}

// Add stores a PDF file. The database entry comes last, so it never points to
// an incomplete file.
func (l *Library) Add(ctx context.Context, i Instruction, r io.Reader) (err error) {
	head := make([]byte, 5)
	if _, err := io.ReadFull(r, head); err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) {
		return err
	}
	if string(head) != "%PDF-" {
		return errNotPDF
	}
	if err := os.MkdirAll(l.dir, 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(l.dir, ".tmp-*")
	if err != nil {
		return err
	}
	path := f.Name()
	defer func() {
		if err != nil {
			err = errors.Join(err, os.Remove(path))
		}
	}()
	i.Size, err = io.Copy(f, io.MultiReader(bytes.NewReader(head), io.LimitReader(r, maxInstruction)))
	if err == nil && i.Size > maxInstruction {
		err = fmt.Errorf("larger than %d bytes", maxInstruction)
	}
	if err == nil {
		err = f.Sync()
	}
	if err = errors.Join(err, f.Close()); err != nil {
		return err
	}
	i.File = rand.Text() + ".pdf"
	final := l.path(i)
	if err = os.Rename(path, final); err != nil {
		return err
	}
	path = final
	return l.store.addInstruction(ctx, i)
}

func (l *Library) path(i Instruction) string { return filepath.Join(l.dir, i.File) }

// Delete removes an instruction and its file.
func (l *Library) Delete(ctx context.Context, i Instruction) error {
	if err := changed(l.store.db.ExecContext(ctx, "DELETE FROM instructions WHERE id = ?", i.ID)); err != nil {
		return err
	}
	if err := os.Remove(l.path(i)); !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

// Clean removes what an interrupted download or upload left behind.
func (l *Library) Clean() error {
	files, err := os.ReadDir(l.dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	for _, f := range files {
		if strings.HasPrefix(f.Name(), ".tmp-") {
			err = errors.Join(err, os.Remove(filepath.Join(l.dir, f.Name())))
		}
	}
	return err
}

// Handlers

func (s *server) showInstruction(w http.ResponseWriter, r *http.Request, _ *User) error {
	id, err := pathID(r)
	if err != nil {
		return err
	}
	i, err := s.store.Instruction(r.Context(), id)
	if err != nil {
		return err
	}
	f, err := os.Open(s.library.path(i))
	if errors.Is(err, fs.ErrNotExist) {
		slog.Error("file of an instruction is missing", "set", i.SetNum, "file", i.File)
		return userError{http.StatusNotFound, "Die Datei fehlt auf dem Server. Suche sie beim Set nochmals."}
	}
	if err != nil {
		return err
	}
	defer f.Close()
	// The page policy would block the PDF viewer of some browsers.
	w.Header().Set("Content-Security-Policy", "frame-ancestors 'none'")
	w.Header().Set("Content-Type", "application/pdf")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`inline; filename="%s-%d.pdf"`, safeFileName(i.SetNum), i.ID))
	http.ServeContent(w, r, "", time.Time{}, f)
	return nil
}

func safeFileName(setNum string) string {
	if !safeSetNum.MatchString(setNum) {
		return "set"
	}
	return setNum
}

// setOf returns the set of the path /sets/{id}/...
func (s *server) setOf(r *http.Request) (Set, error) {
	id, err := pathID(r)
	if err != nil {
		return Set{}, err
	}
	return s.store.Set(r.Context(), id)
}

func (s *server) searchInstructions(w http.ResponseWriter, r *http.Request, _ *User) error {
	v, err := s.setOf(r)
	if err != nil {
		return err
	}
	if err := s.store.setInstructionSearch(r.Context(), v.SetNum, searchPending); err != nil {
		return err
	}
	s.library.Wake()
	return redirect(w, r, v.URL())
}

func (s *server) uploadInstruction(w http.ResponseWriter, r *http.Request, _ *User) error {
	v, err := s.setOf(r)
	if err != nil {
		return err
	}
	// Large files take longer than the timeout for normal requests.
	if err := http.NewResponseController(w).SetReadDeadline(time.Now().Add(30 * time.Minute)); err != nil {
		return err
	}
	form, err := r.MultipartReader()
	if err != nil {
		return badRequest("Das Formular ist unvollständig.")
	}
	// Stream the file: a parsed form would keep it in memory.
	part, err := form.NextPart()
	if err != nil || part.FormName() != "file" {
		return badRequest("Wähle eine PDF-Datei.")
	}
	err = s.library.Add(r.Context(), Instruction{SetNum: v.SetNum, Title: uploadTitle(part.FileName())}, part)
	var tooLarge *http.MaxBytesError
	switch {
	case errors.Is(err, errNotPDF):
		return badRequest("Das ist keine PDF-Datei.")
	case errors.As(err, &tooLarge):
		return userError{http.StatusRequestEntityTooLarge, "Die Datei ist zu gross. Erlaubt ist 1 GB."}
	case errors.Is(err, io.ErrUnexpectedEOF):
		return badRequest("Der Upload wurde unterbrochen.")
	case err != nil:
		return err
	}
	return redirect(w, r, v.URL())
}

func uploadTitle(file string) string {
	title := strings.TrimSpace(strings.TrimSuffix(file, filepath.Ext(file)))
	title = strings.ToValidUTF8(title, "")
	if title == "" {
		return "Eigene Datei"
	}
	if runes := []rune(title); len(runes) > 100 {
		title = string(runes[:100])
	}
	return title
}

func (s *server) deleteInstruction(w http.ResponseWriter, r *http.Request, _ *User) error {
	v, err := s.setOf(r)
	if err != nil {
		return err
	}
	id, err := strconv.ParseInt(r.PathValue("instruction"), 10, 64)
	if err != nil {
		return errNotFound
	}
	i, err := s.store.Instruction(r.Context(), id)
	if err != nil {
		return err
	}
	if i.SetNum != v.SetNum {
		return errNotFound
	}
	if err := s.library.Delete(r.Context(), i); err != nil {
		return err
	}
	return redirect(w, r, v.URL())
}
