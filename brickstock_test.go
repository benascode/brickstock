package main

import (
	"bytes"
	"compress/gzip"
	"errors"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"os"
	"slices"
	"strings"
	"testing"
	"time"
)

const testPassword = "correct horse"

var testFiles = map[string]string{
	"themes": "id,name,parent_id\n1,Technic,\n2,Racing,1\n",
	"sets": "set_num,name,year,theme_id,num_parts,img_url\n" +
		"100-1,\"Car, red\",1999,2,50,IMAGE/100.png\n" +
		"1000-1,100% Crane,2001,1,900,\n",
}

type app struct {
	*server
	url string
	dir string
}

func newApp(t *testing.T) *app {
	t.Helper()
	dir := t.TempDir()
	store, err := openStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })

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

	s, err := newServer(store, catalog, false)
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(s.Handler())
	t.Cleanup(ts.Close)
	return &app{s, ts.URL, dir}
}

type browser struct {
	t   *testing.T
	c   http.Client
	url string
}

func (a *app) browser(t *testing.T) *browser {
	jar, _ := cookiejar.New(nil)
	return &browser{t, http.Client{Jar: jar}, a.url}
}

// do sends a request, follows redirects and returns the final page.
func (b *browser) do(want int, method, path string, form ...string) string {
	b.t.Helper()
	v := url.Values{}
	for pair := range slices.Chunk(form, 2) {
		v.Set(pair[0], pair[1])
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
	b.do(200, "POST", "/locations/2/delete")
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
	b.do(200, "POST", "/add/100-1", "condition", "sealed") // the same set twice
	mustContain(t, b.do(200, "GET", "/"), "2 Sets, 100 Teile")
	mustContain(t, b.do(200, "GET", "/?location=1"), "1 Set,")
	mustContain(t, b.do(200, "GET", "/?location=-1&condition=sealed"), "1 Set,")
	if got := b.do(200, "GET", "/images/100-1"); !strings.HasPrefix(got, "\x89PNG") {
		t.Errorf("unexpected image %q", got)
	}
	b.do(404, "GET", "/images/..%2Fbrickstock.db")

	// A location with sets needs a destination for them.
	b.do(409, "POST", "/locations/1/delete")
	b.do(409, "POST", "/locations/1/delete", "move_to", "1")
	b.do(409, "POST", "/locations/1/delete", "move_to", "77")
	b.do(200, "POST", "/locations/1/delete", "move_to", "3")
	mustContain(t, b.do(200, "GET", "/?location=3"), "1 Set,")
	b.do(200, "POST", "/locations/3", "name", "Estrich")
	mustContain(t, b.do(200, "GET", "/"), "Estrich · Gebaut")

	b.do(200, "POST", "/sets/1", "condition", "disassembled")
	mustContain(t, b.do(200, "GET", "/"), "Kein Standort · Zerlegt")
	b.do(200, "POST", "/sets/1/delete")
	b.do(404, "GET", "/sets/1")
	b.do(200, "POST", "/locations/3/delete")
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
	for _, p := range []string{"/add/100-1", "/sets/1", "/sets/1/delete", "/locations", "/locations/1", "/locations/1/delete"} {
		viewer.do(403, "POST", p, "condition", "built", "name", "x")
	}
	for _, p := range []string{"/admin/catalog", "/admin/users", "/admin/users/1/role", "/admin/users/1/password", "/admin/users/1/delete"} {
		viewer.do(403, "POST", p)
		editor.do(403, "POST", p)
	}
	for _, p := range []string{"/", "/sets/1", "/images/100-1", "/locations", "/admin", "/account"} {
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
	b.do(400, "POST", "/sets/1", "condition", "built", "notes", strings.Repeat("x", 100<<10))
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

func TestCatalogUpdate(t *testing.T) {
	a := newApp(t)
	if err := a.catalog.Update(t.Context()); !errors.Is(err, errTooSoon) {
		t.Errorf("second update: %v, want errTooSoon", err)
	}
	// A failed update keeps the old catalog.
	old := time.Now().Add(-48 * time.Hour).UTC().Format(time.RFC3339)
	if _, err := a.store.db.Exec("UPDATE meta SET value = ?", old); err != nil {
		t.Fatal(err)
	}
	a.catalog.baseURL += "missing/"
	if err := a.catalog.Update(t.Context()); err == nil {
		t.Error("an update without files must fail")
	}
	if _, err := a.store.CatalogSet(t.Context(), "100-1"); err != nil {
		t.Error(err)
	}
	if err := a.catalog.FetchImage(t.Context(), CatalogSet{SetNum: "5-1", ImgURL: "http://169.254.169.254/x"}); err == nil {
		t.Error("images from other hosts must be refused")
	}
	err := a.catalog.FetchImage(t.Context(), CatalogSet{SetNum: "5-1", ImgURL: a.catalog.imageURL + "moved.png"})
	if err == nil || !strings.Contains(err.Error(), "refused") {
		t.Errorf("redirect to another host: %v", err)
	}
}

func TestReopen(t *testing.T) {
	a := newApp(t)
	a.admin(t)
	if err := a.store.Close(); err != nil {
		t.Fatal(err)
	}
	s, err := openStore(a.dir)
	if err != nil {
		t.Fatal(err)
	}
	if n, err := s.CountUsers(t.Context()); n != 1 || err != nil {
		t.Errorf("%d accounts, %v", n, err)
	}
	if _, err := s.db.Exec("PRAGMA user_version = 999"); err != nil {
		t.Fatal(err)
	}
	_ = s.Close()
	if _, err := openStore(a.dir); err == nil {
		t.Error("a database from a newer version must be refused")
	}
	if data, _ := os.ReadFile(a.dir + "/brickstock.db"); bytes.Contains(data, []byte(testPassword)) {
		t.Error("the password is stored in plain text")
	}
}
