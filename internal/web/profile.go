package web

import (
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/a-h/templ"

	"pk95proxapps/internal/live"
	"pk95proxapps/internal/passkeys"
	"pk95proxapps/internal/store"
)

// ---- "Passwort und Passkeys" -------------------------------------------------------------------

func (s *Server) registerProfile() {
	live.Register(s.live, "profile.passkeys", func() *passkeyList { return &passkeyList{server: s} }, live.Options[*passkeyList]{})
}

// passkeyList shows the passkeys; adding and removing runs in the browser (resources/js/passkeys.js)
// against the routes below, which ask for the password first.
type passkeyList struct{ server *Server }

func (p *passkeyList) Render(c *live.Ctx) (templ.Component, error) {
	list, err := p.server.passkeys.List(c, visitOf(c.Request).user.ID)
	if err != nil {
		return nil, err
	}
	return passkeysView(p.server.cfg.Demo, p.server.passkeys.Origin, list), nil
}

func (s *Server) showProfile(w http.ResponseWriter, r *http.Request) {
	list, err := s.live.Page(r, "profile.passkeys", nil)
	if err != nil {
		s.broken(w, r, "Konto nicht darstellbar", err)
		return
	}
	var back formErrors
	s.take(r, "form", &back)
	r = r.WithContext(live.WithErrors(r.Context(), back.Errors))
	s.render(w, r, http.StatusOK, profilePage(s.page(r, "Passwort und Passkeys", ""), list))
}

func confirmKey(u *store.User) string { return "confirm:" + strconv.FormatInt(u.ID, 10) }

func (s *Server) changePassword(w http.ResponseWriter, r *http.Request) {
	v := visitOf(r)
	current, password := r.PostFormValue("current"), r.PostFormValue("password")
	errs := live.Errors{}
	// limited together with confirm, so that an open session does not allow guessing
	if key := confirmKey(v.user); s.logins.blocked(s.now(), key) {
		errs.Add("current", "Zu viele Fehlversuche. Bitte in einigen Minuten erneut versuchen.")
	} else if !v.user.CheckPassword(current) {
		s.logins.hit(s.now(), key)
		errs.Add("current", "Das aktuelle Passwort ist falsch.")
	} else {
		s.logins.clear(key)
	}
	if utf8.RuneCountInString(password) < 10 {
		errs.Add("password", "Mindestens 10 Zeichen.")
	} else if password != r.PostFormValue("password2") {
		errs.Add("password2", "Die Passwörter stimmen nicht überein.")
	}
	if len(errs) > 0 {
		s.put(r, "form", formErrors{Errors: errs})
		http.Redirect(w, r, "/profile", http.StatusFound)
		return
	}
	// ends every other sign-in of the user, also "Angemeldet bleiben"; this browser gets a new session
	err := s.store.SetPassword(r.Context(), v.user.ID, password)
	if err == nil {
		err = s.start(w, r, v, v.user)
	}
	if err != nil {
		s.broken(w, r, "Passwort nicht geändert", err)
		return
	}
	s.put(r, "success", "Passwort geändert.")
	http.Redirect(w, r, "/profile", http.StatusFound)
}

// confirmedFor is how long the password counts as entered again, like Laravel's password.confirm.
const confirmedFor = 3 * time.Hour

// confirmPassword asks for the password again before passkeys change; limited like the sign-in.
func (s *Server) confirmPassword(w http.ResponseWriter, r *http.Request) {
	u := visitOf(r).user
	key := confirmKey(u)
	if s.logins.blocked(s.now(), key) {
		s.fail(w, r, http.StatusTooManyRequests, "Zu viele Versuche.")
		return
	}
	var in struct {
		Password string `json:"password"`
	}
	if json.NewDecoder(r.Body).Decode(&in) != nil || !u.CheckPassword(in.Password) {
		s.logins.hit(s.now(), key)
		const text = "Das Passwort ist falsch."
		reply(w, http.StatusUnprocessableEntity, map[string]any{"message": text, "errors": map[string][]string{"password": {text}}})
		return
	}
	s.logins.clear(key)
	s.put(r, "confirmed", s.now().Unix())
	w.WriteHeader(http.StatusNoContent)
}

// confirmed lets only those change passkeys who entered the password lately: an open session alone must
// not leave a permanent key behind.
func (s *Server) confirmed(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var at int64
		json.Unmarshal(visitOf(r).session.Data["confirmed"], &at)
		if s.now().Sub(time.Unix(at, 0)) < confirmedFor {
			next(w, r)
			return
		}
		if wantsJSON(r) {
			s.fail(w, r, http.StatusLocked, "Bitte bestätige dein Passwort.")
			return
		}
		http.Redirect(w, r, "/profile", http.StatusFound)
	}
}

// ---- passkeys ----------------------------------------------------------------------------------

// limited allows a client 30 questions and answers per minute.
func (s *Server) limited(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		key := s.clientIP(r)
		if s.asks.blocked(s.now(), key) {
			s.fail(w, r, http.StatusTooManyRequests, "Zu viele Anfragen.")
			return
		}
		s.asks.hit(s.now(), key)
		next(w, r)
	}
}

// refused answers an unsuitable passkey. No part of the browser's answer is written anywhere.
func (s *Server) refused(w http.ResponseWriter, r *http.Request, err error) {
	if errors.Is(err, passkeys.ErrRefused) {
		reply(w, http.StatusUnprocessableEntity, map[string]string{"message": "Der Passkey wurde nicht angenommen."})
		return
	}
	s.broken(w, r, "Passkey nicht verarbeitet", err)
}

func (s *Server) passkeyOptions(w http.ResponseWriter, r *http.Request) {
	q, err := s.passkeys.Register(r.Context(), visitOf(r).user)
	if err != nil {
		s.refused(w, r, err)
		return
	}
	s.put(r, "passkey.new", q.Session)
	reply(w, http.StatusOK, map[string]any{"options": q.Options})
}

func (s *Server) addPasskey(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Name       string          `json:"name"`
		Credential json.RawMessage `json:"credential"`
	}
	var question passkeys.Session
	err := json.NewDecoder(r.Body).Decode(&in)
	name := strings.TrimSpace(in.Name)
	// each question is good for one answer
	if !s.take(r, "passkey.new", &question) || err != nil || name == "" || utf8.RuneCountInString(name) > 255 {
		s.refused(w, r, passkeys.ErrRefused)
		return
	}
	n, err := s.passkeys.Add(r.Context(), visitOf(r).user, name, question, in.Credential)
	if err != nil {
		s.refused(w, r, err)
		return
	}
	reply(w, http.StatusOK, map[string]string{"status": "passkey-registered", "id": id(n), "name": name})
}

func (s *Server) removePasskey(w http.ResponseWriter, r *http.Request) {
	n, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		s.fail(w, r, http.StatusNotFound, "Nicht gefunden.")
		return
	}
	owned, err := s.passkeys.Remove(r.Context(), visitOf(r).user.ID, n)
	switch {
	case errors.Is(err, store.ErrNotFound):
		s.fail(w, r, http.StatusNotFound, "Nicht gefunden.")
	case err != nil:
		s.broken(w, r, "Passkey nicht gelöscht", err)
	case !owned:
		s.fail(w, r, http.StatusForbidden, "Das ist nicht dein Passkey.")
	default:
		reply(w, http.StatusOK, map[string]string{"status": "passkey-deleted"})
	}
}

func (s *Server) passkeyLoginOptions(w http.ResponseWriter, r *http.Request) {
	if visitOf(r).user != nil {
		http.Redirect(w, r, "/", http.StatusFound)
		return
	}
	q, err := s.passkeys.SignIn()
	if err != nil {
		s.refused(w, r, err)
		return
	}
	s.put(r, "passkey.login", q.Session)
	reply(w, http.StatusOK, map[string]any{"options": q.Options})
}

func (s *Server) passkeyLogin(w http.ResponseWriter, r *http.Request) {
	if visitOf(r).user != nil {
		http.Redirect(w, r, "/", http.StatusFound)
		return
	}
	var in struct {
		Credential json.RawMessage `json:"credential"`
		Remember   bool            `json:"remember"`
	}
	var question passkeys.Session
	err := json.NewDecoder(r.Body).Decode(&in)
	if !s.take(r, "passkey.login", &question) || err != nil {
		s.refused(w, r, passkeys.ErrRefused)
		return
	}
	u, err := s.passkeys.Check(r.Context(), question, in.Credential)
	if err != nil {
		s.refused(w, r, err)
		return
	}
	to := s.intended(r)
	if err := s.signIn(w, r, u, in.Remember); err != nil {
		s.broken(w, r, "Anmeldung nicht möglich", err)
		return
	}
	reply(w, http.StatusOK, map[string]string{"redirect": to})
}
