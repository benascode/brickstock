package app

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"mime/multipart"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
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
	if _, err := a.store.db.Exec("UPDATE meta SET value = ?", old); err != nil {
		t.Fatal(err)
	}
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
		if _, err := a.store.db.Exec("INSERT INTO set_figs VALUES ('300-1', 'fig-1', 'Driver', '', 1)"); err != nil {
			t.Fatal(err)
		}
		if missing() != 0 {
			t.Error("an empty list must wait for the next update")
		}
		if _, err := a.store.db.Exec("UPDATE part_imports SET imported_at = imported_at - 60"); err != nil {
			t.Fatal(err)
		}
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
	b.do(200, "POST", "/add/100-1", "condition", "built")
	mustContain(t, b.do(200, "GET", "/sets/1/parts"), "wird gerade geladen")
	for range 2 { // the second time there is nothing to do
		if err := a.catalog.ImportParts(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	<-a.catalog.wake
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
	b.do(200, "POST", brick, "found", "1", "all", "3")
	mustContain(t, b.do(200, "GET", "/missing"), "Es fehlt nichts")
	b.do(200, "POST", brick, "found", "99")
	mustContain(t, b.do(200, "GET", "/sets/1"), `missing">0<`)
	b.do(200, "POST", brick, "found", "")
	mustContain(t, b.do(200, "GET", "/sets/1/parts?show=open"), "Brick 2 x 4")
	b.do(200, "POST", "/sets/1/reset")
	mustContain(t, b.do(200, "GET", "/sets/1"), `counted">0<`)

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
	if got := strings.TrimSpace(string(body)); got != `{"progress":{"total":6,"counted":3,"missing":1},"state":"missing","found":"2"}` {
		t.Errorf("unexpected answer %s", got)
	}
	b.do(200, "POST", "/sets/1/delete")
	mustContain(t, b.do(200, "GET", "/sets/2"), `counted">0<`)
}

// counted returns an app with two copies of a set, one with 2 and one with 3
// missing red bricks and with a missing torso without a LEGO number.
func counted(t *testing.T) (*app, *browser) {
	t.Helper()
	a := newApp(t)
	b := a.admin(t)
	b.do(200, "POST", "/add/100-1", "condition", "built")
	b.do(200, "POST", "/add/100-1", "condition", "built")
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
	elements := map[string]string{}
	for i := range legoListSize + 1 {
		n := strconv.Itoa(5000 + i)
		list.parts[partKey{"", n, "4"}] = &Part{Name: n, Color: "Red", Quantity: 1}
		elements[n+":4"] = "9" + n
	}
	if err := a.store.savePartLists(t.Context(), map[string]*partList{"100-1": list}); err != nil {
		t.Fatal(err)
	}
	if _, err := a.store.db.Exec("INSERT INTO part_counts SELECT 1, id, 0 FROM set_parts"); err != nil {
		t.Fatal(err)
	}
	if _, err := a.store.AddOrder(t.Context(), supplierLEGO, []int64{1}, elements); err != nil {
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
	if err := a.library.Add(t.Context(), Instruction{SetNum: "100-1", Title: "Scan"}, strings.NewReader("%PDF-1.4 scan")); err != nil {
		t.Fatal(err)
	}
	backup := b.do(200, "GET", "/admin/backup")

	dir := filepath.Join(t.TempDir(), "new")
	if err := restore(t.Context(), dir, strings.NewReader(backup)); err != nil {
		t.Fatal(err)
	}
	if err := restore(t.Context(), dir, strings.NewReader(backup)); err == nil {
		t.Error("restore must not overwrite data")
	}
	s, err := openStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if v, err := s.Set(t.Context(), 1); err != nil || v.Missing != 2 || !v.HasInstructions {
		t.Errorf("restored set %+v, %v", v, err)
	}
	i, err := s.Instruction(t.Context(), 1)
	if err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(newLibrary(s, dir).path(i)); string(data) != "%PDF-1.4 scan" || err != nil {
		t.Errorf("restored instruction %q, %v", data, err)
	}
	var sessions int
	if err := s.db.QueryRow("SELECT count(*) FROM sessions").Scan(&sessions); err != nil || sessions != 0 {
		t.Errorf("%d sessions in the backup, %v", sessions, err)
	}

	for name, data := range map[string]string{"cut off": backup[:len(backup)/2], "empty": "", "not a backup": strings.Repeat("x", 2048)} {
		dir := t.TempDir()
		if err := restore(t.Context(), dir, strings.NewReader(data)); err == nil {
			t.Errorf("%s: restore must fail", name)
		}
		if files, _ := os.ReadDir(dir); len(files) != 0 {
			t.Errorf("%s: %d files left behind", name, len(files))
		}
	}
	var empty bytes.Buffer
	ew := tar.NewWriter(&empty)
	_ = ew.WriteHeader(&tar.Header{Name: databaseFile, Mode: 0o600, Size: 4096})
	_, _ = ew.Write(make([]byte, 4096))
	_ = ew.WriteHeader(&tar.Header{Name: endOfBackup, Mode: 0o600})
	_ = ew.Close()
	if err := restore(t.Context(), t.TempDir(), &empty); err == nil {
		t.Error("an empty database must be refused")
	}
	if _, err := a.store.db.Exec("UPDATE instructions SET file = '../brickstock.db'"); err != nil {
		t.Fatal(err)
	}
	if err := restore(t.Context(), t.TempDir(), strings.NewReader(b.do(200, "GET", "/admin/backup"))); err == nil {
		t.Error("a file name outside of the folder must be refused")
	}
	var evil bytes.Buffer
	tw := tar.NewWriter(&evil)
	_ = tw.WriteHeader(&tar.Header{Name: "images/../../evil", Mode: 0o600, Size: 1})
	_, _ = tw.Write([]byte("x"))
	_ = tw.Close()
	if err := restore(t.Context(), t.TempDir(), &evil); err == nil || !strings.Contains(err.Error(), "unexpected entry") {
		t.Errorf("path outside of the folder: %v", err)
	}
	if files, _ := filepath.Glob(filepath.Join(a.dir, ".backup-*")); len(files) != 0 {
		t.Errorf("left behind: %v", files)
	}
}
