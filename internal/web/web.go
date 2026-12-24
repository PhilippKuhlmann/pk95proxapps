// Package web is what the program answers over HTTP: the own interface with its sign-in, and the API for
// PK95 Core. Under Core the interface is off.
package web

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/a-h/templ"

	"pk95proxapps/internal/api"
	"pk95proxapps/internal/config"
	"pk95proxapps/internal/demo"
	"pk95proxapps/internal/engine"
	"pk95proxapps/internal/live"
	"pk95proxapps/internal/pages"
	"pk95proxapps/internal/passkeys"
	"pk95proxapps/internal/store"
	"pk95proxapps/internal/ui"
)

type Server struct {
	cfg    *config.Config
	store  *store.Store
	engine *engine.Engine
	api    *api.API
	log    *slog.Logger

	// the own interface, unset under Core
	live     *live.Engine
	env      *ui.Env
	public   fs.FS
	passkeys *passkeys.Service
	logins   *limiter // wrong passwords
	asks     *limiter // passkey requests per client
}

// New puts the server together. public is the folder with the built files, images and fonts.
func New(e *engine.Engine, public fs.FS) (*Server, error) {
	s := &Server{cfg: e.Config, store: e.Store, engine: e, api: api.New(e), log: e.Log}
	if s.cfg.Core {
		return s, nil
	}
	env, err := ui.NewEnv(public)
	if err != nil {
		return nil, err
	}
	s.env, s.public, s.logins, s.asks = env, public, newLimiter(8, 10*time.Minute), newLimiter(30, time.Minute)
	s.passkeys = passkeys.New(s.store, s.cfg.AppURL, s.cfg.AppKey, s.now)
	s.live = live.New(s.store.Crypt.Derive("live"))
	s.live.CheckToken = validToken
	// the address 1.x uses: a page that stayed open over the change of versions is told to load again
	address := sha256.Sum256([]byte(s.cfg.AppKey + "livewire-endpoint"))
	s.live.Prefix = "/livewire-" + hex.EncodeToString(address[:4])
	env.LivePrefix, env.Version, env.Demo = s.live.Prefix, s.cfg.VersionLabel(), s.cfg.Demo
	env.LiveScript = s.live.Prefix + "/livewire.min.js?id=" + live.ScriptVersion
	pages.Register(&pages.Host{Live: s.live, Env: env, API: s.api.Handler(), Now: s.now, Later: func(r *http.Request, text string) { s.put(r, "success", text) }})
	s.registerProfile()
	return s, nil
}

func (s *Server) now() time.Time { return s.store.Now() }

// Handler answers everything.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /up", s.up)
	mux.Handle("/core/", s.api.Core())
	if s.cfg.Core {
		mux.Handle("/api/", s.api.Core())
		mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/plain; charset=UTF-8")
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, "PK95 ProxApps wird über PK95 Core verwaltet.")
		})
		return s.recovered(headers(mux))
	}

	files := http.FileServerFS(s.public)
	for _, dir := range []string{"/build/", "/pk95/", "/favicon.ico", "/robots.txt"} {
		mux.Handle("GET "+dir, static(files))
	}
	mux.HandleFunc("GET "+s.live.Prefix+"/livewire.min.js", live.ServeScript)

	page := func(pattern string, h http.HandlerFunc) {
		if s.cfg.Demo && s.closed(pattern) {
			h = s.demoRefuses
		}
		mux.Handle(pattern, s.session(h))
	}
	member := func(pattern string, h http.HandlerFunc) { page(pattern, s.signedIn(h)) }

	page("GET /setup", s.showSetup)
	page("POST /setup", s.setup)
	page("GET /login", s.showLogin)
	page("POST /login", s.login)
	member("POST /logout", s.logout)
	member("POST "+s.live.Prefix+"/update", s.live.ServeHTTP)
	member("/api/", s.api.Handler().ServeHTTP)

	member("GET /profile", s.showProfile)
	member("POST /profile", s.changePassword)
	member("POST /profile/confirm", s.confirmPassword)
	page("GET /passkeys/login/options", s.limited(s.passkeyLoginOptions))
	page("POST /passkeys/login", s.limited(s.passkeyLogin))
	member("GET /user/passkeys/options", s.confirmed(s.limited(s.passkeyOptions)))
	member("POST /user/passkeys", s.confirmed(s.limited(s.addPasskey)))
	member("DELETE /user/passkeys/{id}", s.confirmed(s.removePasskey))

	member("GET /{$}", s.component("dashboard", "dashboard", titled("Dashboard")))
	member("GET /apps", s.component("apps", "apps", titled("App-Katalog")))
	member("GET /apps/{id}", s.component("deploy", "apps", s.deployPage))
	member("GET /apps/{id}/icon", s.api.Icon)
	member("GET /deployments", s.component("deployments", "deployments", titled("Deployments")))
	member("GET /deployments/{id}", s.component("deployment", "deployments", s.deploymentPage))
	member("GET /updates", s.component("updates", "updates", titled("Updates")))
	member("GET /connections", s.component("connections", "connections", titled("Proxmox-Verbindungen")))
	member("GET /connections/new", s.component("connection-form", "connections", titled("Neue Verbindung")))
	member("GET /connections/{id}/edit", s.component("connection-form", "connections", numbered("Verbindung bearbeiten", "connectionId")))
	member("GET /settings", s.component("settings", "settings", titled("Einstellungen")))
	member("GET /settings/profiles/new", s.component("profile-form", "settings", titled("Neues Netzwerkprofil")))
	member("GET /settings/profiles/{id}/edit", s.component("profile-form", "settings", numbered("Netzwerkprofil bearbeiten", "profileId")))

	// also for guests: what a browser asks for by itself must not become the page after signing in
	page("/", func(w http.ResponseWriter, r *http.Request) { s.fail(w, r, http.StatusNotFound, "") })
	return s.recovered(headers(mux))
}

// closed says that the demo refuses what is behind a pattern: all that writes, except signing in and out.
// The pages and the API decide for themselves, call by call.
func (s *Server) closed(pattern string) bool {
	switch pattern {
	case "POST /login", "POST /logout", "POST " + s.live.Prefix + "/update", "/api/", "/":
		return false
	case "GET /user/passkeys/options": // asking is the first step of adding one
		return true
	}
	return !strings.HasPrefix(pattern, "GET ")
}

// demoRefuses answers a script with 403 and leads a browser back to where it was.
func (s *Server) demoRefuses(w http.ResponseWriter, r *http.Request) {
	if wantsJSON(r) || r.Header.Get("X-Livewire") != "" {
		reply(w, http.StatusForbidden, map[string]string{"error": demo.Message, "message": demo.Message})
		return
	}
	s.put(r, "error", demo.Message)
	back := "/"
	if from, err := url.Parse(r.Referer()); err == nil && strings.HasPrefix(from.Path, "/") && !strings.HasPrefix(from.Path, "//") {
		back = from.Path // never another host
	}
	http.Redirect(w, r, back, http.StatusFound)
}

func (s *Server) up(w http.ResponseWriter, r *http.Request) {
	if err := s.store.DB.PingContext(r.Context()); err != nil {
		http.Error(w, "Datenbank nicht erreichbar", http.StatusInternalServerError)
		return
	}
	_, _ = io.WriteString(w, "ok\n")
}

// static serves files; those in build/ carry their hash in the name and never change. Folders are not listed.
func static(files http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/") {
			http.NotFound(w, r)
			return
		}
		age := "public, max-age=3600"
		if strings.HasPrefix(r.URL.Path, "/build/assets/") {
			age = "public, max-age=31536000, immutable"
		}
		w.Header().Set("Cache-Control", age)
		files.ServeHTTP(w, r)
	})
}

// headers are on every answer.
func headers(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Frame-Options", "DENY")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "same-origin")
		next.ServeHTTP(w, r)
	})
}

func (s *Server) recovered(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if v := recover(); v != nil {
				if v == http.ErrAbortHandler {
					panic(v)
				}
				s.log.Error("Unerwarteter Fehler", "path", r.URL.Path, "error", v)
				s.fail(w, r, http.StatusInternalServerError, "")
			}
		}()
		next.ServeHTTP(w, r)
	})
}

// ---- pages -------------------------------------------------------------------------------------

// about is what a page gets from its address, and its title.
type about func(r *http.Request) (title string, params live.Params, err error)

func titled(title string) about {
	return func(*http.Request) (string, live.Params, error) { return title, nil, nil }
}

// recordID is the number in the address; what is none belongs to no record.
func recordID(r *http.Request) (int64, error) {
	n, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || n < 1 {
		return 0, live.Status(http.StatusNotFound, "")
	}
	return n, nil
}

// numbered is a page about the record whose number is in the address.
func numbered(title, param string) about {
	return func(r *http.Request) (string, live.Params, error) {
		n, err := recordID(r)
		return title, live.Params{param: n}, err
	}
}

func (s *Server) deployPage(r *http.Request) (string, live.Params, error) {
	p := s.engine.Catalog.Get(r.PathValue("id"))
	if p == nil {
		return "", nil, live.Status(http.StatusNotFound, "App nicht gefunden")
	}
	from, _ := strconv.ParseInt(r.URL.Query().Get("from"), 10, 64) // anything else: a new form
	return p.Name + " ausrollen", live.Params{"appId": p.ID, "from": max(0, from)}, nil
}

func (s *Server) deploymentPage(r *http.Request) (string, live.Params, error) {
	n, err := recordID(r)
	if err != nil {
		return "", nil, err
	}
	d, err := s.store.Deployment(r.Context(), n)
	if errors.Is(err, store.ErrNotFound) {
		return "", nil, live.Status(http.StatusNotFound, "")
	}
	if err != nil {
		return "", nil, err
	}
	return fmt.Sprintf("%s · Deployment #%d", d.Hostname, d.ID), live.Params{"deploymentId": n}, nil
}

// component is a page that consists of one live component.
func (s *Server) component(name, active string, of about) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		title, params, err := of(r)
		var content templ.Component
		if err == nil {
			content, err = s.live.Page(r, name, params)
		}
		var to live.RedirectError
		switch {
		case errors.As(err, &to):
			http.Redirect(w, r, to.To, http.StatusFound)
		case err == nil:
			s.render(w, r, http.StatusOK, withContent(ui.Layout(s.page(r, title, active)), content))
		case live.StatusOf(err) < http.StatusInternalServerError:
			s.fail(w, r, live.StatusOf(err), err.Error())
		case r.Context().Err() == nil:
			s.broken(w, r, "Seite nicht darstellbar", err)
		}
	}
}

func withContent(layout, content templ.Component) templ.Component {
	return templ.ComponentFunc(func(ctx context.Context, w io.Writer) error {
		return layout.Render(templ.WithChildren(ctx, content), w)
	})
}

func (s *Server) page(r *http.Request, title, active string) ui.Page {
	p := ui.Page{Env: s.env, Title: title, Active: active}
	v := visitOf(r)
	if v == nil {
		return p
	}
	p.CSRF = v.session.CSRF
	if v.user != nil {
		p.User = v.user.Username
		s.take(r, "error", &p.Error)
		s.take(r, "success", &p.Success)
	}
	return p
}

func (s *Server) render(w http.ResponseWriter, r *http.Request, status int, c templ.Component) {
	var b strings.Builder
	if err := c.Render(r.Context(), &b); err != nil {
		s.log.Error("Seite nicht darstellbar", "path", r.URL.Path, "error", err)
		http.Error(w, "Die Seite lässt sich gerade nicht anzeigen.", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	_, _ = io.WriteString(w, b.String())
}

var errorTitles = map[int]string{
	http.StatusForbidden: "Kein Zugriff", http.StatusNotFound: "Seite nicht gefunden", 419: "Seite abgelaufen",
	http.StatusTooManyRequests: "Zu viele Anfragen", http.StatusInternalServerError: "Interner Fehler",
}

// errorTexts say what to do when the page has nothing more exact.
var errorTexts = map[int]string{
	http.StatusForbidden:           "Für diese Seite fehlt dir die Berechtigung.",
	http.StatusNotFound:            "Diese Seite gibt es nicht. Vielleicht ist der Link veraltet.",
	419:                            "Die Seite war zu lange offen. Bitte lade sie neu und versuche es noch einmal.",
	http.StatusTooManyRequests:     "Bitte warte einen Moment und versuche es dann noch einmal.",
	http.StatusInternalServerError: "Etwas ist schiefgegangen. Bitte lade die Seite neu. Hilft das nicht, steht der Grund im Log des Containers.",
}

// fail answers with an error page, or JSON for scripts. Server errors name no details.
func (s *Server) fail(w http.ResponseWriter, r *http.Request, code int, text string) {
	if s.env == nil || wantsJSON(r) {
		reply(w, code, map[string]string{"error": text, "message": text})
		return
	}
	title, ok := errorTitles[code]
	if !ok {
		title = http.StatusText(code)
	}
	if text == "" {
		text = errorTexts[code]
	}
	s.render(w, r, code, ui.ErrorPage(ui.Page{Env: s.env}, strconv.Itoa(code), title, text))
}

// broken answers with an error page and logs the reason.
func (s *Server) broken(w http.ResponseWriter, r *http.Request, what string, err error) {
	s.log.Error(what, "path", r.URL.Path, "error", err)
	s.fail(w, r, http.StatusInternalServerError, "")
}

func reply(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body) // the caller is gone
}

// id writes the number of a record for an attribute or a call.
func id(n int64) string { return strconv.FormatInt(n, 10) }
