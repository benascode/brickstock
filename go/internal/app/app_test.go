package app

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"mime/multipart"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/iotest"
	"time"

	"github.com/jackc/pgx/v5"
)

const testPassword = "correct horse"

var testFiles = map[string]string{
	"themes": "id,name,parent_id\n1,Technic,\n2,Racing,1\n",
	"sets": "set_num,name,year,theme_id,num_parts,img_url\n" +
		"100-1,\"Car, red\",1999,2,50,IMAGE/100.png\n" +
		"1000-1,100% Crane,2001,1,900,\n" +
		"300-1,Old,1981,1,10,\n300-2,New,2000,1,20,\n",
	"inventories":        "id,version,set_num\n9,2,100-1\n1,1,100-1\n2,1,1000-1\n3,1,fig-1\n",
	"inventory_minifigs": "inventory_id,fig_num,quantity\n1,fig-1,2\n",
	"inventory_parts": "inventory_id,part_num,color_id,quantity,is_spare,img_url\n" +
		"1,3001,4,3,False,IMAGE/100.png\n1,3001,4,1,True,IMAGE/100.png\n1,973,0,1,False,\n" +
		"3,973,0,1,False,\n9,3001,4,99,False,\n",
	"parts":    "part_num,name\n3001,\"Brick 2 x 4\"\n973,Torso\n",
	"colors":   "id,name,rgb\n4,Red,C91A09\n0,Black,05131D\n",
	"elements": "element_id,part_num,color_id\n300121,3001,4\n6000001,3001,4\n",
	"minifigs": "fig_num,name,img_url\nfig-1,Driver,IMAGE/100.png\n",
}

type app struct {
	*server
	url       string
	dir       string
	setupCode string
}

// newStore returns a new, empty database on the server of TEST_DATABASE_URL.
func newStore(t *testing.T) *Store {
	t.Helper()
	server := os.Getenv("TEST_DATABASE_URL")
	if server == "" {
		t.Fatal("set TEST_DATABASE_URL to a PostgreSQL server where databases can be created")
	}
	admin, err := pgx.Connect(t.Context(), server)
	if err != nil {
		t.Fatal(err)
	}
	name := "test_" + strings.ToLower(rand.Text())
	t.Cleanup(func() {
		if _, err := admin.Exec(context.Background(), "DROP DATABASE IF EXISTS "+name+" WITH (FORCE)"); err != nil {
			t.Error(err)
		}
		_ = admin.Close(context.Background())
	})
	if _, err := admin.Exec(t.Context(), "CREATE DATABASE "+name); err != nil {
		t.Fatal(err)
	}
	u, err := url.Parse(server)
	if err != nil {
		t.Fatal(err)
	}
	u.Path = "/" + name
	store, err := openStore(t.Context(), u.String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(store.Close)
	return store
}

func (a *app) exec(t *testing.T, sql string) {
	t.Helper()
	if _, err := a.store.db.Exec(t.Context(), sql); err != nil {
		t.Fatal(err)
	}
}

func newApp(t *testing.T) *app {
	t.Helper()
	dir := t.TempDir()
	store := newStore(t)
	if err := store.Migrate(t.Context()); err != nil {
		t.Fatal(err)
	}

	mux := http.NewServeMux()
	source := httptest.NewServer(mux)
	t.Cleanup(source.Close)
	for name, content := range testFiles {
		mux.HandleFunc("/"+name+".csv.gz", func(w http.ResponseWriter, _ *http.Request) {
			zw := gzip.NewWriter(w)
			_, _ = io.WriteString(zw, strings.ReplaceAll(content, "IMAGE", source.URL))
			_ = zw.Close()
		})
	}
	mux.HandleFunc("/damaged/", func(w http.ResponseWriter, _ *http.Request) {
		var buf bytes.Buffer
		zw := gzip.NewWriter(&buf)
		_, _ = io.WriteString(zw, "id,name,parent_id\n1,Technic,\n")
		_ = zw.Close()
		_, _ = w.Write(buf.Bytes()[:buf.Len()-6])
	})
	mux.HandleFunc("/changed/", func(w http.ResponseWriter, _ *http.Request) {
		zw := gzip.NewWriter(w)
		_, _ = io.WriteString(zw, "number,title\n1,Technic\n")
		_ = zw.Close()
	})
	mux.Handle("/moved.png", http.RedirectHandler("http://localhost:1/x.png", http.StatusFound))
	mux.HandleFunc("/100.png", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("\x89PNG\r\n\x1a\nimage"))
	})
	catalog := newCatalog(store, dir)
	catalog.baseURL = source.URL + "/"
	catalog.imageURL = source.URL + "/"
	if err := catalog.Update(t.Context()); err != nil {
		t.Fatal(err)
	}

	library := newLibrary(store, dir)
	library.pageURL = source.URL + "/page/"
	library.pdfURL = source.URL + "/pdf/"
	library.delay = 0
	mux.HandleFunc("/page/100", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `<h1 data-test="page-heading" class="x">Burg &amp; Drache</h1>`)
		for _, f := range []string{"false/1.pdf", "false/2.pdf", "true/100_DE_BI_x.pdf", "true/100_ZHCN_BI_x.pdf", "false/1.pdf"} {
			kind, name, _ := strings.Cut(f, "/")
			_, _ = fmt.Fprintf(w, `{"isAdditionalInfoBooklet":%s,"pdf":{"pdfUrl":"%s/pdf/%s"}}`, kind, source.URL, name)
		}
		_, _ = io.WriteString(w, `{"isAdditionalInfoBooklet":false,"pdf":{"pdfUrl":"https://evil.example/pdf/3.pdf"}}`)
	})
	mux.HandleFunc("/page/200", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = fmt.Fprintf(w, `"isAdditionalInfoBooklet":true,"pdf":null "isAdditionalInfoBooklet":false,"pdfUrl":"%[1]s/pdf/broken.pdf"
			"isAdditionalInfoBooklet":false,"pdfUrl":"%[1]s/pdf/good.pdf"`, source.URL)
	})
	mux.HandleFunc("/page/300", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = fmt.Fprintf(w, `"setNumber":"300","year":"2000","isAdditionalInfoBooklet":true,"pdfUrl":"%s/pdf/300_DE_BI_x.pdf"`, source.URL)
	})
	mux.HandleFunc("/page/1000", func(http.ResponseWriter, *http.Request) {})
	mux.HandleFunc("/pdf/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/pdf/broken.pdf" {
			http.NotFound(w, r)
			return
		}
		_, _ = io.WriteString(w, "%PDF-1.7 "+r.URL.Path) //nolint:gosec // G705: test server
	})

	s, err := newServer(store, catalog, library, dir, false)
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(s.Handler())
	t.Cleanup(ts.Close)
	code, err := store.SetupCode(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return &app{s, ts.URL, dir, code}
}

type browser struct {
	t   *testing.T
	c   http.Client
	url string
}

func (a *app) browser(t *testing.T) *browser {
	jar, _ := cookiejar.New(nil)
	return &browser{t, http.Client{Jar: jar, Transport: germanBrowser{}}, a.url}
}

// germanBrowser asks for German pages: that covers the translation too.
type germanBrowser struct{}

func (germanBrowser) RoundTrip(r *http.Request) (*http.Response, error) {
	if _, ok := r.Header["Accept-Language"]; !ok {
		r = r.Clone(r.Context())
		r.Header.Set("Accept-Language", "de")
	}
	return http.DefaultTransport.RoundTrip(r)
}

// do sends a request, follows redirects and returns the final page.
func (b *browser) do(want int, method, path string, form ...string) string {
	b.t.Helper()
	v := url.Values{}
	for pair := range slices.Chunk(form, 2) {
		v.Add(pair[0], pair[1])
	}
	req, err := http.NewRequest(method, b.url+path, strings.NewReader(v.Encode()))
	if err != nil {
		b.t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	res, err := b.c.Do(req)
	if err != nil {
		b.t.Fatal(err)
	}
	defer res.Body.Close()
	body, _ := io.ReadAll(res.Body)
	if res.StatusCode != want {
		b.t.Fatalf("%s %s: status %d, want %d\n%s", method, path, res.StatusCode, want, body)
	}
	return string(body)
}

func mustContain(t *testing.T, body string, parts ...string) {
	t.Helper()
	for _, p := range parts {
		if !strings.Contains(body, p) {
			t.Errorf("%q is missing in:\n%s", p, body)
		}
	}
}

func (a *app) admin(t *testing.T) *browser {
	t.Helper()
	b := a.browser(t)
	b.do(200, "POST", "/setup", "code", a.setupCode, "name", "Anna", "password", testPassword)
	return b
}

func TestSetup(t *testing.T) {
	a := newApp(t)
	b := a.browser(t)
	mustContain(t, b.do(200, "GET", "/"), "Einrichtungscode")
	b.do(400, "POST", "/setup", "code", "WRONG", "name", "Eve", "password", testPassword)
	b.do(400, "POST", "/setup", "code", a.setupCode, "name", "Anna", "password", "short")
	mustContain(t, b.do(200, "POST", "/setup", "code", a.setupCode, "name", "Anna", "password", testPassword), "Verwaltung")

	// The code is useless as soon as there is an account.
	other := a.browser(t)
	mustContain(t, other.do(200, "POST", "/setup", "code", a.setupCode, "name", "Eve", "password", testPassword), "Anmelden")
	if n, _ := a.store.CountUsers(t.Context()); n != 1 {
		t.Errorf("%d accounts, want 1", n)
	}
}

func TestSetsAndLocations(t *testing.T) {
	a := newApp(t)
	b := a.admin(t)
	b.do(200, "POST", "/locations", "name", "Keller")
	b.do(409, "POST", "/locations", "name", "keller")
	b.do(200, "POST", "/locations", "name", "Übungsraum")
	b.do(409, "POST", "/locations", "name", "übungsraum")
	b.do(200, "POST", "/locations/3/delete") // the refused one has used up number 2
	b.do(400, "POST", "/locations", "name", "  ")
	b.do(200, "POST", "/locations", "name", "Kinderzimmer")

	mustContain(t, b.do(200, "GET", "/add?q=100"), "Car, red", "Technic / Racing", "100% Crane")
	if strings.Contains(b.do(200, "GET", "/add?q=100%25"), "Car, red") {
		t.Error("% must not be a wildcard")
	}
	b.do(400, "GET", "/?q="+strings.Repeat("x", 300))
	b.do(404, "POST", "/add/999-1", "condition", "built")
	b.do(400, "POST", "/add/100-1", "condition", "broken")
	b.do(400, "POST", "/add/100-1", "condition", "built", "location", "77")
	mustContain(t, b.do(200, "POST", "/add/100-1", "condition", "built", "location", "1", "notes", "<b>top</b>"),
		"Car, red", "&lt;b&gt;top&lt;/b&gt;")
	// Every set only once. The search and the form lead to the one that is there.
	mustContain(t, b.do(409, "POST", "/add/100-1", "condition", "sealed"), "Dieses Set ist schon im Inventar.")
	mustContain(t, b.do(200, "GET", "/add?q=100"), `href="/sets/2"`, "Schon im Inventar", `href="/add/1000-1"`)
	if page := b.do(200, "GET", "/add/100-1"); !strings.Contains(page, `href="/sets/2"`) || strings.Contains(page, `name="condition"`) {
		t.Error("the form of a set that is there must only lead to it")
	}
	a.copySet(t, "sealed")
	mustContain(t, b.do(200, "GET", "/"), "2 Sets, 100 Teile")
	mustContain(t, b.do(200, "GET", "/?location=1"), "1 Set,")
	mustContain(t, b.do(200, "GET", "/?location=-1&condition=sealed"), "1 Set,")
	mustContain(t, b.do(200, "GET", "/images/100-1"), "<svg") // until the worker has loaded it
	a.catalog.fetchMissingImages(t.Context())
	if got := b.do(200, "GET", "/images/100-1"); !strings.HasPrefix(got, "\x89PNG") {
		t.Errorf("unexpected image %q", got)
	}
	b.do(404, "GET", "/images/..%2Fbrickstock.db")

	// A location with sets needs a destination for them.
	b.do(409, "POST", "/locations/1/delete")
	b.do(409, "POST", "/locations/1/delete", "move_to", "1")
	b.do(409, "POST", "/locations/1/delete", "move_to", "77")
	b.do(200, "POST", "/locations/1/delete", "move_to", "5")
	mustContain(t, b.do(200, "GET", "/?location=5"), "1 Set,")
	b.do(200, "POST", "/locations/5", "name", "Estrich")
	mustContain(t, b.do(200, "GET", "/"), "Estrich · Gebaut")

	b.do(200, "POST", "/sets/2", "condition", "disassembled")
	mustContain(t, b.do(200, "GET", "/"), "Kein Standort · Zerlegt")
	b.do(200, "POST", "/sets/2/delete")
	b.do(404, "GET", "/sets/2")
	b.do(200, "POST", "/locations/5/delete")

	// PostgreSQL does not store these.
	for _, text := range []string{"a\x00b", "a\xffb"} {
		b.do(400, "POST", "/locations", "name", text)
		b.do(400, "GET", "/?q="+url.QueryEscape(text))
	}
}

func TestRoles(t *testing.T) {
	a := newApp(t)
	admin := a.admin(t)
	admin.do(200, "POST", "/add/100-1", "condition", "built")
	admin.do(200, "POST", "/admin/users", "name", "Kim", "role", "viewer", "password", testPassword)
	admin.do(200, "POST", "/admin/users", "name", "Max", "role", "editor", "password", testPassword)
	admin.do(409, "POST", "/admin/users", "name", "KIM", "role", "viewer", "password", testPassword)

	viewer, editor, guest := a.browser(t), a.browser(t), a.browser(t)
	viewer.do(200, "POST", "/login", "name", "Kim", "password", testPassword)
	editor.do(200, "POST", "/login", "name", "Max", "password", testPassword)

	viewer.do(200, "GET", "/sets/1")
	editor.do(200, "POST", "/sets/1", "condition", "sealed")
	for _, p := range []string{"/add/100-1", "/sets/1", "/sets/1/delete", "/locations", "/locations/1", "/locations/1/delete",
		"/sets/1/instructions/search", "/sets/1/instructions/upload", "/sets/1/instructions/1/delete", "/sets/1/count", "/sets/1/reset",
		"/orders", "/order/retry", "/orders/1/items", "/orders/1/unavailable", "/orders/1/delete"} {
		viewer.do(403, "POST", p, "condition", "built", "name", "x")
	}
	for _, p := range []string{"/admin/catalog", "/admin/users", "/admin/users/1/role", "/admin/users/1/password", "/admin/users/1/delete"} {
		viewer.do(403, "POST", p)
		editor.do(403, "POST", p)
	}
	for _, p := range []string{"/", "/sets/1", "/images/100-1", "/instructions/1", "/sets/1/parts", "/missing", "/order", "/orders", "/orders/1", "/locations", "/admin", "/admin/backup", "/account"} {
		mustContain(t, guest.do(200, "GET", p), `autocomplete="current-password"`)
	}

	// The last admin stays, and changes end sessions at once.
	admin.do(409, "POST", "/admin/users/1/role", "role", "viewer")
	admin.do(409, "POST", "/admin/users/1/delete")
	admin.do(200, "POST", "/admin/users/2/password", "password", "another password")
	mustContain(t, viewer.do(200, "GET", "/"), "<h1>Anmelden</h1>")
	admin.do(200, "POST", "/admin/users/3/delete")
	mustContain(t, editor.do(200, "GET", "/"), "<h1>Anmelden</h1>")
}

func TestLogin(t *testing.T) {
	a := newApp(t)
	b := a.admin(t)
	b.do(400, "POST", "/account", "current", "wrong", "password", "another password")
	b.do(200, "POST", "/account", "current", testPassword, "password", "another password")
	mustContain(t, b.do(200, "POST", "/logout"), "<h1>Anmelden</h1>")
	mustContain(t, b.do(200, "GET", "/"), "<h1>Anmelden</h1>")
	b.do(200, "POST", "/login", "name", "anna", "password", "another password")

	guest := a.browser(t)
	for range maxFailures {
		guest.do(401, "POST", "/login", "name", "Anna", "password", testPassword)
	}
	guest.do(429, "POST", "/login", "name", "ANNA", "password", "another password")
	guest.do(401, "POST", "/login", "name", "Nobody", "password", testPassword)
}

func TestPasswordChangeDuringLogin(t *testing.T) {
	a := newApp(t)
	a.admin(t)
	u, err := a.store.Authenticate(t.Context(), "Anna", testPassword)
	if err != nil {
		t.Fatal(err)
	}
	if err := a.store.SetPassword(t.Context(), u.ID, "", "another password"); err != nil {
		t.Fatal(err)
	}
	if _, err := a.store.NewSession(t.Context(), u); !errors.Is(err, errNotFound) {
		t.Errorf("session with the old password: %v", err)
	}
	if err := a.store.SetPassword(t.Context(), u.ID, u.hash, testPassword); !errors.Is(err, errNotFound) {
		t.Errorf("change based on the old password: %v", err)
	}
}

func TestBrokenForm(t *testing.T) {
	a := newApp(t)
	b := a.admin(t)
	b.do(200, "POST", "/add/100-1", "condition", "built", "notes", "keep")
	b.do(400, "POST", "/sets/1", "condition", "built", "notes", strings.Repeat("x", maxForm))
	res, err := b.c.Post(a.url+"/sets/1", "application/x-www-form-urlencoded", strings.NewReader("condition=built&notes=%zz"))
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusBadRequest {
		t.Errorf("status %d, want 400", res.StatusCode)
	}
	mustContain(t, b.do(200, "GET", "/sets/1"), "keep")
}

func TestCrossOrigin(t *testing.T) {
	a := newApp(t)
	req, _ := http.NewRequest(http.MethodPost, a.url+"/logout", nil)
	req.Header.Set("Origin", "https://evil.example")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusForbidden {
		t.Errorf("status %d, want 403", res.StatusCode)
	}
}

func TestCheckCSV(t *testing.T) {
	for content, want := range map[string]string{
		"id,version,set_num\n1,1,100-1\n": "",
		"id,version,set_num\n1,x,100-1\n": "invalid syntax",
		"id,version,set_num\n":            "no entries",
	} {
		var buf bytes.Buffer
		zw := gzip.NewWriter(&buf)
		_, _ = io.WriteString(zw, content)
		_ = zw.Close()
		err := checkCSV("inventories", buf.Bytes())
		if want == "" && err != nil || want != "" && (err == nil || !strings.Contains(err.Error(), want)) {
			t.Errorf("%q: %v, want %q", content, err, want)
		}
	}
}

func TestCatalogUpdate(t *testing.T) {
	a := newApp(t)
	if err := a.catalog.Update(t.Context()); !errors.Is(err, errTooSoon) {
		t.Errorf("second update: %v, want errTooSoon", err)
	}
	// A failed update keeps the old catalog.
	old := time.Now().Add(-48 * time.Hour).UTC().Format(time.RFC3339)
	a.exec(t, "UPDATE meta SET value = '"+old+"' WHERE key = 'catalog_updated_at'")
	good := a.catalog.baseURL
	a.catalog.baseURL = good + "damaged/"
	if err := a.catalog.Update(t.Context()); err == nil || !strings.Contains(err.Error(), "damaged") {
		t.Errorf("damaged download: %v", err)
	}
	a.catalog.baseURL = good + "missing/"
	if err := a.catalog.Update(t.Context()); err == nil {
		t.Error("an update without files must fail")
	}
	a.catalog.baseURL = good + "changed/"
	if err := a.catalog.Update(t.Context()); err == nil || !strings.Contains(err.Error(), "column id is missing") {
		t.Errorf("unknown format: %v", err)
	}
	if !isFile(csvPath(a.catalog.files, "sets")) {
		t.Error("a failed update must keep the old files")
	}
	if _, err := a.store.CatalogSet(t.Context(), "100-1"); err != nil {
		t.Error(err)
	}
	// An admin can ask the worker for an update, but not for a second one.
	b := a.admin(t)
	mustContain(t, b.do(200, "POST", "/admin/catalog"), "läuft gerade")
	a.catalog.baseURL = good
	if !a.catalog.Work(t.Context()) {
		t.Error("the requested update failed")
	}
	if strings.Contains(b.do(200, "GET", "/admin"), "läuft gerade") {
		t.Error("the request is still there")
	}
	b.do(409, "POST", "/admin/catalog")
	if err := a.catalog.FetchImage(t.Context(), CatalogSet{SetNum: "5-1", ImgURL: "http://169.254.169.254/x"}); err == nil {
		t.Error("images from other hosts must be refused")
	}
	err := a.catalog.FetchImage(t.Context(), CatalogSet{SetNum: "5-1", ImgURL: a.catalog.imageURL + "moved.png"})
	if err == nil || !strings.Contains(err.Error(), "refused") {
		t.Errorf("redirect to another host: %v", err)
	}
}

func TestMigrate(t *testing.T) {
	s := newStore(t)
	if err := s.checkVersion(t.Context()); err == nil {
		t.Error("the app must not start without tables")
	}
	for range 2 {
		if err := s.Migrate(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.checkVersion(t.Context()); err != nil {
		t.Error(err)
	}

	// Data from the first version stays.
	old := newStore(t)
	err := pgx.BeginFunc(t.Context(), old.db, func(tx pgx.Tx) error {
		if err := migrateTo(t.Context(), tx, 1); err != nil {
			return err
		}
		_, err := tx.Exec(t.Context(), "INSERT INTO users (name, name_key, role, password_hash) VALUES ('Anna', 'anna', 'admin', 'x')")
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := old.Migrate(t.Context()); err != nil {
		t.Fatal(err)
	}
	if users, err := old.Users(t.Context()); err != nil || len(users) != 1 {
		t.Errorf("users %v, error %v", users, err)
	}

	if _, err := s.db.Exec(t.Context(), "UPDATE schema_version SET version = 999"); err != nil {
		t.Fatal(err)
	}
	if s.Migrate(t.Context()) == nil || s.checkVersion(t.Context()) == nil {
		t.Error("a database from a newer version must be refused")
	}
}

// Every table is either in the backup or left out on purpose.
func TestBackupTables(t *testing.T) {
	a := newApp(t)
	rows, err := a.store.db.Query(t.Context(), "SELECT tablename FROM pg_tables WHERE schemaname = 'public' ORDER BY 1")
	tables, err := collect(rows, err, func(r pgx.Rows, s *string) error { return r.Scan(s) })
	if err != nil {
		t.Fatal(err)
	}
	if want := slices.Sorted(slices.Values(slices.Concat(backupTables, otherTables))); !slices.Equal(tables, want) {
		t.Errorf("tables %v, want %v", tables, want)
	}
}

func (b *browser) upload(want int, path, name, content string) string {
	b.t.Helper()
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	part, err := mw.CreateFormFile("file", name)
	if err != nil {
		b.t.Fatal(err)
	}
	_, _ = io.WriteString(part, content)
	_ = mw.Close()
	res, err := b.c.Post(b.url+path, mw.FormDataContentType(), &body)
	if err != nil {
		b.t.Fatal(err)
	}
	defer res.Body.Close()
	page, _ := io.ReadAll(res.Body)
	if res.StatusCode != want {
		b.t.Fatalf("upload %s: status %d, want %d\n%s", name, res.StatusCode, want, page)
	}
	return string(page)
}

func (a *app) files(t *testing.T) int {
	t.Helper()
	files, err := os.ReadDir(filepath.Join(a.dir, "instructions"))
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	return len(files)
}

func TestInstructions(t *testing.T) {
	a := newApp(t)
	b := a.admin(t)
	b.do(200, "POST", "/add/100-1", "condition", "built")
	b.do(200, "POST", "/add/1000-1", "condition", "built")
	mustContain(t, b.do(200, "GET", "/sets/1"), "gerade bei LEGO gesucht")

	for _, want := range []struct{ setNum, state string }{{"1000-1", searchNone}, {"100-1", searchDone}, {"", ""}} {
		next, err := a.store.nextInstructionSearch(t.Context())
		if err != nil || next != want.setNum {
			t.Fatalf("next search %q, %v, want %q", next, err, want.setNum)
		}
		if next == "" {
			break
		}
		state, err := a.library.Search(t.Context(), next)
		if err != nil || state != want.state {
			t.Fatalf("%s: state %q, %v", next, state, err)
		}
		if err := a.store.setInstructionSearch(t.Context(), next, state); err != nil {
			t.Fatal(err)
		}
	}
	mustContain(t, b.do(200, "GET", "/sets/1"), "Bauanleitung 1", "Bauanleitung 2", "Zusatzheft DE")
	mustContain(t, b.do(200, "GET", "/sets/2"), "Bei LEGO wurde für dieses Set keine Anleitung gefunden")
	mustContain(t, b.do(200, "GET", "/?instructions=missing"), "1 Set,", "100% Crane")
	mustContain(t, b.do(200, "GET", "/instructions/2"), "%PDF-1.7 /pdf/2.pdf")
	if n := a.files(t); n != 3 {
		t.Errorf("%d files, want 3", n)
	}

	// Searching again restores deleted files only.
	b.do(404, "POST", "/sets/2/instructions/1/delete")
	b.do(200, "POST", "/sets/1/instructions/1/delete")
	b.do(404, "GET", "/instructions/1")
	mustContain(t, b.do(200, "POST", "/sets/1/instructions/search"), "gerade bei LEGO gesucht")
	if state, err := a.library.Search(t.Context(), "100-1"); state != searchDone || err != nil {
		t.Errorf("state %q, %v", state, err)
	}
	if n := a.files(t); n != 3 {
		t.Errorf("%d files, want 3", n)
	}

	b.upload(400, "/sets/2/instructions/upload", "photo.jpg", "no pdf")
	b.upload(400, "/sets/2/instructions/upload", "empty.pdf", "")
	mustContain(t, b.upload(200, "/sets/2/instructions/upload", "Mein <Scan>.pdf", "%PDF-1.4 "+strings.Repeat("x", 100<<10)),
		"Mein &lt;Scan&gt;", "0,1 MB", "selbst hochgeladen")
	if n := a.files(t); n != 4 {
		t.Errorf("%d files, want 4", n)
	}

	// The instructions outlive the set.
	b.do(200, "POST", "/sets/1/delete")
	mustContain(t, b.do(200, "POST", "/add/100-1", "condition", "built"), "Bauanleitung 2")
}

func TestInstructionFailures(t *testing.T) {
	a := newApp(t)
	good := a.library.pdfURL
	if state, err := a.library.Search(t.Context(), "404-1"); state != searchFailed || err == nil {
		t.Errorf("missing page: state %q, %v", state, err)
	}
	if links, found := findLinks([]byte(`<a href="`+good+`9.pdf">`), good); found != 0 {
		t.Errorf("links %v", links)
	}
	// One broken file does not stop the others.
	if state, err := a.library.Search(t.Context(), "200-1"); state != searchFailed || err == nil {
		t.Errorf("broken file: state %q, %v", state, err)
	}
	list, err := a.store.Instructions(t.Context(), "200-1")
	if err != nil || len(list) != 1 || list[0].Title != "Building instructions 2" {
		t.Fatalf("instructions %v, %v", list, err)
	}
	// A lost file is loaded again.
	if err := os.Remove(a.library.path(list[0])); err != nil {
		t.Fatal(err)
	}
	_, _ = a.library.Search(t.Context(), "200-1")
	if list, _ = a.store.Instructions(t.Context(), "200-1"); len(list) != 1 || a.files(t) != 1 {
		t.Fatalf("instructions %v after losing the file", list)
	}
	if err := a.library.Delete(t.Context(), list[0]); err != nil {
		t.Fatal(err)
	}

	// An aborted transfer leaves nothing behind.
	broken := io.MultiReader(strings.NewReader("%PDF-1.7 abc"), iotest.ErrReader(io.ErrUnexpectedEOF))
	if err := a.library.Add(t.Context(), Instruction{SetNum: "100-1", Title: "x"}, broken); err == nil {
		t.Error("an incomplete file must fail")
	}
	if n := a.files(t); n != 0 {
		t.Errorf("%d files, want 0", n)
	}

	// If the database may have the entry, the file must stay.
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := a.library.Add(ctx, Instruction{SetNum: "100-1", Title: "x"}, strings.NewReader("%PDF-1.7 abc")); err == nil {
		t.Error("a cancelled request must fail")
	}
	if n := a.files(t); n != 1 {
		t.Errorf("%d files, want 1", n)
	}
}

func TestInstructionWorker(t *testing.T) {
	a := newApp(t)
	b := a.admin(t)
	ctx, cancel := context.WithCancel(t.Context())
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		if err := work(ctx, a.store, a.catalog, a.library, false); ctx.Err() == nil {
			t.Error(err)
		}
	}()
	// The second set comes when the worker is idle, so it has to be woken.
	for setNum, want := range map[string]string{"100-1": searchDone, "1000-1": searchNone} {
		b.do(200, "POST", "/add/"+setNum, "condition", "built")
		for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(10 * time.Millisecond) {
			if state, _ := a.store.InstructionSearch(t.Context(), setNum); state == want {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("the worker did not finish the search for %s", setNum)
			}
		}
	}
	// A second worker leaves the work to the first one.
	b.do(200, "POST", "/add/300-2", "condition", "built")
	if err := work(t.Context(), a.store, a.catalog, a.library, true); err != nil {
		t.Error(err)
	}
	cancel()
	<-stopped
	if err := work(t.Context(), a.store, a.catalog, a.library, true); err != nil {
		t.Error(err)
	}
	// Not the files: an interrupted download may leave one behind.
	var n int
	if err := a.store.db.QueryRow(t.Context(), "SELECT count(*) FROM instructions").Scan(&n); n != 4 || err != nil {
		t.Errorf("%d instructions, want 4: %v", n, err)
	}
	if ok, err := a.store.PartsImported(t.Context(), "300-2"); !ok || err != nil {
		t.Errorf("part list imported: %v, %v", ok, err)
	}
}

// Guests must be turned away before the server reads their upload.
func TestUploadWithoutLogin(t *testing.T) {
	a := newApp(t)
	a.admin(t)
	req := httptest.NewRequest(http.MethodPost, "/sets/1/instructions/upload", nil)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Body = readCheck{t}
	rec := httptest.NewRecorder()
	a.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusSeeOther {
		t.Errorf("status %d, want a redirect to the login", rec.Code)
	}
}

type readCheck struct{ t *testing.T }

func (r readCheck) Read([]byte) (int, error) {
	r.t.Error("the body was read")
	return 0, io.EOF
}

func (readCheck) Close() error { return nil }

func TestReusedNumber(t *testing.T) {
	a := newApp(t)
	// Set 300 of 2000 is on the page, set 300 of 1981 is not.
	for setNum, want := range map[string]string{"300-1": searchNone, "300-2": searchDone} {
		if state, err := a.library.Search(t.Context(), setNum); state != want || err != nil {
			t.Errorf("%s: state %q, %v, want %q", setNum, state, err, want)
		}
	}
	if n := a.files(t); n != 1 {
		t.Errorf("%d files, want 1", n)
	}
	// An extra booklet alone does not show how to build the set.
	c, err := a.store.CatalogSet(t.Context(), "300-2")
	if err != nil {
		t.Fatal(err)
	}
	id, err := a.store.AddSet(t.Context(), Set{CatalogSet: c, Condition: "built"})
	if err != nil {
		t.Fatal(err)
	}
	if v, err := a.store.Set(t.Context(), id); err != nil || v.HasInstructions {
		t.Errorf("set %+v, %v, want no instructions", v, err)
	}
}

// A part list that appears in the catalog later is found after an update.
func TestLatePartList(t *testing.T) {
	a := newApp(t)
	b := a.admin(t)
	b.do(200, "POST", "/add/300-1", "condition", "built")
	missing := func() int {
		n, err := a.store.setsWithoutParts(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		return len(n)
	}
	for range 2 {
		if err := a.catalog.ImportParts(t.Context()); err != nil {
			t.Fatal(err)
		}
		a.exec(t, "INSERT INTO set_figs VALUES ('300-1', 'fig-1', 'Driver', '', 1)")
		if missing() != 0 {
			t.Error("an empty list must wait for the next update")
		}
		a.exec(t, "UPDATE part_imports SET imported_at = imported_at - interval '1 minute'")
		if missing() != 1 {
			t.Error("an update must search again")
		}
	}
}

func TestParts(t *testing.T) {
	a := newApp(t)
	a.catalog.delay = 0
	b := a.admin(t)
	b.do(200, "POST", "/add/100-1", "condition", "built")
	a.copySet(t, "built")
	mustContain(t, b.do(200, "GET", "/sets/1/parts"), "wird gerade geladen")
	for range 2 { // the second time there is nothing to do
		if err := a.catalog.ImportParts(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	a.catalog.fetchPictures(t.Context())

	parts, err := a.store.Parts(t.Context(), 1)
	if err != nil {
		t.Fatal(err)
	}
	ids := map[string]string{}
	quantities := map[string]int{}
	for _, p := range parts {
		ids[p.Fig+p.Name] = strconv.FormatInt(p.ID, 10)
		quantities[p.Fig+p.Name] = p.Quantity
	}
	want := map[string]int{"Brick 2 x 4": 3, "Torso": 1, "fig-1Torso": 2}
	if !maps.Equal(quantities, want) {
		t.Fatalf("parts %v, want %v", quantities, want)
	}
	brick := "/sets/1/parts/" + ids["Brick 2 x 4"]
	page := b.do(200, "GET", "/sets/1/parts")
	mustContain(t, page, "2× Driver", "Red", "#C91A09", `>0</span> von <span data-progress="total">6<`)
	if got := b.do(200, "GET", "/pictures/"+pictureKey(a.catalog.imageURL+"100.png")); !strings.HasPrefix(got, "\x89PNG") {
		t.Errorf("unexpected picture %q", got)
	}
	b.do(404, "GET", "/pictures/..%2F..%2Fbrickstock.db")

	b.do(400, "POST", brick, "found", "-1")
	b.do(400, "POST", brick, "found", "many")
	b.do(400, "POST", brick)
	b.do(404, "POST", "/sets/1/parts/999", "found", "1")
	b.do(200, "POST", brick, "found", "1")
	mustContain(t, b.do(200, "GET", "/missing"), "2× Brick 2 x 4", "2 Teile fehlen")
	mustContain(t, b.do(200, "GET", "/?parts=missing"), "1 Set,", "2 Teile fehlen") // the other copy is not counted
	if strings.Contains(b.do(200, "GET", "/sets/1/parts?show=missing"), "Torso") {
		t.Error("an open part is not missing")
	}

	// Marking the rest keeps what was counted.
	b.do(200, "POST", "/sets/1/figs/fig-1")
	mustContain(t, b.do(200, "GET", "/sets/1"), `counted">5<`, `missing">2<`)
	b.do(200, "POST", "/sets/1/count")
	mustContain(t, b.do(200, "GET", "/sets/1"), `counted">6<`, `missing">2<`)
	b.do(200, "POST", brick, "found", "1", "all", "3", "seen", "1")
	mustContain(t, b.do(200, "GET", "/missing"), "Es fehlt nichts")
	b.do(200, "POST", brick, "found", "99")
	mustContain(t, b.do(200, "GET", "/sets/1"), `missing">0<`)
	b.do(409, "POST", brick, "found", "") // the page has not seen the 3
	b.do(200, "POST", brick, "found", "", "seen", "3")
	mustContain(t, b.do(200, "GET", "/sets/1/parts?show=open"), "Brick 2 x 4")
	b.do(200, "POST", "/sets/1/reset")
	mustContain(t, b.do(200, "GET", "/sets/1"), `counted">0<`)

	// Somebody can count only one color.
	a.exec(t, "UPDATE set_parts SET color = 'Dark & Blue', rgb = '0000FF' WHERE name = 'Torso' AND fig_num = 'fig-1'")
	page = b.do(200, "GET", "/sets/1/parts?color=Dark+%26+Blue")
	mustContain(t, page, `data-color="Red">3<`, `data-color="Dark &amp; Blue">2<`, "Torso", "color=Dark&#43;%26&#43;Blue&amp;show=open")
	if strings.Contains(page, "Brick 2 x 4") {
		t.Error("the filter shows another color")
	}
	b.do(200, "POST", "/sets/1/figs/fig-1", "color", "Red") // nothing of the figure is red
	mustContain(t, b.do(200, "GET", "/sets/1"), `counted">0<`)
	mustContain(t, b.do(200, "POST", "/sets/1/count", "color", "Dark & Blue"), `data-color="Dark &amp; Blue">fertig<`, `counted">2<`, `data-color="Red">3<`)
	mustContain(t, b.do(200, "GET", "/sets/1/count"), `"open":{"Black":1,"Dark \u0026 Blue":0,"Red":3}`)
	b.do(404, "GET", "/sets/99/count")
	a.exec(t, "UPDATE set_parts SET color = 'Red'")
	b.do(200, "POST", "/sets/1/reset")

	// Children count too, and the page script gets JSON.
	b.do(200, "POST", "/admin/users", "name", "Kim", "role", "viewer", "password", testPassword)
	kim := a.browser(t)
	kim.do(200, "POST", "/login", "name", "Kim", "password", testPassword)
	req, _ := http.NewRequest(http.MethodPost, a.url+brick, strings.NewReader("found=2"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	res, err := kim.c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	body, _ := io.ReadAll(res.Body)
	if got := strings.TrimSpace(string(body)); got != `{"progress":{"total":6,"counted":3,"missing":1},"open":{"Red":3},"found":{"`+ids["Brick 2 x 4"]+`":2}}` {
		t.Errorf("unexpected answer %s", got)
	}

	// Kim has counted 2 in the meantime: Anna must see it first.
	mustContain(t, b.do(409, "POST", brick, "found", "1", "seen", ""), "inzwischen gezählt")
	b.do(409, "POST", brick, "found", "", "seen", "3")
	b.do(200, "POST", brick, "found", "2", "seen", "") // the same number
	mustContain(t, b.do(200, "GET", "/sets/1/count"), `:2}}`)
	b.do(200, "POST", brick, "found", "1", "seen", "2")
	mustContain(t, b.do(200, "GET", "/sets/1/count"), `:1}}`)
	req, _ = http.NewRequest(http.MethodPost, a.url+brick, strings.NewReader("found=3&seen=2"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	res, err = kim.c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	body, _ = io.ReadAll(res.Body)
	if res.StatusCode != http.StatusConflict || !strings.Contains(string(body), `:1},"conflict":true}`) {
		t.Errorf("status %d, %s", res.StatusCode, body)
	}
	b.do(200, "POST", "/sets/1/delete")
	mustContain(t, b.do(200, "GET", "/sets/2"), `counted">0<`)
}

// copySet adds the first set a second time, as older versions allowed. Such sets stay.
func (a *app) copySet(t *testing.T, condition string) {
	t.Helper()
	a.exec(t, `INSERT INTO sets (set_num, name, year, theme, num_parts, img_url, condition, notes, added_at)
		SELECT set_num, name, year, theme, num_parts, img_url, '`+condition+`', '', now() FROM sets ORDER BY id LIMIT 1`)
}

// counted returns an app with two copies of a set, one with 2 and one with 3
// missing red bricks and with a missing torso without a LEGO number.
func counted(t *testing.T) (*app, *browser) {
	t.Helper()
	a := newApp(t)
	b := a.admin(t)
	b.do(200, "POST", "/add/100-1", "condition", "built")
	a.copySet(t, "built")
	if err := a.catalog.ImportParts(t.Context()); err != nil {
		t.Fatal(err)
	}
	parts, err := a.store.Parts(t.Context(), 1)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range parts {
		path := "/parts/" + strconv.FormatInt(p.ID, 10)
		switch p.Fig + p.Name {
		case "Brick 2 x 4":
			b.do(200, "POST", "/sets/1"+path, "found", "1")
			b.do(200, "POST", "/sets/2"+path, "found", "0")
		case "Torso":
			b.do(200, "POST", "/sets/2"+path, "found", "0")
		}
	}
	return a, b
}

func TestOrders(t *testing.T) {
	_, b := counted(t)
	page := b.do(200, "GET", "/order")
	mustContain(t, page, "5× Brick 2 x 4", "LEGO 6000001", "1× Torso")
	mustContain(t, b.do(200, "GET", "/order?set=1"), "2× Brick 2 x 4")
	b.do(400, "POST", "/orders", "supplier", "lego")
	b.do(400, "POST", "/orders", "supplier", "other", "set", "1")

	b.do(200, "POST", "/orders", "supplier", "lego", "set", "1")
	if got := b.do(200, "GET", "/orders/1/lego/1"); got != "elementId,quantity\r\n6000001,2\r\n" {
		t.Errorf("unexpected list %q", got)
	}
	b.do(404, "GET", "/orders/1/lego/2")
	b.do(404, "GET", "/orders/1/bricklink")

	// What is on its way is not ordered again.
	mustContain(t, b.do(200, "GET", "/order"), "3× Brick 2 x 4")
	mustContain(t, b.do(200, "GET", "/missing"), "2 unterwegs")
	b.do(200, "POST", "/orders", "supplier", "lego", "set", "1", "set", "2")
	mustContain(t, b.do(200, "GET", "/orders/2"), "3× Brick 2 x 4")

	// A delivery completes the set. Repeating it changes nothing.
	b.do(200, "POST", "/orders/1/items", "action", "received", "position", "3001:4")
	b.do(400, "POST", "/orders/1/items", "action", "received")
	b.do(400, "POST", "/orders/1/items", "action", "all")
	mustContain(t, b.do(200, "GET", "/sets/1"), `counted">3<`, `missing">0<`)
	mustContain(t, b.do(200, "GET", "/sets/2"), `missing">4<`)

	// Refused parts go to BrickLink.
	b.upload(400, "/orders/2/unavailable", "x.csv", "elementId,quantity,error\n999,1,x\n")
	b.upload(400, "/orders/2/unavailable", "x.csv", b.do(200, "GET", "/orders/2/lego/1")) // the wrong file
	b.upload(200, "/orders/2/unavailable", "x.csv", "\ufeffelementId,quantity,error\n6000001,3,Out of stock\n")
	b.do(400, "POST", "/orders", "supplier", "lego", "set", "2")
	mustContain(t, b.do(200, "POST", "/orders", "supplier", "bricklink", "set", "2"), "Bestellung 3: BrickLink")
	want := "<INVENTORY>\n<ITEM><ITEMTYPE>P</ITEMTYPE><ITEMID>973</ITEMID><COLOR>11</COLOR><MINQTY>1</MINQTY></ITEM>\n" +
		"<ITEM><ITEMTYPE>P</ITEMTYPE><ITEMID>3001</ITEMID><COLOR>5</COLOR><MINQTY>3</MINQTY></ITEM>\n</INVENTORY>\n"
	if got := b.do(200, "GET", "/orders/3/bricklink"); got != want {
		t.Errorf("unexpected wanted list %q", got)
	}
	b.do(200, "POST", "/orders/3/items", "action", "remove", "position", "973:0")
	mustContain(t, b.do(200, "GET", "/order"), "1× Torso")
	b.do(200, "POST", "/orders/3/delete")
	b.do(404, "GET", "/orders/3")
	b.do(200, "POST", "/order/retry")
	b.do(200, "POST", "/orders", "supplier", "lego", "set", "2")
	b.do(200, "POST", "/orders/4/items", "action", "all")
	mustContain(t, b.do(200, "GET", "/sets/2"), `missing">1<`)

	// Orders do not keep a set from being deleted.
	b.do(200, "POST", "/sets/1/delete")
	mustContain(t, b.do(200, "GET", "/orders/1"), "Diese Bestellung ist leer")
}

func TestLargeOrder(t *testing.T) {
	a := newApp(t)
	b := a.admin(t)
	b.do(200, "POST", "/add/100-1", "condition", "built")
	list := &partList{map[partKey]*Part{}, map[string]*Fig{}}
	for i := range legoListSize + 1 {
		n := strconv.Itoa(5000 + i)
		list.parts[partKey{"", n, "4"}] = &Part{Name: n, Color: "Red", Quantity: 1}
		a.exec(t, "INSERT INTO elements VALUES ('"+n+"', '4', '9"+n+"')")
	}
	if err := a.store.savePartLists(t.Context(), map[string]*partList{"100-1": list}); err != nil {
		t.Fatal(err)
	}
	a.exec(t, "INSERT INTO part_counts SELECT 1, id, 0 FROM set_parts")
	if _, err := a.store.AddOrder(t.Context(), supplierLEGO, []int64{1}); err != nil {
		t.Fatal(err)
	}
	for file, lines := range map[string]int{"1": legoListSize + 1, "2": 2} {
		if n := strings.Count(b.do(200, "GET", "/orders/1/lego/"+file), "\n"); n != lines {
			t.Errorf("file %s has %d lines, want %d", file, n, lines)
		}
	}
	// Refusals in the first file must not move parts between the files.
	second := b.do(200, "GET", "/orders/1/lego/2")
	b.upload(200, "/orders/1/unavailable", "x.csv", "elementId,quantity,error\n95000,1,x\n95001,1,x\n")
	if got := b.do(200, "GET", "/orders/1/lego/2"); got != second {
		t.Errorf("second file changed from %q to %q", second, got)
	}
}

func TestBackup(t *testing.T) {
	a, b := counted(t)
	b.do(200, "POST", "/orders", "supplier", "lego", "set", "1")
	b.do(200, "POST", "/sets/2", "condition", "built", "notes", "a \"quoted\",\nnote")
	if err := a.library.Add(t.Context(), Instruction{SetNum: "100-1", Title: "Scan"}, strings.NewReader("%PDF-1.4 scan")); err != nil {
		t.Fatal(err)
	}
	backup := b.do(200, "GET", "/admin/backup")
	if strings.Contains(backup, "sessions") {
		t.Error("the backup contains logins")
	}

	dir, s := filepath.Join(t.TempDir(), "new"), newStore(t)
	if err := s.Migrate(t.Context()); err != nil { // Compose does it before the restore
		t.Fatal(err)
	}
	if err := s.Restore(t.Context(), dir, strings.NewReader(backup)); err != nil {
		t.Fatal(err)
	}
	if err := s.checkVersion(t.Context()); err != nil {
		t.Error(err)
	}
	if err := s.Restore(t.Context(), dir, strings.NewReader(backup)); err == nil {
		t.Error("restore must not overwrite files")
	}
	if err := s.Restore(t.Context(), t.TempDir(), strings.NewReader(backup)); err == nil {
		t.Error("restore must not overwrite a database")
	}
	v, err := s.Set(t.Context(), 1)
	if err != nil || v.Missing != 2 || !v.HasInstructions || time.Since(v.AddedAt) > time.Minute {
		t.Errorf("restored set %+v, %v", v, err)
	}
	if v, err := s.Set(t.Context(), 2); err != nil || v.Notes != "a \"quoted\",\nnote" || v.LocationID != 0 {
		t.Errorf("restored set %+v, %v", v, err)
	}
	v.SetNum = "1000-1"
	if id, err := s.AddSet(t.Context(), v); id != 3 || err != nil {
		t.Errorf("new set has the number %d, %v, want 3", id, err)
	}
	i, err := s.Instruction(t.Context(), 1)
	if err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(newLibrary(s, dir).path(i)); string(data) != "%PDF-1.4 scan" || err != nil {
		t.Errorf("restored instruction %q, %v", data, err)
	}

	a.exec(t, "UPDATE instructions SET file = '../evil.pdf'")
	outside := b.do(200, "GET", "/admin/backup")
	archive := func(entries ...string) string {
		var buf bytes.Buffer
		tw := tar.NewWriter(&buf)
		for pair := range slices.Chunk(entries, 2) {
			_ = addData(tw, pair[0], []byte(pair[1]))
		}
		_ = tw.Close()
		return buf.String()
	}
	fresh := newStore(t)
	for name, c := range map[string]struct{ data, want string }{
		"cut off":        {backup[:len(backup)/2], "backup"},
		"no end":         {archive("version", "1", "tables/users.csv", "id,name,name_key,role,password_hash\n"), "incomplete"},
		"twice":          {archive("version", "1", "tables/users.csv", "id,name,name_key,role,password_hash\n", "tables/users.csv", "x"), "twice"},
		"missing table":  {archive("version", "1", "complete", ""), "tables/meta.csv is missing"},
		"empty":          {"", "not a brickstock backup"},
		"other file":     {strings.Repeat("x", 2048), "not a brickstock backup"},
		"newer version":  {archive("version", "999"), "unknown version"},
		"unknown table":  {archive("version", "1", "tables/sessions.csv", "x"), "unexpected entry"},
		"other columns":  {archive("version", "1", "tables/meta.csv", "a,b\n1,2\n"), "tables/meta.csv"},
		"path outside":   {archive("version", "1", "images/../../evil", "x"), "unexpected entry"},
		"outside folder": {outside, "unexpected file name"},
	} {
		dir := t.TempDir()
		if err := fresh.Restore(t.Context(), dir, strings.NewReader(c.data)); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, want %q", name, err, c.want)
		}
		if files, _ := os.ReadDir(dir); len(files) != 0 {
			t.Errorf("%s: %d files left behind", name, len(files))
		}
		if version, err := schemaVersion(t.Context(), fresh.db); version != 0 || err != nil {
			t.Errorf("%s: version %d, %v, want an untouched database", name, version, err)
		}
	}
}

// Requests that arrive at the same moment must not get around the rules.
func TestConcurrency(t *testing.T) {
	a, b := counted(t)
	b.do(200, "POST", "/admin/users", "name", "Bea", "role", "admin", "password", testPassword)
	together := func(n int, refused error, f func(i int) error) (ok int) {
		results := make(chan error)
		for i := range n {
			go func() { results <- f(i) }()
		}
		for range n {
			if err := <-results; err == nil {
				ok++
			} else if !errors.Is(err, refused) {
				t.Error(err)
			}
		}
		return ok
	}
	if n := together(8, errNotFound, func(int) error {
		_, err := a.store.AddOrder(t.Context(), supplierLEGO, []int64{1, 2})
		return err
	}); n != 1 {
		t.Errorf("%d orders for the same parts, want 1", n)
	}
	if n := together(2, errLastAdmin, func(i int) error { return a.store.SetRole(t.Context(), int64(i+1), roleViewer) }); n != 1 {
		t.Errorf("%d admins gave up their role, want 1", n)
	}
	errLocked := errors.New("locked")
	if n := together(20, errLocked, func(int) error {
		ok, err := a.store.attemptLogin(t.Context(), "Eve")
		if err == nil && !ok {
			err = errLocked
		}
		return err
	}); n != maxFailures {
		t.Errorf("%d attempts, want %d", n, maxFailures)
	}

	// A login with the old password that overlaps with its change must fail.
	u, err := a.store.Authenticate(t.Context(), "Anna", testPassword)
	if err != nil {
		t.Fatal(err)
	}
	login := make(chan error, 1)
	err = a.store.tx(t.Context(), func(tx pgx.Tx) error {
		if _, err := tx.Exec(t.Context(), "UPDATE users SET password_hash = 'new' WHERE id = $1", u.ID); err != nil {
			return err
		}
		go func() {
			_, err := a.store.NewSession(context.Background(), u)
			login <- err
		}()
		time.Sleep(200 * time.Millisecond)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := <-login; !errors.Is(err, errNotFound) {
		t.Errorf("login during a password change: %v, want errNotFound", err)
	}
}

func TestHTTPSHeaders(t *testing.T) {
	for _, https := range []bool{false, true} {
		s := &server{https: https}
		w := httptest.NewRecorder()
		s.protect(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { s.setCookie(w, "x", 60) })).
			ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/", nil))
		cookie := w.Result().Cookies()[0]
		if w.Header().Get("Cross-Origin-Opener-Policy") != "same-origin" || w.Header().Get("X-Content-Type-Options") != "nosniff" {
			t.Error("a header is missing")
		}
		if (w.Header().Get("Strict-Transport-Security") != "") != https || strings.HasPrefix(cookie.Name, "__Host-") != https || cookie.Secure != https {
			t.Errorf("https %t: headers %v", https, w.Header())
		}
	}
}

func TestLanguages(t *testing.T) {
	a := newApp(t)
	b := a.browser(t)
	page := func(path, accept string) string {
		t.Helper()
		req, err := http.NewRequest(http.MethodGet, a.url+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Accept-Language", accept)
		res, err := b.c.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = res.Body.Close() }()
		body, err := io.ReadAll(res.Body)
		if err != nil {
			t.Fatal(err)
		}
		return string(body)
	}
	for accept, want := range map[string]string{
		"de-CH,de;q=0.9,en;q=0.8": `lang="de"`, "en-US,en;q=0.9,de;q=0.8": `lang="en"`, "fr-CH, en;q=0.9": `lang="en"`, "fr": `lang="en"`, "": `lang="en"`,
	} {
		mustContain(t, page("/", accept), want)
	}
	b.do(200, "POST", "/setup", "code", a.setupCode, "name", "Anna", "password", testPassword)
	mustContain(t, page("/missing", "en"), "Nothing is missing", "<h1>Missing parts</h1>", "My account")
	mustContain(t, page("/missing", "de"), "Es fehlt nichts")

	mustContain(t, b.do(200, "POST", "/account/language", "language", "en"), "<h1>My account</h1>", `value="en" selected`)
	mustContain(t, page("/", "de"), "No sets found", "0 Sets")
	mustContain(t, b.do(404, "GET", "/sets/9"), "This does not exist")
	b.do(200, "POST", "/add/100-1", "condition", "disassembled")
	mustContain(t, b.do(200, "GET", "/"), "No location · Taken apart")
	b.do(400, "POST", "/account/language", "language", "fr")
	mustContain(t, b.do(200, "POST", "/account/language", "language", "de"), "<h1>Mein Konto</h1>")
}

// All messages and choices need a translation. The pages are checked when the
// app starts.
func TestDictionary(t *testing.T) {
	message := regexp.MustCompile(`(?:badRequest\(|userError\{[^,"]+, |s\.render\(w, r, [a-z]+, [^,]+, "[a-z]+", )"([^"]+)"(, "[^"]+"\))?`)
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	var texts []string
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		source, err := os.ReadFile(f) //nolint:gosec // G304: the source of this package
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range message.FindAllStringSubmatch(string(source), -1) {
			texts = append(texts, m[1])
			if m[2] != "" {
				texts = append(texts, strings.Trim(m[2], `, ")`))
			}
		}
	}
	if len(texts) < 50 {
		t.Errorf("only %d messages found", len(texts))
	}
	for _, o := range slices.Concat(conditions, roles, shows, languages) {
		texts = append(texts, o.Label)
	}
	for _, text := range texts {
		if dictionary[text] == "" {
			t.Errorf("no translation for %q", text)
		}
	}
	if _, err := translatePage(`<p title="x" aria-label="{{if .}}Neu hier{{end}}">Hallo</p>`); err == nil || !strings.Contains(err.Error(), "Neu hier") || !strings.Contains(err.Error(), "Hallo") {
		t.Errorf("missing translations are not reported: %v", err)
	}
}

func TestTelemetry(t *testing.T) {
	var mu sync.Mutex
	got := map[string]string{}
	collector := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		defer mu.Unlock()
		got[r.URL.Path] += string(body)
	}))
	defer collector.Close()
	t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", collector.URL)
	a := newApp(t)
	logger := slog.Default()
	stop, err := startTelemetry(t.Context(), "brickstock-test", a.store)
	if err != nil {
		t.Fatal(err)
	}
	defer slog.SetDefault(logger)

	b := a.browser(t)
	b.do(200, "POST", "/setup", "code", a.setupCode, "name", "Secretname", "password", testPassword)
	b.do(200, "POST", "/add/100-1", "condition", "built", "notes", "Secretnote")
	b.do(200, "GET", "/?q=Secretsearch")
	b.do(200, "GET", "/sets/1")
	b.do(200, "GET", "/healthz")
	a.browser(t).do(401, "POST", "/login", "name", "Secretname", "password", "Secretpassword")
	stop()

	mu.Lock()
	defer mu.Unlock()
	mustContain(t, got["/v1/traces"], "GET /sets/{id}", "brickstock-test", "SELECT")
	mustContain(t, got["/v1/metrics"], "http.server.request.duration", "brickstock.catalog.age", "brickstock.sets")
	mustContain(t, got["/v1/logs"], "login failed")
	for path, body := range got {
		for _, secret := range []string{"Secret", "secretname", testPassword, a.setupCode, "/healthz"} {
			if strings.Contains(body, secret) {
				i := strings.Index(body, secret)
				t.Errorf("%s contains %q: %q", path, secret, body[max(0, i-60):min(len(body), i+40)])
			}
		}
	}
}

func (b *browser) restore(want int, path, field, text, backup string) string {
	b.t.Helper()
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	_ = mw.WriteField(field, text)
	part, err := mw.CreateFormFile("file", "backup.tar")
	if err != nil {
		b.t.Fatal(err)
	}
	_, _ = io.WriteString(part, backup)
	_ = mw.Close()
	res, err := b.c.Post(b.url+path, mw.FormDataContentType(), &body)
	if err != nil {
		b.t.Fatal(err)
	}
	defer res.Body.Close()
	page, _ := io.ReadAll(res.Body)
	if res.StatusCode != want {
		b.t.Fatalf("POST %s: status %d, want %d\n%s", path, res.StatusCode, want, page)
	}
	return string(page)
}

func TestRestoreInBrowser(t *testing.T) {
	a, b := counted(t)
	if err := a.library.Add(t.Context(), Instruction{SetNum: "100-1", Title: "Scan"}, strings.NewReader("%PDF-1.4 scan")); err != nil {
		t.Fatal(err)
	}
	backup := b.do(200, "GET", "/admin/backup")
	scan, err := a.store.Instruction(t.Context(), 1)
	if err != nil {
		t.Fatal(err)
	}

	// Changes after the backup.
	b.do(200, "POST", "/locations", "name", "Later")
	b.do(200, "POST", "/sets/1/instructions/1/delete")
	b.do(404, "GET", "/admin/backup/previous")

	// Nothing of this may change anything.
	b.restore(400, "/admin/restore", "current", "wrong password", backup)
	b.restore(400, "/admin/restore", "current", testPassword, backup[:len(backup)/2])
	b.restore(400, "/admin/restore", "current", testPassword, "no backup")
	a.browser(t).restore(200, "/admin/restore", "current", testPassword, backup) // the login page
	a.browser(t).restore(200, "/setup/restore", "code", "", backup)              // there are accounts
	mustContain(t, b.do(200, "GET", "/locations"), "Later")

	mustContain(t, b.restore(200, "/admin/restore", "current", testPassword, backup), "Backup eingespielt")
	mustContain(t, b.do(200, "GET", "/admin"), "Anmelden") // all logins are gone
	b.do(200, "POST", "/login", "name", "Anna", "password", testPassword)
	if strings.Contains(b.do(200, "GET", "/locations"), "Later") {
		t.Error("the restore has not replaced the locations")
	}
	if data, err := os.ReadFile(a.library.path(scan)); string(data) != "%PDF-1.4 scan" || err != nil {
		t.Errorf("restored instruction %q, %v", data, err)
	}

	// Back to the state from before. A failed restore must not lose it.
	previous := b.do(200, "GET", "/admin/backup/previous")
	b.restore(400, "/admin/restore", "current", testPassword, backup[:len(backup)/2])
	if b.do(200, "GET", "/admin/backup/previous") != previous {
		t.Error("a failed restore has replaced the state from before")
	}
	b.restore(200, "/admin/restore", "current", testPassword, previous)
	b.do(200, "POST", "/login", "name", "Anna", "password", testPassword)
	mustContain(t, b.do(200, "GET", "/locations"), "Later")
	files, err := os.ReadDir(a.dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		if strings.HasPrefix(f.Name(), ".") {
			t.Errorf("%s left behind", f.Name())
		}
	}

	// Move to a new installation, where the worker has the catalog already.
	fresh := newApp(t)
	c := fresh.browser(t)
	mustContain(t, c.restore(400, "/setup/restore", "code", "WRONG", backup), "Einrichtungscode stimmt nicht")
	c.restore(200, "/setup/restore", "code", fresh.setupCode, backup)
	c.do(200, "POST", "/login", "name", "Anna", "password", testPassword)
	mustContain(t, c.do(200, "GET", "/sets/1"), "100-1")
}

func TestSetNames(t *testing.T) {
	a := newApp(t)
	b := a.admin(t)
	b.do(200, "POST", "/add/100-1", "condition", "built")
	english, err := a.store.Set(t.Context(), 1)
	if err != nil {
		t.Fatal(err)
	}
	mustContain(t, b.do(200, "GET", "/"), english.Name) // not looked up yet
	// A set from before German names: found already.
	a.exec(t, "INSERT INTO instruction_searches VALUES ('100-1', 'done', now())")
	if err := a.library.Work(t.Context()); err != nil {
		t.Fatal(err)
	}
	b.do(200, "POST", "/account/language", "language", "de")
	for _, path := range []string{"/", "/sets/1", "/sets/1/parts", "/?q=drache"} {
		mustContain(t, b.do(200, "GET", path), "Burg &amp; Drache")
	}
	b.do(200, "POST", "/account/language", "language", "en")
	for _, path := range []string{"/", "/sets/1", "/?q=drache"} {
		if page := b.do(200, "GET", path); !strings.Contains(page, english.Name) || strings.Contains(page, "Burg &amp; Drache") {
			t.Errorf("%s does not have the English name", path)
		}
	}
	// Without a name on the page the English one stays, and nobody asks again.
	b.do(200, "POST", "/add/1000-1", "condition", "built")
	if err := a.library.Work(t.Context()); err != nil {
		t.Fatal(err)
	}
	if next, err := a.store.nextInstructionSearch(t.Context()); next != "" || err != nil {
		t.Errorf("still looking for %q, %v", next, err)
	}
}

func TestPlaceName(t *testing.T) {
	for _, c := range []struct{ language, name, want string }{
		{english, "Zimmer Anna", "Anna's room"},
		{english, "Zimmer von Anna", "Anna's room"},
		{english, "keller", "Basement"},
		{english, "Keller Regal 2", "Basement Shelf 2"},
		{english, "Zimmer 3", "Room 3"},
		{english, "Zimmer im Keller", "Zimmer im Keller"},
		{english, "Bei Oma", "Bei Oma"},
		{english, "Basement", "Basement"},
		{english, "7", "7"},
		{english, "", ""},
		{german, "Anna's room", "Zimmer Anna"},
		{german, "Living room 2", "Wohnzimmer 2"},
		{german, "Cellar", "Keller"},
		{german, "Zimmer Anna", "Zimmer Anna"},
	} {
		if got := placeName(c.language, c.name); got != c.want {
			t.Errorf("%s: %q becomes %q, want %q", c.language, c.name, got, c.want)
		}
	}

	a := newApp(t)
	b := a.admin(t)
	b.do(200, "POST", "/locations", "name", "Zimmer Anna")
	b.do(200, "POST", "/add/100-1", "condition", "built", "location", "1")
	b.do(200, "POST", "/account/language", "language", "en")
	for _, path := range []string{"/", "/sets/1", "/add/1000-1", "/locations"} {
		mustContain(t, b.do(200, "GET", path), "Anna&#39;s room")
	}
	mustContain(t, b.do(200, "GET", "/locations"), `value="Zimmer Anna"`) // to rename
	b.do(200, "POST", "/account/language", "language", "de")
	if strings.Contains(b.do(200, "GET", "/sets/1"), "Anna&#39;s room") {
		t.Error("the German page has the English name")
	}
}

func TestCatalogNames(t *testing.T) {
	for name, want := range map[string]string{
		"Dark Bluish Gray": "Dunkelblaugrau", "Trans-Light Blue": "Transparent Hellblau", "Pearl Gold": "Perl Gold", "New Color": "New Color",
	} {
		if got := colorText(german, name); got != want {
			t.Errorf("%s becomes %q, want %q", name, got, want)
		}
	}
	if got := themeText(german, "City / Police"); got != "City / Polizei" {
		t.Errorf("unexpected theme %q", got)
	}
	if colorText(english, "Red") != "Red" || themeText(english, "Police") != "Police" {
		t.Error("the English names must stay")
	}
	a := newApp(t)
	b := a.admin(t)
	b.do(200, "POST", "/add/100-1", "condition", "built")
	a.exec(t, "UPDATE sets SET theme = 'City / Police'")
	mustContain(t, b.do(200, "GET", "/sets/1"), "City / Polizei")
	mustContain(t, b.do(200, "GET", "/?q=polizei"), `href="/sets/1"`)
	mustContain(t, b.do(200, "GET", "/?q=police"), `href="/sets/1"`)
}
