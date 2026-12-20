package web

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"sync"
	"time"

	"pk95proxapps/internal/laravel"
	"pk95proxapps/internal/store"
)

const sessionCookie = "pk95proxapps"

// visit is what is known about the browser of a request.
type visit struct {
	session    *store.Session
	user       *store.User // nil = not signed in
	remembered bool        // valid "Angemeldet bleiben" cookie
}

type visitKey struct{}

func visitOf(r *http.Request) *visit {
	v, _ := r.Context().Value(visitKey{}).(*visit)
	return v
}

func validToken(r *http.Request, token string) bool {
	v := visitOf(r)
	return v != nil && token != "" && subtle.ConstantTimeCompare([]byte(token), []byte(v.session.CSRF)) == 1
}

// session finds or starts the session and checks the token of forms.
func (s *Server) session(next http.HandlerFunc) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		v, err := s.visit(w, r)
		if err != nil {
			s.broken(w, r, "Sitzung nicht lesbar", err)
			return
		}
		// a poll renews the session at most once a minute, that is often enough
		if s.now().Add(s.cfg.SessionLifetime).Sub(v.session.Expires) > time.Minute {
			if err := s.store.Touch(ctx, v.session, v.user != nil, s.cfg.SessionLifetime); err != nil {
				s.log.Error("Sitzung nicht verlängert", "error", err)
			}
		}
		r = r.WithContext(store.WithUser(context.WithValue(ctx, visitKey{}, v), v.user))
		w.Header().Set("Cache-Control", "no-store")

		safe := r.Method == http.MethodGet || r.Method == http.MethodHead
		if !safe && !strings.HasPrefix(r.URL.Path, s.live.Prefix+"/") { // the live engine checks its own
			r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
			token := r.Header.Get("X-CSRF-TOKEN")
			if token == "" {
				token = r.PostFormValue("_token")
			}
			if !validToken(r, token) {
				s.fail(w, r, 419, "Die Seite war zu lange offen. Bitte lade sie neu und versuche es noch einmal.")
				return
			}
		}
		next(w, r)
	})
}

func (s *Server) visit(w http.ResponseWriter, r *http.Request) (*visit, error) {
	ctx := r.Context()
	v := &visit{}
	if c, err := r.Cookie(sessionCookie); err == nil {
		sess, err := s.store.Session(ctx, c.Value)
		switch {
		case err == nil:
			v.session = sess
			s.setSessionCookie(w, r, c.Value)
		case !errors.Is(err, store.ErrNotFound):
			return nil, err
		}
	}
	var remembered *store.User
	if c, err := r.Cookie(laravel.RememberCookie); err == nil {
		if rec, ok := s.store.Crypt.ReadRecaller(cookieValue(c.Value)); ok {
			u, err := s.store.User(ctx, rec.UserID)
			if err != nil && !errors.Is(err, store.ErrNotFound) {
				return nil, err
			}
			if err == nil && s.store.Crypt.Matches(rec, u.RememberToken, u.PasswordHash) {
				remembered = u
			}
		}
	}
	if v.session != nil && v.session.UserID != 0 {
		u, err := s.store.User(ctx, v.session.UserID)
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			return nil, err
		}
		v.user = u
	}
	if v.user == nil && remembered != nil {
		if err := s.start(w, r, v, remembered); err != nil {
			return nil, err
		}
	}
	v.remembered = v.user != nil && remembered != nil && remembered.ID == v.user.ID
	if v.session == nil {
		if err := s.start(w, r, v, nil); err != nil {
			return nil, err
		}
	}
	return v, nil
}

// cookieValue undoes Laravel's URL encoding of cookies ("%3D" at the end).
func cookieValue(v string) string {
	if plain, err := url.PathUnescape(v); err == nil {
		return plain
	}
	return v
}

// start begins a new session, for a user or (nil) a guest. The old one ends: an id known before the
// sign-in must not become a signed-in one.
func (s *Server) start(w http.ResponseWriter, r *http.Request, v *visit, u *store.User) error {
	ctx := r.Context()
	if v.session != nil {
		if err := s.store.EndSession(ctx, v.session); err != nil {
			return err
		}
	}
	var id int64
	if u != nil {
		id = u.ID
	}
	sess, cookie, err := s.store.NewSession(ctx, id, s.cfg.SessionLifetime)
	if err != nil {
		return err
	}
	v.session, v.user = sess, u
	s.setSessionCookie(w, r, cookie)
	return nil
}

func (s *Server) secure(r *http.Request) bool {
	if s.cfg.SecureCookies || r.TLS != nil {
		return true
	}
	remote, err := netip.ParseAddrPort(r.RemoteAddr)
	return err == nil && s.cfg.TrustedProxies.Trust(remote.Addr()) && forwardedProto(r) == "https"
}

// forwardedProto is what the browser used: the first of several proxies saw it.
func forwardedProto(r *http.Request) string {
	first, _, _ := strings.Cut(r.Header.Get("X-Forwarded-Proto"), ",")
	return strings.ToLower(strings.TrimSpace(first))
}

func (s *Server) setSessionCookie(w http.ResponseWriter, r *http.Request, value string) {
	w.Header().Del("Set-Cookie") // only the latest session counts
	http.SetCookie(w, &http.Cookie{
		Name: sessionCookie, Value: value, Path: "/", MaxAge: int(s.cfg.SessionLifetime.Seconds()),
		HttpOnly: true, SameSite: http.SameSiteLaxMode, Secure: s.secure(r),
	})
}

func (s *Server) clientIP(r *http.Request) string {
	remote, err := netip.ParseAddrPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return s.cfg.TrustedProxies.Client(remote.Addr(), r.Header.Values("X-Forwarded-For")).String()
}

// put keeps a value for the next request of this browser, take reads and removes it.
func (s *Server) put(r *http.Request, key string, value any) {
	v := visitOf(r)
	raw, err := json.Marshal(value)
	if err == nil {
		v.session.Data[key] = raw
		err = s.store.PutSessionData(r.Context(), v.session)
	}
	if err != nil {
		s.log.Error("Sitzung nicht gespeichert", "error", err)
	}
}

func (s *Server) take(r *http.Request, key string, dst any) bool {
	v := visitOf(r)
	raw, ok := v.session.Data[key]
	if !ok {
		return false
	}
	delete(v.session.Data, key)
	if err := s.store.PutSessionData(r.Context(), v.session); err != nil {
		s.log.Error("Sitzung nicht gespeichert", "error", err)
	}
	return json.Unmarshal(raw, dst) == nil
}

// signedIn lets only signed-in users through; others sign in first and come back.
func (s *Server) signedIn(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if visitOf(r).user != nil {
			next(w, r)
			return
		}
		if r.Header.Get("X-Livewire") != "" { // what the page knows is no longer valid: it reloads
			w.WriteHeader(419)
			return
		}
		if wantsJSON(r) {
			s.fail(w, r, http.StatusUnauthorized, "Nicht angemeldet.")
			return
		}
		has, err := s.store.HasUsers(r.Context())
		if err != nil {
			s.fail(w, r, http.StatusInternalServerError, "")
			return
		}
		if !has {
			http.Redirect(w, r, "/setup", http.StatusFound)
			return
		}
		if r.Method == http.MethodGet {
			s.put(r, "intended", r.URL.RequestURI())
		}
		http.Redirect(w, r, "/login", http.StatusFound)
	}
}

func wantsJSON(r *http.Request) bool {
	return strings.Contains(r.Header.Get("Accept"), "application/json") || strings.HasPrefix(r.URL.Path, "/api/")
}

// ---- limit for wrong passwords -----------------------------------------------------------------

type limiter struct {
	mu     sync.Mutex
	max    int
	window time.Duration
	hits   map[string]*hits
}

type hits struct {
	n     int
	until time.Time
}

func newLimiter(max int, window time.Duration) *limiter {
	return &limiter{max: max, window: window, hits: map[string]*hits{}}
}

func (l *limiter) blocked(now time.Time, keys ...string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, k := range keys {
		if h := l.hits[k]; h != nil && now.Before(h.until) && h.n >= l.max {
			return true
		}
	}
	return false
}

func (l *limiter) hit(now time.Time, keys ...string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.hits) > 10000 { // many addresses at once: forget the expired ones
		for k, h := range l.hits {
			if !now.Before(h.until) {
				delete(l.hits, k)
			}
		}
	}
	for _, k := range keys {
		h := l.hits[k]
		if h == nil || !now.Before(h.until) {
			h = &hits{until: now.Add(l.window)}
			l.hits[k] = h
		}
		h.n++
	}
}

func (l *limiter) clear(keys ...string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, k := range keys {
		delete(l.hits, k)
	}
}
