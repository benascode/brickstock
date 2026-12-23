package app

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"embed"
	"encoding/hex"
	"errors"
	"fmt"
	"html/template"
	"io/fs"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

//go:embed web
var webFiles embed.FS

// assets are the files that everybody may load.
var assets = []string{"style.css", "app.js", "rubik.woff2", "favicon.ico", "favicon.svg", "icon.svg", "icon-192.png", "icon-512.png", "app.webmanifest"}

// assetVersion changes with the content, so that browsers can keep the files.
var assetVersion = func() string {
	h := sha256.New()
	for _, name := range assets {
		b, err := webFiles.ReadFile("web/" + name)
		if err != nil {
			panic(err)
		}
		_, _ = h.Write(b)
	}
	return hex.EncodeToString(h.Sum(nil))[:12]
}()

const (
	cookieName  = "brickstock_session"
	searchLimit = 50
	maxForm     = 1 << 20
	maxBackup   = 20 << 30
)

type option struct{ Value, Label string }

var (
	conditions = []option{{"built", "Built"}, {"disassembled", "Taken apart"}, {"sealed", "Sealed"}}
	roles      = []option{{roleViewer, "Child (look, count parts)"}, {roleEditor, "Adult (add and edit)"}, {roleAdmin, "Admin (everything)"}}
)

func label(options []option, value string) string {
	for _, o := range options {
		if o.Value == value {
			return o.Label
		}
	}
	return ""
}

// userError is shown to the user. All other errors are logged only.
type userError struct {
	status  int
	message string
}

func (e userError) Error() string { return e.message }

func badRequest(message string) error { return userError{http.StatusBadRequest, message} }

type server struct {
	store   *Store
	catalog *Catalog
	library *Library
	data    string // folder of the database and files
	https   bool
	waiting chan struct{}                            // limits parallel logins
	pages   map[string]map[string]*template.Template // language and name
}

func newServer(store *Store, catalog *Catalog, library *Library, data string, https bool) (*server, error) {
	s := &server{store: store, catalog: catalog, library: library, data: data, https: https, waiting: make(chan struct{}, 32), pages: map[string]map[string]*template.Template{}}
	for _, language := range []string{german, english} {
		pages, err := parsePages(language)
		if err != nil {
			return nil, fmt.Errorf("language %s: %w", language, err)
		}
		s.pages[language] = pages
	}
	return s, nil
}

func parsePages(language string) (map[string]*template.Template, error) {
	t := func(text string) string { return translate(language, text) }
	funcs := template.FuncMap{
		"t":         t,
		"language":  func() string { return language },
		"color":     func(name string) string { return colorText(language, name) },
		"theme":     func(name string) string { return themeText(language, name) },
		"place":     func(name string) string { return placeName(language, name) },
		"condition": func(v string) string { return t(label(conditions, v)) },
		"part": func(v Set, show, color string, p Part) any {
			return struct {
				Set         Set
				Show, Color string
				Part        Part
			}{v, show, color, p}
		},
		"position": func(p Position, selectable bool) any {
			return struct {
				Position Position
				Select   bool
			}{p, selectable}
		},
		"partslink": partsLink,
		"supplier":  func(v string) string { return t(label(suppliers, v)) },
		"sets": func(n int) string {
			if n == 1 {
				return "1 Set"
			}
			return strconv.Itoa(n) + " Sets"
		},
		"asset": func(name string) string { return "/" + name + "?v=" + assetVersion },
		"date": func(d time.Time) string {
			if language == english {
				return d.Local().Format("2 Jan 2006")
			}
			return d.Local().Format("02.01.2006")
		},
		"megabytes": func(i Instruction) string {
			if language == english {
				return strings.Replace(i.Megabytes(), ",", ".", 1)
			}
			return i.Megabytes()
		},
		"instructiontitle": func(i Instruction) string { return instructionTitle(language, i) },
	}
	read := func(file string) (string, error) {
		source, err := webFiles.ReadFile(file)
		if err != nil || language == english {
			return string(source), err
		}
		translated, err := translatePage(string(source))
		if err != nil {
			return "", fmt.Errorf("%s: %w", file, err)
		}
		return translated, nil
	}
	layout, err := read("web/layout.html")
	if err != nil {
		return nil, err
	}
	files, err := fs.Glob(webFiles, "web/*.html")
	if err != nil {
		return nil, err
	}
	pages := map[string]*template.Template{}
	for _, f := range files {
		if f == "web/layout.html" {
			continue
		}
		source, err := read(f)
		if err != nil {
			return nil, err
		}
		page, err := template.New("").Funcs(funcs).Parse(layout)
		if err != nil {
			return nil, err
		}
		if page, err = page.Parse(source); err != nil {
			return nil, fmt.Errorf("%s: %w", f, err)
		}
		pages[strings.TrimSuffix(strings.TrimPrefix(f, "web/"), ".html")] = page
	}
	return pages, nil
}

type handler func(w http.ResponseWriter, r *http.Request, u *User) error

// Handler returns all routes.
func (s *server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		if _, err := s.store.CountUsers(r.Context()); err != nil {
			http.Error(w, "database unavailable", http.StatusServiceUnavailable)
		}
	})
	// The same address as in the page, so that the font is loaded only once.
	styles, err := webFiles.ReadFile("web/style.css")
	if err != nil {
		panic(err)
	}
	styles = bytes.ReplaceAll(styles, []byte("rubik.woff2"), []byte("rubik.woff2?v="+assetVersion))
	for _, name := range assets {
		mux.HandleFunc("GET /"+name, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Cache-Control", "no-cache")
			if r.URL.Query().Get("v") == assetVersion {
				w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
			}
			if strings.HasSuffix(name, ".webmanifest") {
				w.Header().Set("Content-Type", "application/manifest+json")
			}
			if name == "style.css" {
				w.Header().Set("Content-Type", "text/css; charset=utf-8")
				_, _ = w.Write(styles)
				return
			}
			http.ServeFileFS(w, r, webFiles, "web/"+name)
		})
	}

	anyone := func(*User) bool { return true }
	mux.Handle("GET /setup", s.handle(nil, s.setupForm))
	mux.Handle("POST /setup", s.handle(nil, s.setup))
	mux.Handle("POST /setup/restore", s.handleUpload(nil, maxBackup, s.setupRestore))
	mux.Handle("GET /login", s.handle(nil, s.loginForm))
	mux.Handle("POST /login", s.handle(nil, s.login))
	mux.Handle("POST /logout", s.handle(nil, s.logout))

	mux.Handle("GET /{$}", s.handle(anyone, s.listSets))
	mux.Handle("GET /sets/{id}", s.handle(anyone, s.showSet))
	mux.Handle("GET /images/{num}", s.handle(anyone, s.image))
	mux.Handle("GET /instructions/{id}", s.handle(anyone, s.showInstruction))
	mux.Handle("GET /pictures/{key}", s.handle(anyone, s.picture))
	mux.Handle("GET /missing", s.handle(anyone, s.listMissing))
	mux.Handle("GET /sets/{id}/parts", s.handle(anyone, s.listParts))
	mux.Handle("GET /sets/{id}/count", s.handle(anyone, s.showCount))
	mux.Handle("POST /sets/{id}/parts/{part}", s.handle(anyone, s.countPart))
	mux.Handle("POST /sets/{id}/figs/{fig}", s.handle(anyone, s.countFig))
	mux.Handle("GET /account", s.handle(anyone, s.accountForm))
	mux.Handle("POST /account/language", s.handle(anyone, s.setLanguage))
	mux.Handle("POST /account", s.handle(anyone, s.changePassword))

	mux.Handle("GET /add", s.handle((*User).CanEdit, s.searchCatalog))
	mux.Handle("GET /add/{num}", s.handle((*User).CanEdit, s.addForm))
	mux.Handle("POST /add/{num}", s.handle((*User).CanEdit, s.addSet))
	mux.Handle("POST /sets/{id}", s.handle((*User).CanEdit, s.updateSet))
	mux.Handle("POST /sets/{id}/delete", s.handle((*User).CanEdit, s.deleteSet))
	mux.Handle("POST /sets/{id}/instructions/search", s.handle((*User).CanEdit, s.searchInstructions))
	mux.Handle("POST /sets/{id}/instructions/upload", s.handleUpload((*User).CanEdit, maxInstruction, s.uploadInstruction))
	mux.Handle("POST /sets/{id}/instructions/{instruction}/delete", s.handle((*User).CanEdit, s.deleteInstruction))
	mux.Handle("POST /sets/{id}/count", s.handle((*User).CanEdit, s.countRest))
	mux.Handle("POST /sets/{id}/reset", s.handle((*User).CanEdit, s.resetCount))
	mux.Handle("GET /order", s.handle((*User).CanEdit, s.planOrder))
	mux.Handle("POST /order/retry", s.handle((*User).CanEdit, s.forgetUnavailable))
	mux.Handle("GET /orders", s.handle((*User).CanEdit, s.listOrders))
	mux.Handle("POST /orders", s.handle((*User).CanEdit, s.addOrder))
	mux.Handle("GET /orders/{id}", s.handle((*User).CanEdit, s.showOrder))
	mux.Handle("GET /orders/{id}/lego/{list}", s.handle((*User).CanEdit, s.legoList))
	mux.Handle("GET /orders/{id}/bricklink", s.handle((*User).CanEdit, s.brickLinkList))
	mux.Handle("POST /orders/{id}/items", s.handle((*User).CanEdit, s.updateOrder))
	mux.Handle("POST /orders/{id}/unavailable", s.handleUpload((*User).CanEdit, maxInstruction, s.readUnavailable))
	mux.Handle("POST /orders/{id}/delete", s.handle((*User).CanEdit, s.deleteOrder))
	mux.Handle("GET /locations", s.handle((*User).CanEdit, s.listLocations))
	mux.Handle("POST /locations", s.handle((*User).CanEdit, s.addLocation))
	mux.Handle("POST /locations/{id}", s.handle((*User).CanEdit, s.renameLocation))
	mux.Handle("POST /locations/{id}/delete", s.handle((*User).CanEdit, s.deleteLocation))

	mux.Handle("GET /admin/backup", s.handle((*User).IsAdmin, s.backup))
	mux.Handle("GET /admin/backup/previous", s.handle((*User).IsAdmin, s.previousBackup))
	mux.Handle("POST /admin/restore", s.handleUpload((*User).IsAdmin, maxBackup, s.restoreBackup))
	mux.Handle("GET /admin", s.handle((*User).IsAdmin, s.admin))
	mux.Handle("POST /admin/catalog", s.handle((*User).IsAdmin, s.updateCatalog))
	mux.Handle("POST /admin/users", s.handle((*User).IsAdmin, s.addUser))
	mux.Handle("POST /admin/users/{id}/role", s.handle((*User).IsAdmin, s.setRole))
	mux.Handle("POST /admin/users/{id}/password", s.handle((*User).IsAdmin, s.setPassword))
	mux.Handle("POST /admin/users/{id}/delete", s.handle((*User).IsAdmin, s.deleteUser))

	return observe(s.protect(http.NewCrossOriginProtection().Handler(mux)))
}

// protect sets the headers that apply to all answers.
func (s *server) protect(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		head := w.Header()
		head.Set("X-Content-Type-Options", "nosniff")
		head.Set("Content-Security-Policy", "default-src 'none'; script-src 'self'; connect-src 'self'; style-src 'self'; font-src 'self'; img-src 'self'; manifest-src 'self'; form-action 'self'; base-uri 'none'; frame-ancestors 'none'")
		head.Set("Referrer-Policy", "same-origin")
		head.Set("Cross-Origin-Opener-Policy", "same-origin")
		head.Set("Cross-Origin-Resource-Policy", "same-origin")
		if s.https {
			head.Set("Strict-Transport-Security", "max-age=31536000")
		}
		next.ServeHTTP(w, r)
	})
}

// handle wraps a handler with the login check and error pages. A nil allowed
// makes the route public.
func (s *server) handle(allowed func(*User) bool, h handler) http.Handler {
	return s.wrap(allowed, h, func(w http.ResponseWriter, r *http.Request) error {
		r.Body = http.MaxBytesReader(w, r.Body, maxForm)
		return r.ParseForm()
	})
}

// handleUpload is handle for file uploads. The handler reads the body itself:
// nothing of it may be read, let alone kept in memory, before the login check.
func (s *server) handleUpload(allowed func(*User) bool, limit int64, h handler) http.Handler {
	return s.wrap(allowed, h, func(w http.ResponseWriter, r *http.Request) error {
		r.Body = http.MaxBytesReader(w, r.Body, limit)
		return nil
	})
}

func (s *server) wrap(allowed func(*User) bool, h handler, prepare func(http.ResponseWriter, *http.Request) error) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		head := w.Header()
		head.Set("Cache-Control", "no-store")

		// FormValue ignores errors: half a form could clear fields. Read the form
		// before the login check, so a slow request cannot outlive its rights.
		formErr := prepare(w, r)
		u, err := s.currentUser(r)
		r = r.WithContext(context.WithValue(r.Context(), languageKey{}, languageOf(r, u)))
		if err == nil && allowed != nil {
			if u == nil {
				s.toLogin(w, r)
				return
			}
			if !allowed(u) {
				slog.WarnContext(r.Context(), "access denied", "user", u.ID, "method", r.Method, "path", r.URL.Path)
				err = userError{http.StatusForbidden, "You are not allowed to do this."}
			}
		}
		if err == nil && formErr != nil {
			err = badRequest("The form is incomplete or too large.")
		}
		if err == nil {
			err = h(w, r, u)
		}
		if err != nil {
			s.fail(w, r, u, err)
		}
	})
}

// allowSlow gives large files more time than the server allows for a request.
func allowSlow(w http.ResponseWriter) error {
	c, end := http.NewResponseController(w), time.Now().Add(2*time.Hour)
	return errors.Join(c.SetReadDeadline(end), c.SetWriteDeadline(end))
}

func (s *server) currentUser(r *http.Request) (*User, error) {
	c, err := r.Cookie(s.cookieName())
	if err != nil {
		return nil, nil
	}
	u, err := s.store.SessionUser(r.Context(), c.Value)
	if errors.Is(err, errNotFound) {
		return nil, nil
	}
	return u, err
}

func (s *server) toLogin(w http.ResponseWriter, r *http.Request) {
	target := "/login"
	if n, err := s.store.CountUsers(r.Context()); err == nil && n == 0 {
		target = "/setup"
	}
	http.Redirect(w, r, target, http.StatusSeeOther)
}

func (s *server) fail(w http.ResponseWriter, r *http.Request, u *User, err error) {
	var ue userError
	switch {
	case errors.As(err, &ue):
	case errors.Is(err, errNotFound):
		ue = userError{http.StatusNotFound, "This does not exist (any more)."}
	case errors.Is(err, errDuplicate):
		ue = userError{http.StatusConflict, "This name is already taken."}
	case errors.Is(err, errOwned):
		ue = userError{http.StatusConflict, "This set is already in the inventory."}
	case errors.Is(err, errCounted):
		ue = userError{http.StatusConflict, "Somebody else has counted this part in the meantime. Go back, reload the page and compare the numbers."}
	case errors.Is(err, errInUse):
		ue = userError{http.StatusConflict, "There are still sets here. Choose where to move them."}
	case errors.Is(err, errLastAdmin):
		ue = userError{http.StatusConflict, "At least one admin must remain."}
	case invalidText(err):
		ue = userError{http.StatusBadRequest, "The input contains invalid characters."}
	default:
		if r.Context().Err() == nil {
			slog.ErrorContext(r.Context(), "request failed", "method", r.Method, "path", r.URL.Path, "error", err)
		}
		ue = userError{http.StatusInternalServerError, "Something went wrong. The log has the details."}
	}
	if err := s.render(w, r, u, ue.status, "error", "Error", ue.message); err != nil {
		slog.ErrorContext(r.Context(), "cannot render error page", "error", err)
	}
}

type page struct {
	Title   string
	Section string // see sections
	User    *User
	Data    any
}

// sections maps pages to the entry of the main menu they belong to.
var sections = map[string]string{
	"sets": "sets", "set": "sets", "parts": "sets", "missing": "missing", "search": "add", "add": "add",
	"plan": "orders", "orders": "orders", "order": "orders", "locations": "more", "admin": "more", "account": "more",
}

func (s *server) render(w http.ResponseWriter, r *http.Request, u *User, status int, name, title string, data any) error {
	language := languageOf(r, u)
	if name != "set" { // the name of a set stays
		title = translate(language, title)
	}
	var buf bytes.Buffer
	if err := s.pages[language][name].ExecuteTemplate(&buf, "layout", page{title, sections[name], u, data}); err != nil {
		return err
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	_, _ = buf.WriteTo(w) // the client may be gone
	return nil
}

func redirect(w http.ResponseWriter, r *http.Request, target string) error {
	http.Redirect(w, r, target, http.StatusSeeOther) //nolint:gosec // G710: all targets are local paths
	return nil
}

func pathID(r *http.Request) (int64, error) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		return 0, errNotFound
	}
	return id, nil
}

// formID reads an optional ID from a form or query; empty means 0.
func formID(r *http.Request, key string) (int64, error) {
	v := r.FormValue(key)
	if v == "" {
		return 0, nil
	}
	id, err := strconv.ParseInt(v, 10, 64)
	if err != nil {
		return 0, badRequest("Invalid choice.")
	}
	return id, nil
}

// formQuery reads a search text.
func formQuery(r *http.Request) (string, error) {
	q := strings.TrimSpace(r.FormValue("q"))
	if utf8.RuneCountInString(q) > 200 {
		return "", badRequest("The search text is too long.")
	}
	return q, nil
}

func formName(r *http.Request) (string, error) {
	name := strings.TrimSpace(r.FormValue("name"))
	if n := utf8.RuneCountInString(name); n == 0 || n > 60 {
		return "", badRequest("The name must have 1 to 60 characters.")
	}
	return name, nil
}

func formPassword(r *http.Request, key string) (string, error) {
	p := r.FormValue(key)
	if n := utf8.RuneCountInString(p); n < minPassword || n > 200 {
		return "", badRequest(passwordLength)
	}
	return p, nil
}

func formOption(r *http.Request, key string, options []option) (string, error) {
	v := r.FormValue(key)
	if label(options, v) == "" {
		return "", badRequest("Invalid choice.")
	}
	return v, nil
}

// Login and accounts

// cookieName makes browsers refuse the cookie from other hosts and without
// HTTPS, where that is possible.
func (s *server) cookieName() string {
	if s.https {
		return "__Host-" + cookieName
	}
	return cookieName
}

func (s *server) setCookie(w http.ResponseWriter, token string, maxAge int) {
	http.SetCookie(w, &http.Cookie{ //nolint:gosec // G124: at home the app may run without HTTPS
		Name: s.cookieName(), Value: token, Path: "/", MaxAge: maxAge,
		HttpOnly: true, Secure: s.https, SameSite: http.SameSiteLaxMode,
	})
}

func (s *server) startSession(w http.ResponseWriter, r *http.Request, u *User) error {
	token, err := s.store.NewSession(r.Context(), u)
	if errors.Is(err, errNotFound) {
		return userError{http.StatusUnauthorized, "The password has just been changed. Sign in again."}
	}
	if err != nil {
		return err
	}
	slog.InfoContext(r.Context(), "logged in", "user", u.ID)
	s.setCookie(w, token, int(sessionLifetime.Seconds()))
	return redirect(w, r, "/")
}

func (s *server) setupForm(w http.ResponseWriter, r *http.Request, u *User) error {
	if n, err := s.store.CountUsers(r.Context()); err != nil {
		return err
	} else if n > 0 {
		return redirect(w, r, "/")
	}
	return s.render(w, r, u, http.StatusOK, "setup", "Setup", minPassword)
}

func (s *server) checkSetupCode(r *http.Request, code string) error {
	want, err := s.store.SetupCode(r.Context())
	if err != nil {
		return err
	}
	code = strings.ToUpper(strings.TrimSpace(code))
	if want == "" || subtle.ConstantTimeCompare([]byte(code), []byte(want)) != 1 {
		return badRequest("The setup code is wrong. It is in the log of the container.")
	}
	return nil
}

func (s *server) setup(w http.ResponseWriter, r *http.Request, _ *User) error {
	want, err := s.store.SetupCode(r.Context())
	if err != nil {
		return err
	}
	if want == "" { // there is an account
		return redirect(w, r, "/login")
	}
	if err := s.checkSetupCode(r, r.FormValue("code")); err != nil {
		return err
	}
	name, err := formName(r)
	if err != nil {
		return err
	}
	password, err := formPassword(r, "password")
	if err != nil {
		return err
	}
	if err := s.store.CreateFirstAdmin(r.Context(), name, password); errors.Is(err, errSetupDone) {
		return redirect(w, r, "/login")
	} else if err != nil {
		return err
	}
	u, err := s.store.Authenticate(r.Context(), name, password)
	if err != nil {
		return err
	}
	return s.startSession(w, r, u)
}

func (s *server) loginForm(w http.ResponseWriter, r *http.Request, u *User) error {
	if u != nil {
		return redirect(w, r, "/")
	}
	if n, err := s.store.CountUsers(r.Context()); err != nil {
		return err
	} else if n == 0 {
		return redirect(w, r, "/setup")
	}
	return s.render(w, r, nil, http.StatusOK, "login", "Sign in", "")
}

func (s *server) login(w http.ResponseWriter, r *http.Request, _ *User) error {
	name, password := strings.TrimSpace(r.FormValue("name")), r.FormValue("password")
	if len(name) > 240 || len(password) > 800 {
		return badRequest("Name or password is too long.")
	}
	select {
	case s.waiting <- struct{}{}:
		defer func() { <-s.waiting }()
	default:
		return userError{http.StatusServiceUnavailable, "Too many sign-ins at the same time. Try again in a moment."}
	}
	if ok, err := s.store.attemptLogin(r.Context(), name); err != nil {
		return err
	} else if !ok {
		slog.WarnContext(r.Context(), "login blocked, too many attempts")
		return s.render(w, r, nil, http.StatusTooManyRequests, "login", "Sign in", "Too many attempts. Wait a minute.")
	}
	u, err := s.store.Authenticate(r.Context(), name, password)
	if errors.Is(err, errNotFound) {
		slog.WarnContext(r.Context(), "login failed") // without the name: people type passwords there
		return s.render(w, r, nil, http.StatusUnauthorized, "login", "Sign in", "Name or password is wrong.")
	}
	if err != nil {
		return err
	}
	if err := s.store.loginSucceeded(r.Context(), name); err != nil {
		return err
	}
	return s.startSession(w, r, u)
}

func (s *server) logout(w http.ResponseWriter, r *http.Request, _ *User) error {
	if c, err := r.Cookie(s.cookieName()); err == nil {
		if err := s.store.EndSession(r.Context(), c.Value); err != nil {
			return err
		}
	}
	s.setCookie(w, "", -1)
	return redirect(w, r, "/login")
}

type accountData struct {
	MinPassword int
	Languages   []option
}

func (s *server) accountForm(w http.ResponseWriter, r *http.Request, u *User) error {
	return s.render(w, r, u, http.StatusOK, "account", "My account", accountData{minPassword, languages})
}

func (s *server) setLanguage(w http.ResponseWriter, r *http.Request, u *User) error {
	language, err := formOption(r, "language", languages)
	if err != nil {
		return err
	}
	if err := s.store.SetLanguage(r.Context(), u.ID, language); err != nil {
		return err
	}
	return redirect(w, r, "/account")
}

// confirm asks for the password again before something important.
func (s *server) confirm(r *http.Request, u *User, password string) (*User, error) {
	if ok, err := s.store.attemptLogin(r.Context(), u.Name); err != nil {
		return nil, err
	} else if !ok {
		return nil, userError{http.StatusTooManyRequests, "Too many attempts. Wait a minute."}
	}
	known, err := s.store.Authenticate(r.Context(), u.Name, password)
	if errors.Is(err, errNotFound) {
		slog.WarnContext(r.Context(), "wrong password for a change", "user", u.ID)
		return nil, badRequest("The current password is wrong.")
	}
	if err != nil {
		return nil, err
	}
	return known, s.store.loginSucceeded(r.Context(), u.Name)
}

func (s *server) changePassword(w http.ResponseWriter, r *http.Request, u *User) error {
	password, err := formPassword(r, "password")
	if err != nil {
		return err
	}
	old, err := s.confirm(r, u, r.FormValue("current"))
	if err != nil {
		return err
	}
	if err := s.store.SetPassword(r.Context(), u.ID, old.hash, password); err != nil {
		return err
	}
	slog.InfoContext(r.Context(), "password changed", "user", u.ID)
	if u, err = s.store.Authenticate(r.Context(), u.Name, password); err != nil {
		return err
	}
	return s.startSession(w, r, u)
}

type adminData struct {
	Users          []User
	Roles          []option
	MinPassword    int
	CatalogUpdated time.Time
	Updating       bool
	Previous       time.Time // when a restore replaced the data
}

func (s *server) admin(w http.ResponseWriter, r *http.Request, u *User) error {
	users, err := s.store.Users(r.Context())
	if err != nil {
		return err
	}
	updated, err := s.store.CatalogUpdatedAt(r.Context())
	if err != nil {
		return err
	}
	requested, err := s.store.meta(r.Context(), catalogRequested)
	if err != nil {
		return err
	}
	var previous time.Time
	if info, err := os.Stat(filepath.Join(s.data, beforeRestore)); err == nil {
		previous = info.ModTime()
	}
	return s.render(w, r, u, http.StatusOK, "admin", "Administration", adminData{users, roles, minPassword, updated, requested != "", previous})
}

func (s *server) updateCatalog(w http.ResponseWriter, r *http.Request, _ *User) error {
	err := s.store.RequestCatalog(r.Context())
	if errors.Is(err, errTooSoon) {
		return userError{http.StatusConflict, "The catalog is less than a day old. It must not be loaded more often."}
	}
	if err != nil {
		return err
	}
	return redirect(w, r, "/admin")
}

func (s *server) addUser(w http.ResponseWriter, r *http.Request, u *User) error {
	name, err := formName(r)
	if err != nil {
		return err
	}
	role, err := formOption(r, "role", roles)
	if err != nil {
		return err
	}
	password, err := formPassword(r, "password")
	if err != nil {
		return err
	}
	if err := s.store.AddUser(r.Context(), name, role, password); err != nil {
		return err
	}
	slog.InfoContext(r.Context(), "account added", "by", u.ID, "role", role)
	return redirect(w, r, "/admin")
}

func (s *server) setRole(w http.ResponseWriter, r *http.Request, u *User) error {
	id, err := pathID(r)
	if err != nil {
		return err
	}
	role, err := formOption(r, "role", roles)
	if err != nil {
		return err
	}
	if err := s.store.SetRole(r.Context(), id, role); err != nil {
		return err
	}
	slog.InfoContext(r.Context(), "role changed", "by", u.ID, "account", id, "role", role)
	return redirect(w, r, "/admin")
}

func (s *server) setPassword(w http.ResponseWriter, r *http.Request, u *User) error {
	id, err := pathID(r)
	if err != nil {
		return err
	}
	if id == u.ID { // there the old password is needed
		return badRequest("Change your own password under “My account”.")
	}
	password, err := formPassword(r, "password")
	if err != nil {
		return err
	}
	if err := s.store.SetPassword(r.Context(), id, "", password); err != nil {
		return err
	}
	slog.InfoContext(r.Context(), "password reset", "by", u.ID, "account", id)
	return redirect(w, r, "/admin")
}

func (s *server) deleteUser(w http.ResponseWriter, r *http.Request, u *User) error {
	id, err := pathID(r)
	if err != nil {
		return err
	}
	if err := s.store.DeleteUser(r.Context(), id); err != nil {
		return err
	}
	slog.InfoContext(r.Context(), "account deleted", "by", u.ID, "account", id)
	return redirect(w, r, "/admin")
}

// Sets

type listData struct {
	Sets       []Set
	Parts      int
	Filter     Filter
	Locations  []Location
	Conditions []option
}

func (s *server) listSets(w http.ResponseWriter, r *http.Request, u *User) error {
	location, err := formID(r, "location")
	if err != nil {
		return err
	}
	query, err := formQuery(r)
	if err != nil {
		return err
	}
	d := listData{Conditions: conditions, Filter: Filter{
		Query: query, LocationID: location, Condition: r.FormValue("condition"),
		Incomplete: r.FormValue("instructions") == "missing",
		Missing:    r.FormValue("parts") == "missing",
	}}
	if d.Sets, err = s.store.Sets(r.Context(), d.Filter); err != nil {
		return err
	}
	for _, v := range d.Sets {
		d.Parts += v.NumParts
	}
	if d.Locations, err = s.store.Locations(r.Context()); err != nil {
		return err
	}
	return s.render(w, r, u, http.StatusOK, "sets", "Sets", d)
}

type setData struct {
	Set          Set
	Locations    []Location
	Conditions   []option
	Instructions []Instruction
	Search       string
	Progress     Progress
}

func (s *server) showSet(w http.ResponseWriter, r *http.Request, u *User) error {
	v, err := s.setOf(r)
	if err != nil {
		return err
	}
	locations, err := s.store.Locations(r.Context())
	if err != nil {
		return err
	}
	d := setData{Set: v, Locations: locations, Conditions: conditions}
	if d.Instructions, err = s.store.Instructions(r.Context(), v.SetNum); err != nil {
		return err
	}
	if d.Search, err = s.store.InstructionSearch(r.Context(), v.SetNum); err != nil {
		return err
	}
	if d.Progress, err = s.progress(r.Context(), v.ID); err != nil {
		return err
	}
	return s.render(w, r, u, http.StatusOK, "set", v.Name, d)
}

type searchData struct {
	Query  string
	Sets   []CatalogSet
	Owned  map[string]int64 // sets that are in the inventory already
	More   bool
	Loaded bool
}

func (s *server) searchCatalog(w http.ResponseWriter, r *http.Request, u *User) error {
	query, err := formQuery(r)
	if err != nil {
		return err
	}
	d := searchData{Query: query}
	updated, err := s.store.CatalogUpdatedAt(r.Context())
	if err != nil {
		return err
	}
	d.Loaded = !updated.IsZero()
	if d.Query != "" {
		if d.Sets, err = s.store.SearchCatalog(r.Context(), d.Query, searchLimit+1); err != nil {
			return err
		}
		if d.More = len(d.Sets) > searchLimit; d.More {
			d.Sets = d.Sets[:searchLimit]
		}
		nums := make([]string, len(d.Sets))
		for i, c := range d.Sets {
			nums[i] = c.SetNum
		}
		if d.Owned, err = ownedSets(r.Context(), s.store.db, nums...); err != nil {
			return err
		}
	}
	return s.render(w, r, u, http.StatusOK, "search", "Add a set", d)
}

func (s *server) addForm(w http.ResponseWriter, r *http.Request, u *User) error {
	c, err := s.store.CatalogSet(r.Context(), r.PathValue("num"))
	if err != nil {
		return err
	}
	owned, err := ownedSets(r.Context(), s.store.db, c.SetNum)
	if err != nil {
		return err
	}
	locations, err := s.store.Locations(r.Context())
	if err != nil {
		return err
	}
	return s.render(w, r, u, http.StatusOK, "add", "Add a set", setData{Set: Set{CatalogSet: c, ID: owned[c.SetNum]}, Locations: locations, Conditions: conditions})
}

// readSetForm reads the fields that belong to a physical set.
func readSetForm(r *http.Request, v *Set) (err error) {
	if v.LocationID, err = formID(r, "location"); err != nil {
		return err
	}
	if v.Condition, err = formOption(r, "condition", conditions); err != nil {
		return err
	}
	v.Notes = strings.TrimSpace(r.FormValue("notes"))
	if utf8.RuneCountInString(v.Notes) > 2000 {
		return badRequest("The note can have at most 2000 characters.")
	}
	return nil
}

// locationGone explains a set form that names a location deleted meanwhile.
func locationGone(err error) error {
	if errors.Is(err, errInUse) {
		return badRequest("This location does not exist any more.")
	}
	return err
}

func (s *server) addSet(w http.ResponseWriter, r *http.Request, _ *User) error {
	c, err := s.store.CatalogSet(r.Context(), r.PathValue("num"))
	if err != nil {
		return err
	}
	v := Set{CatalogSet: c}
	if err := readSetForm(r, &v); err != nil {
		return err
	}
	if v.ID, err = s.store.AddSet(r.Context(), v); err != nil {
		return locationGone(err)
	}
	return redirect(w, r, v.URL())
}

func (s *server) updateSet(w http.ResponseWriter, r *http.Request, _ *User) error {
	id, err := pathID(r)
	if err != nil {
		return err
	}
	v := Set{ID: id}
	if err := readSetForm(r, &v); err != nil {
		return err
	}
	if err := s.store.UpdateSet(r.Context(), v); err != nil {
		return locationGone(err)
	}
	return redirect(w, r, v.URL())
}

func (s *server) deleteSet(w http.ResponseWriter, r *http.Request, _ *User) error {
	id, err := pathID(r)
	if err != nil {
		return err
	}
	if err := s.store.DeleteSet(r.Context(), id); err != nil {
		return err
	}
	return redirect(w, r, "/")
}

func (s *server) image(w http.ResponseWriter, r *http.Request, _ *User) error {
	path := s.catalog.ImagePath(r.PathValue("num"))
	if path == "" {
		return errNotFound
	}
	return serveImage(w, r, path)
}

// serveImage sends a picture, or a placeholder until the worker has loaded it.
func serveImage(w http.ResponseWriter, r *http.Request, path string) error {
	data, err := os.ReadFile(path) //nolint:gosec // G304: the callers check the name
	if errors.Is(err, fs.ErrNotExist) {
		http.ServeFileFS(w, r, webFiles, "web/placeholder.svg")
		return nil
	}
	if err != nil {
		return err
	}
	w.Header().Set("Cache-Control", "private, max-age=3600")
	w.Header().Set("Content-Type", http.DetectContentType(data))
	_, _ = w.Write(data) // the client may be gone
	return nil
}

// Locations

func (s *server) listLocations(w http.ResponseWriter, r *http.Request, u *User) error {
	locations, err := s.store.Locations(r.Context())
	if err != nil {
		return err
	}
	return s.render(w, r, u, http.StatusOK, "locations", "Locations", locations)
}

func (s *server) addLocation(w http.ResponseWriter, r *http.Request, _ *User) error {
	name, err := formName(r)
	if err != nil {
		return err
	}
	if err := s.store.AddLocation(r.Context(), name); err != nil {
		return err
	}
	return redirect(w, r, "/locations")
}

func (s *server) renameLocation(w http.ResponseWriter, r *http.Request, _ *User) error {
	id, err := pathID(r)
	if err != nil {
		return err
	}
	name, err := formName(r)
	if err != nil {
		return err
	}
	if err := s.store.RenameLocation(r.Context(), id, name); err != nil {
		return err
	}
	return redirect(w, r, "/locations")
}

func (s *server) deleteLocation(w http.ResponseWriter, r *http.Request, _ *User) error {
	id, err := pathID(r)
	if err != nil {
		return err
	}
	moveTo, err := formID(r, "move_to")
	if err != nil {
		return err
	}
	if err := s.store.DeleteLocation(r.Context(), id, moveTo); err != nil {
		return err
	}
	return redirect(w, r, "/locations")
}

// ImageURL returns the address of the local image.
func (c CatalogSet) ImageURL() string { return "/images/" + url.PathEscape(c.SetNum) }
