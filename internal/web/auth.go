package web

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"errors"
	"math/big"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"pk95proxapps/internal/config"
	"pk95proxapps/internal/laravel"
	"pk95proxapps/internal/live"
	"pk95proxapps/internal/store"
)

const rememberDays = 400

// wrongPasswordDelay slows down guessing; tests set it to zero.
var wrongPasswordDelay = 800 * time.Millisecond

// ---- signing in and out --------------------------------------------------------------------------

type loginForm struct {
	Username string
	Demo     bool
	Passkeys string // the address they work on, empty while nobody has one
}

type formErrors struct {
	Errors   live.Errors
	Username string
}

func (s *Server) showLogin(w http.ResponseWriter, r *http.Request) {
	if visitOf(r).user != nil {
		http.Redirect(w, r, "/", http.StatusFound)
		return
	}
	has, err := s.store.HasUsers(r.Context())
	if err != nil {
		s.broken(w, r, "Konten nicht lesbar", err)
		return
	}
	if !has {
		http.Redirect(w, r, "/setup", http.StatusFound)
		return
	}
	var back formErrors
	s.take(r, "form", &back)
	form := loginForm{Username: back.Username, Demo: s.cfg.Demo}
	if any, err := s.passkeys.Any(r.Context()); err != nil {
		s.log.Error("Passkeys nicht lesbar", "error", err)
	} else if any {
		form.Passkeys = s.passkeys.Origin
	}
	r = r.WithContext(live.WithErrors(r.Context(), back.Errors))
	s.render(w, r, http.StatusOK, loginPage(s.page(r, "Anmeldung", ""), form))
}

func (s *Server) login(w http.ResponseWriter, r *http.Request) {
	if visitOf(r).user != nil {
		http.Redirect(w, r, "/", http.StatusFound)
		return
	}
	name := strings.TrimSpace(r.PostFormValue("username"))
	// counted per address and per name, so that changing the address does not help against one account
	keys := []string{"ip:" + s.clientIP(r)}
	if !s.cfg.Demo { // the visitors of a demo share one account, one would lock out all
		keys = append(keys, "user:"+strings.ToLower(name))
	}
	refuse := func(text string) {
		s.put(r, "form", formErrors{Errors: live.Errors{"username": {text}}, Username: name})
		http.Redirect(w, r, "/login", http.StatusFound)
	}
	if s.logins.blocked(s.now(), keys...) {
		refuse("Zu viele Fehlversuche. Bitte in einigen Minuten erneut versuchen.")
		return
	}
	u, err := s.store.Authenticate(r.Context(), name, r.PostFormValue("password"))
	if errors.Is(err, store.ErrNotFound) {
		s.logins.hit(s.now(), keys...)
		select {
		case <-time.After(wrongPasswordDelay):
		case <-r.Context().Done():
		}
		refuse("Benutzername oder Passwort ist falsch.")
		return
	}
	if err != nil {
		s.broken(w, r, "Anmeldung nicht möglich", err)
		return
	}
	s.logins.clear(keys...)

	to := s.intended(r)
	if err := s.signIn(w, r, u, ticked(r.PostFormValue("remember"))); err != nil {
		s.broken(w, r, "Anmeldung nicht möglich", err)
		return
	}
	http.Redirect(w, r, to, http.StatusFound)
}

// intended is the page the visitor wanted to see; only addresses of this app.
func (s *Server) intended(r *http.Request) string {
	var to string
	if s.take(r, "intended", &to) && strings.HasPrefix(to, "/") && !strings.HasPrefix(to, "//") && !strings.HasPrefix(to, `/\`) {
		return to
	}
	return "/"
}

func (s *Server) signIn(w http.ResponseWriter, r *http.Request, u *store.User, remember bool) error {
	if err := s.start(w, r, visitOf(r), u); err != nil {
		return err
	}
	if !remember {
		return nil
	}
	token, err := s.store.RememberToken(r.Context(), u)
	if err != nil {
		return err
	}
	value, err := s.store.Crypt.NewRecaller(u.ID, token, u.PasswordHash)
	if err != nil {
		return err
	}
	s.setRememberCookie(w, r, value, rememberDays*24*3600)
	return nil
}

func (s *Server) setRememberCookie(w http.ResponseWriter, r *http.Request, value string, maxAge int) {
	http.SetCookie(w, &http.Cookie{
		Name: laravel.RememberCookie, Value: value, Path: "/", MaxAge: maxAge,
		HttpOnly: true, SameSite: http.SameSiteLaxMode, Secure: s.secure(r),
	})
}

func (s *Server) logout(w http.ResponseWriter, r *http.Request) {
	v := visitOf(r)
	if err := s.store.ForgetDevices(r.Context(), v.user.ID); err != nil {
		s.broken(w, r, "Abmeldung nicht möglich", err)
		return
	}
	if err := s.start(w, r, v, nil); err != nil {
		s.broken(w, r, "Abmeldung nicht möglich", err)
		return
	}
	s.setRememberCookie(w, r, "", -1)
	http.Redirect(w, r, "/login", http.StatusFound)
}

// ---- first run -----------------------------------------------------------------------------------

// The setup code protects a new installation: it stands in the container's log, so nobody else on the
// network can take the admin account before its owner does.
func setupCodeFile(cfg *config.Config) string {
	return filepath.Join(cfg.Storage, "app", "private", "setup.token")
}

// setupCode returns the current code. An unreadable file needs a code that nobody has.
func setupCode(cfg *config.Config) (code string, needed bool) {
	raw, err := os.ReadFile(setupCodeFile(cfg))
	if errors.Is(err, os.ErrNotExist) {
		return "", false
	}
	return strings.TrimSpace(string(raw)), true
}

// EnsureSetupCode creates the code while there is no account, and returns it for the log.
func EnsureSetupCode(ctx context.Context, cfg *config.Config, st *store.Store) (string, error) {
	has, err := st.HasUsers(ctx)
	if err != nil {
		return "", err
	}
	file := setupCodeFile(cfg)
	if has {
		if err := os.Remove(file); err != nil && !errors.Is(err, os.ErrNotExist) {
			return "", err
		}
		return "", nil
	}
	if code, _ := setupCode(cfg); code != "" {
		return code, nil
	}
	const alphabet = "ABCDEFGHJKMNPQRSTUVWXYZ23456789" // no 0/O, 1/I/L: it is read and typed in
	var b strings.Builder
	for i := range 20 {
		if i > 0 && i%5 == 0 {
			b.WriteByte('-')
		}
		n, err := rand.Int(rand.Reader, big.NewInt(int64(len(alphabet))))
		if err != nil {
			return "", err
		}
		b.WriteByte(alphabet[n.Int64()])
	}
	if err := os.MkdirAll(filepath.Dir(file), 0o750); err != nil {
		return "", err
	}
	if err := os.WriteFile(file, []byte(b.String()+"\n"), 0o600); err != nil {
		return "", err
	}
	return b.String(), os.Chmod(file, 0o600) // an empty one may have been there
}

// ticked reads a check box of a form.
func ticked(v string) bool {
	switch strings.ToLower(v) {
	case "1", "true", "on", "yes":
		return true
	}
	return false
}

var spaces = regexp.MustCompile(`\s+`)

func sameCode(a, b string) bool {
	norm := func(v string) []byte { return []byte(strings.ToUpper(spaces.ReplaceAllString(v, ""))) }
	return a != "" && subtle.ConstantTimeCompare(norm(a), norm(b)) == 1
}

func (s *Server) showSetup(w http.ResponseWriter, r *http.Request) {
	if !s.beforeSetup(w, r) {
		return
	}
	_, needed := setupCode(s.cfg)
	var back formErrors
	s.take(r, "form", &back)
	r = r.WithContext(live.WithErrors(r.Context(), back.Errors))
	s.render(w, r, http.StatusOK, setupPage(s.page(r, "Ersteinrichtung", ""), back.Username, needed))
}

// beforeSetup leads away once there is an account.
func (s *Server) beforeSetup(w http.ResponseWriter, r *http.Request) bool {
	has, err := s.store.HasUsers(r.Context())
	if err != nil {
		s.broken(w, r, "Konten nicht lesbar", err)
		return false
	}
	if has {
		http.Redirect(w, r, "/login", http.StatusFound)
	}
	return !has
}

var username = regexp.MustCompile(`^[A-Za-z0-9._@-]{3,64}$`)

func (s *Server) setup(w http.ResponseWriter, r *http.Request) {
	if !s.beforeSetup(w, r) {
		return
	}
	name, password := strings.TrimSpace(r.PostFormValue("username")), r.PostFormValue("password")
	errs := live.Errors{}
	if !username.MatchString(name) {
		errs.Add("username", "3–64 Zeichen: Buchstaben, Ziffern, . _ @ -")
	}
	if utf8.RuneCountInString(password) < 10 {
		errs.Add("password", "Mindestens 10 Zeichen.")
	} else if password != r.PostFormValue("password2") {
		errs.Add("password2", "Die Passwörter stimmen nicht überein.")
	}
	if code, needed := setupCode(s.cfg); needed {
		key := "setup:" + s.clientIP(r)
		if s.logins.blocked(s.now(), key) {
			errs.Add("code", "Zu viele Fehlversuche. Bitte in einigen Minuten erneut versuchen.")
		} else if !sameCode(code, r.PostFormValue("code")) {
			s.logins.hit(s.now(), key)
			errs.Add("code", "Der Einrichtungscode stimmt nicht. Er steht im Container-Log (docker logs pk95-proxapps).")
		}
	}
	if len(errs) > 0 {
		s.put(r, "form", formErrors{Errors: errs, Username: name})
		http.Redirect(w, r, "/setup", http.StatusFound)
		return
	}
	u, err := s.store.CreateFirstUser(r.Context(), name, password)
	if errors.Is(err, store.ErrNotFound) { // somebody else was faster
		http.Redirect(w, r, "/login", http.StatusFound)
		return
	}
	if err == nil {
		err = s.signIn(w, r, u, false)
	}
	if err != nil {
		s.broken(w, r, "Konto nicht angelegt", err)
		return
	}
	if err := os.Remove(setupCodeFile(s.cfg)); err != nil && !errors.Is(err, os.ErrNotExist) {
		s.log.Warn("Einrichtungscode nicht gelöscht", "error", err)
	}
	s.put(r, "success", "Konto angelegt. Verbinde jetzt deinen Proxmox-Server.")
	http.Redirect(w, r, "/connections/new", http.StatusFound)
}
