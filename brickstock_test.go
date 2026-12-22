package main

import (
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/iotest"
	"time"
)

const testPassword = "correct horse"

var testFiles = map[string]string{
	"themes": "id,name,parent_id\n1,Technic,\n2,Racing,1\n",
	"sets": "set_num,name,year,theme_id,num_parts,img_url\n" +
		"100-1,\"Car, red\",1999,2,50,IMAGE/100.png\n" +
		"1000-1,100% Crane,2001,1,900,\n" +
		"300-1,Old,1981,1,10,\n300-2,New,2000,1,20,\n",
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

	library := newLibrary(store, dir)
	library.pageURL = source.URL + "/page/"
	library.pdfURL = source.URL + "/pdf/"
	library.delay = 0
	mux.HandleFunc("/page/100", func(w http.ResponseWriter, _ *http.Request) {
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

	s, err := newServer(store, catalog, library, false)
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
	for _, p := range []string{"/add/100-1", "/sets/1", "/sets/1/delete", "/locations", "/locations/1", "/locations/1/delete",
		"/sets/1/instructions/search", "/sets/1/instructions/upload", "/sets/1/instructions/1/delete"} {
		viewer.do(403, "POST", p, "condition", "built", "name", "x")
	}
	for _, p := range []string{"/admin/catalog", "/admin/users", "/admin/users/1/role", "/admin/users/1/password", "/admin/users/1/delete"} {
		viewer.do(403, "POST", p)
		editor.do(403, "POST", p)
	}
	for _, p := range []string{"/", "/sets/1", "/images/100-1", "/instructions/1", "/locations", "/admin", "/account"} {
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
	if err != nil || len(list) != 1 || list[0].Title != "Bauanleitung 2" {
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
}

func TestInstructionWorker(t *testing.T) {
	a := newApp(t)
	b := a.admin(t)
	ctx, cancel := context.WithCancel(t.Context())
	stopped := make(chan struct{})
	go func() { a.library.Run(ctx); close(stopped) }()
	b.do(200, "POST", "/add/100-1", "condition", "built") // wakes the worker
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		if state, _ := a.store.InstructionSearch(t.Context(), "100-1"); state == searchDone {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the worker did not finish the search")
		}
	}
	cancel()
	<-stopped
	if n := a.files(t); n != 3 {
		t.Errorf("%d files, want 3", n)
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
