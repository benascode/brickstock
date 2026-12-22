package app

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"embed"
	"errors"
	"html/template"
	"io/fs"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

//go:embed web
var webFiles embed.FS

const (
	cookieName  = "brickstock_session"
	searchLimit = 50
	maxForm     = 1 << 20
)

type option struct{ Value, Label string }

var (
	conditions = []option{{"built", "Gebaut"}, {"disassembled", "Zerlegt"}, {"sealed", "Originalverpackt"}}
	roles      = []option{{roleViewer, "Kind (ansehen, Teile zählen)"}, {roleEditor, "Erwachsen (erfassen)"}, {roleAdmin, "Admin (alles)"}}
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
	store     *Store
	catalog   *Catalog
	library   *Library
	data      string // folder of the database and files
	https     bool
	setupCode string // needed to create the first account
	logins    throttle
	waiting   chan struct{} // limits parallel logins
	pages     map[string]*template.Template
}

func newServer(store *Store, catalog *Catalog, library *Library, data string, https bool) (*server, error) {
	s := &server{store: store, catalog: catalog, library: library, data: data, https: https, setupCode: rand.Text()[:12], waiting: make(chan struct{}, 32), pages: map[string]*template.Template{}}
	funcs := template.FuncMap{
		"condition": func(v string) string { return label(conditions, v) },
		"part": func(v Set, show string, p Part) any {
			return struct {
				Set  Set
				Show string
				Part Part
			}{v, show, p}
		},
		"position": func(p Position, selectable bool) any {
			return struct {
				Position Position
				Select   bool
			}{p, selectable}
		},
		"supplier": func(v string) string { return label(suppliers, v) },
		"sets": func(n int) string {
			if n == 1 {
				return "1 Set"
			}
			return strconv.Itoa(n) + " Sets"
		},
		"date": func(t time.Time) string { return t.Local().Format("02.01.2006") },
	}
	files, err := fs.Glob(webFiles, "web/*.html")
	if err != nil {
		return nil, err
	}
	for _, f := range files {
		if f == "web/layout.html" {
			continue
		}
		t, err := template.New("").Funcs(funcs).ParseFS(webFiles, "web/layout.html", f)
		if err != nil {
			return nil, err
		}
		s.pages[strings.TrimSuffix(strings.TrimPrefix(f, "web/"), ".html")] = t
	}
	return s, nil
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
	for _, name := range []string{"style.css", "icon.svg", "app.js"} {
		mux.HandleFunc("GET /"+name, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Cache-Control", "no-cache")
			http.ServeFileFS(w, r, webFiles, "web/"+name)
		})
	}

	anyone := func(*User) bool { return true }
	mux.Handle("GET /setup", s.handle(nil, s.setupForm))
	mux.Handle("POST /setup", s.handle(nil, s.setup))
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
	mux.Handle("POST /sets/{id}/parts/{part}", s.handle(anyone, s.countPart))
	mux.Handle("POST /sets/{id}/figs/{fig}", s.handle(anyone, s.countFig))
	mux.Handle("GET /account", s.handle(anyone, s.accountForm))
	mux.Handle("POST /account", s.handle(anyone, s.changePassword))

	mux.Handle("GET /add", s.handle((*User).CanEdit, s.searchCatalog))
	mux.Handle("GET /add/{num}", s.handle((*User).CanEdit, s.addForm))
	mux.Handle("POST /add/{num}", s.handle((*User).CanEdit, s.addSet))
	mux.Handle("POST /sets/{id}", s.handle((*User).CanEdit, s.updateSet))
	mux.Handle("POST /sets/{id}/delete", s.handle((*User).CanEdit, s.deleteSet))
	mux.Handle("POST /sets/{id}/instructions/search", s.handle((*User).CanEdit, s.searchInstructions))
	mux.Handle("POST /sets/{id}/instructions/upload", s.handleUpload((*User).CanEdit, s.uploadInstruction))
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
	mux.Handle("POST /orders/{id}/unavailable", s.handleUpload((*User).CanEdit, s.readUnavailable))
	mux.Handle("POST /orders/{id}/delete", s.handle((*User).CanEdit, s.deleteOrder))
	mux.Handle("GET /locations", s.handle((*User).CanEdit, s.listLocations))
	mux.Handle("POST /locations", s.handle((*User).CanEdit, s.addLocation))
	mux.Handle("POST /locations/{id}", s.handle((*User).CanEdit, s.renameLocation))
	mux.Handle("POST /locations/{id}/delete", s.handle((*User).CanEdit, s.deleteLocation))

	mux.Handle("GET /admin/backup", s.handle((*User).IsAdmin, s.backup))
	mux.Handle("GET /admin", s.handle((*User).IsAdmin, s.admin))
	mux.Handle("POST /admin/catalog", s.handle((*User).IsAdmin, s.updateCatalog))
	mux.Handle("POST /admin/users", s.handle((*User).IsAdmin, s.addUser))
	mux.Handle("POST /admin/users/{id}/role", s.handle((*User).IsAdmin, s.setRole))
	mux.Handle("POST /admin/users/{id}/password", s.handle((*User).IsAdmin, s.setPassword))
	mux.Handle("POST /admin/users/{id}/delete", s.handle((*User).IsAdmin, s.deleteUser))

	return http.NewCrossOriginProtection().Handler(mux)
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
func (s *server) handleUpload(allowed func(*User) bool, h handler) http.Handler {
	return s.wrap(allowed, h, func(w http.ResponseWriter, r *http.Request) error {
		r.Body = http.MaxBytesReader(w, r.Body, maxInstruction)
		return nil
	})
}

func (s *server) wrap(allowed func(*User) bool, h handler, prepare func(http.ResponseWriter, *http.Request) error) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		head := w.Header()
		head.Set("Content-Security-Policy", "default-src 'none'; script-src 'self'; connect-src 'self'; style-src 'self'; img-src 'self'; form-action 'self'; base-uri 'none'; frame-ancestors 'none'")
		head.Set("X-Content-Type-Options", "nosniff")
		head.Set("Referrer-Policy", "same-origin")
		head.Set("Cache-Control", "no-store")

		// FormValue ignores errors: half a form could clear fields. Read the form
		// before the login check, so a slow request cannot outlive its rights.
		formErr := prepare(w, r)
		u, err := s.currentUser(r)
		if err == nil && allowed != nil {
			if u == nil {
				s.toLogin(w, r)
				return
			}
			if !allowed(u) {
				err = userError{http.StatusForbidden, "Dafür fehlt dir die Berechtigung."}
			}
		}
		if err == nil && formErr != nil {
			err = badRequest("Das Formular ist unvollständig oder zu gross.")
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
	c, err := r.Cookie(cookieName)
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
		ue = userError{http.StatusNotFound, "Das gibt es nicht (mehr)."}
	case errors.Is(err, errDuplicate):
		ue = userError{http.StatusConflict, "Diesen Namen gibt es schon."}
	case errors.Is(err, errInUse):
		ue = userError{http.StatusConflict, "Hier sind noch Sets. Wähle, wohin sie umziehen."}
	case errors.Is(err, errLastAdmin):
		ue = userError{http.StatusConflict, "Es muss mindestens ein Admin übrig bleiben."}
	default:
		if r.Context().Err() == nil {
			slog.Error("request failed", "method", r.Method, "path", r.URL.Path, "error", err)
		}
		ue = userError{http.StatusInternalServerError, "Da ist etwas schiefgelaufen. Details stehen im Log."}
	}
	if err := s.render(w, u, ue.status, "error", "Fehler", ue.message); err != nil {
		slog.Error("cannot render error page", "error", err)
	}
}

type page struct {
	Title string
	User  *User
	Data  any
}

func (s *server) render(w http.ResponseWriter, u *User, status int, name, title string, data any) error {
	var buf bytes.Buffer
	if err := s.pages[name].ExecuteTemplate(&buf, "layout", page{title, u, data}); err != nil {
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
		return 0, badRequest("Ungültige Auswahl.")
	}
	return id, nil
}

// formQuery reads a search text.
func formQuery(r *http.Request) (string, error) {
	q := strings.TrimSpace(r.FormValue("q"))
	if utf8.RuneCountInString(q) > 200 {
		return "", badRequest("Der Suchtext ist zu lang.")
	}
	return q, nil
}

func formName(r *http.Request) (string, error) {
	name := strings.TrimSpace(r.FormValue("name"))
	if n := utf8.RuneCountInString(name); n == 0 || n > 60 {
		return "", badRequest("Der Name muss 1 bis 60 Zeichen lang sein.")
	}
	return name, nil
}

func formPassword(r *http.Request, key string) (string, error) {
	p := r.FormValue(key)
	if n := utf8.RuneCountInString(p); n < minPassword || n > 200 {
		return "", badRequest("Das Passwort muss mindestens " + strconv.Itoa(minPassword) + " Zeichen lang sein.")
	}
	return p, nil
}

func formOption(r *http.Request, key string, options []option) (string, error) {
	v := r.FormValue(key)
	if label(options, v) == "" {
		return "", badRequest("Ungültige Auswahl.")
	}
	return v, nil
}

// Login and accounts

func (s *server) setCookie(w http.ResponseWriter, token string, maxAge int) {
	http.SetCookie(w, &http.Cookie{ //nolint:gosec // G124: at home the app may run without HTTPS
		Name: cookieName, Value: token, Path: "/", MaxAge: maxAge,
		HttpOnly: true, Secure: s.https, SameSite: http.SameSiteLaxMode,
	})
}

func (s *server) startSession(w http.ResponseWriter, r *http.Request, u *User) error {
	token, err := s.store.NewSession(r.Context(), u)
	if errors.Is(err, errNotFound) {
		return userError{http.StatusUnauthorized, "Das Passwort wurde gerade geändert. Melde dich neu an."}
	}
	if err != nil {
		return err
	}
	s.setCookie(w, token, int(sessionLifetime.Seconds()))
	return redirect(w, r, "/")
}

func (s *server) setupForm(w http.ResponseWriter, r *http.Request, u *User) error {
	if n, err := s.store.CountUsers(r.Context()); err != nil {
		return err
	} else if n > 0 {
		return redirect(w, r, "/")
	}
	return s.render(w, u, http.StatusOK, "setup", "Einrichten", minPassword)
}

func (s *server) setup(w http.ResponseWriter, r *http.Request, _ *User) error {
	code := strings.ToUpper(strings.TrimSpace(r.FormValue("code")))
	if subtle.ConstantTimeCompare([]byte(code), []byte(s.setupCode)) != 1 {
		return badRequest("Der Einrichtungscode stimmt nicht. Er steht im Log des Containers.")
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
	return s.render(w, nil, http.StatusOK, "login", "Anmelden", "")
}

func (s *server) login(w http.ResponseWriter, r *http.Request, _ *User) error {
	name, password := strings.TrimSpace(r.FormValue("name")), r.FormValue("password")
	if len(name) > 240 || len(password) > 800 {
		return badRequest("Name oder Passwort ist zu lang.")
	}
	select {
	case s.waiting <- struct{}{}:
		defer func() { <-s.waiting }()
	default:
		return userError{http.StatusServiceUnavailable, "Zu viele Anmeldungen gleichzeitig. Versuche es gleich nochmals."}
	}
	if !s.logins.attempt(name) {
		return s.render(w, nil, http.StatusTooManyRequests, "login", "Anmelden", "Zu viele Versuche. Warte eine Minute.")
	}
	u, err := s.store.Authenticate(r.Context(), name, password)
	if errors.Is(err, errNotFound) {
		return s.render(w, nil, http.StatusUnauthorized, "login", "Anmelden", "Name oder Passwort stimmt nicht.")
	}
	if err != nil {
		return err
	}
	s.logins.success(name)
	return s.startSession(w, r, u)
}

func (s *server) logout(w http.ResponseWriter, r *http.Request, _ *User) error {
	if c, err := r.Cookie(cookieName); err == nil {
		if err := s.store.EndSession(r.Context(), c.Value); err != nil {
			return err
		}
	}
	s.setCookie(w, "", -1)
	return redirect(w, r, "/login")
}

func (s *server) accountForm(w http.ResponseWriter, _ *http.Request, u *User) error {
	return s.render(w, u, http.StatusOK, "account", "Mein Konto", minPassword)
}

func (s *server) changePassword(w http.ResponseWriter, r *http.Request, u *User) error {
	password, err := formPassword(r, "password")
	if err != nil {
		return err
	}
	if !s.logins.attempt(u.Name) {
		return userError{http.StatusTooManyRequests, "Zu viele Versuche. Warte eine Minute."}
	}
	old, err := s.store.Authenticate(r.Context(), u.Name, r.FormValue("current"))
	if errors.Is(err, errNotFound) {
		return badRequest("Das bisherige Passwort stimmt nicht.")
	}
	if err != nil {
		return err
	}
	s.logins.success(u.Name)
	if err := s.store.SetPassword(r.Context(), u.ID, old.hash, password); err != nil {
		return err
	}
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
}

func (s *server) admin(w http.ResponseWriter, r *http.Request, u *User) error {
	users, err := s.store.Users(r.Context())
	if err != nil {
		return err
	}
	updated, err := s.catalog.UpdatedAt(r.Context())
	if err != nil {
		return err
	}
	return s.render(w, u, http.StatusOK, "admin", "Verwaltung", adminData{users, roles, minPassword, updated})
}

func (s *server) updateCatalog(w http.ResponseWriter, r *http.Request, _ *User) error {
	if err := allowSlow(w); err != nil {
		return err
	}
	// Finish the update even if the browser gives up waiting.
	err := s.catalog.Update(context.WithoutCancel(r.Context()))
	if errors.Is(err, errTooSoon) {
		return userError{http.StatusConflict, "Der Katalog ist weniger als einen Tag alt. Öfter darf er nicht geladen werden."}
	}
	if err != nil {
		slog.Warn("catalog update failed", "error", err)
		return userError{http.StatusBadGateway, "Der Katalog konnte nicht geladen werden. Details stehen im Log."}
	}
	return redirect(w, r, "/admin")
}

func (s *server) addUser(w http.ResponseWriter, r *http.Request, _ *User) error {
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
	return redirect(w, r, "/admin")
}

func (s *server) setRole(w http.ResponseWriter, r *http.Request, _ *User) error {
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
	return redirect(w, r, "/admin")
}

func (s *server) setPassword(w http.ResponseWriter, r *http.Request, _ *User) error {
	id, err := pathID(r)
	if err != nil {
		return err
	}
	password, err := formPassword(r, "password")
	if err != nil {
		return err
	}
	if err := s.store.SetPassword(r.Context(), id, "", password); err != nil {
		return err
	}
	return redirect(w, r, "/admin")
}

func (s *server) deleteUser(w http.ResponseWriter, r *http.Request, _ *User) error {
	id, err := pathID(r)
	if err != nil {
		return err
	}
	if err := s.store.DeleteUser(r.Context(), id); err != nil {
		return err
	}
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
	return s.render(w, u, http.StatusOK, "sets", "Sets", d)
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
	return s.render(w, u, http.StatusOK, "set", v.Name, d)
}

type searchData struct {
	Query  string
	Sets   []CatalogSet
	More   bool
	Loaded bool
}

func (s *server) searchCatalog(w http.ResponseWriter, r *http.Request, u *User) error {
	query, err := formQuery(r)
	if err != nil {
		return err
	}
	d := searchData{Query: query}
	updated, err := s.catalog.UpdatedAt(r.Context())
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
	}
	return s.render(w, u, http.StatusOK, "search", "Set erfassen", d)
}

func (s *server) addForm(w http.ResponseWriter, r *http.Request, u *User) error {
	c, err := s.store.CatalogSet(r.Context(), r.PathValue("num"))
	if err != nil {
		return err
	}
	locations, err := s.store.Locations(r.Context())
	if err != nil {
		return err
	}
	return s.render(w, u, http.StatusOK, "add", "Set erfassen", setData{Set: Set{CatalogSet: c}, Locations: locations, Conditions: conditions})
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
		return badRequest("Die Notiz darf höchstens 2000 Zeichen lang sein.")
	}
	return nil
}

// locationGone explains a set form that names a location deleted meanwhile.
func locationGone(err error) error {
	if errors.Is(err, errInUse) {
		return badRequest("Diesen Standort gibt es nicht mehr.")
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
	s.library.Wake()
	s.catalog.Wake()
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	if err := s.catalog.FetchImage(ctx, c); err != nil {
		slog.Warn("cannot fetch image, trying again later", "set", c.SetNum, "error", err)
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
	return serveImage(w, path)
}

func serveImage(w http.ResponseWriter, path string) error {
	data, err := os.ReadFile(path) //nolint:gosec // G304: the callers check the name
	if errors.Is(err, fs.ErrNotExist) {
		return errNotFound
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
	return s.render(w, u, http.StatusOK, "locations", "Standorte", locations)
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
