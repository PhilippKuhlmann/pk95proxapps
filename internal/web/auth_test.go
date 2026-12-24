package web

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"pk95proxapps/internal/demo"
	"pk95proxapps/internal/laravel"
	"pk95proxapps/internal/store"
)

func account(more ...string) url.Values {
	form := url.Values{"username": {"admin"}, "password": {password}, "password2": {password}}
	for i := 0; i+1 < len(more); i += 2 {
		form.Set(more[i], more[i+1])
	}
	return form
}

func TestFreshInstallLeadsToSetup(t *testing.T) {
	b := start(t, nil)
	for _, path := range []string{"/", "/login", "/apps"} {
		res, _ := b.get(path)
		b.leads(res, "/setup")
	}
	_, body := b.get("/setup")
	for _, want := range []string{"Ersteinrichtung", "Konto anlegen", "danach verbindest du deinen Proxmox-Server"} {
		if !strings.Contains(body, want) {
			t.Errorf("es fehlt %q", want)
		}
	}
	if strings.Contains(body, "Einrichtungscode") || strings.Contains(body, "/ui/plans/") {
		t.Error("ohne Codedatei wird ein Code verlangt, oder eine Zeichnung gezeigt")
	}
}

func TestSetupChecksItsInput(t *testing.T) {
	b := start(t, nil)
	res, _ := b.post("/setup", "/setup", account("username", "a", "password", "short", "password2", "other"))
	b.leads(res, "/setup")
	_, body := b.get("/setup")
	if !strings.Contains(body, "3–64 Zeichen") || strings.Count(body, "Mindestens 10 Zeichen.") != 2 || strings.Contains(body, "stimmen nicht überein") {
		t.Error("Meldungen zu kurzem Passwort und Namen")
	}
	b.post("/setup", "/setup", account("password2", "anderes-passwort"))
	if _, body := b.get("/setup"); !strings.Contains(body, "Die Passwörter stimmen nicht überein.") || !strings.Contains(body, `value="admin"`) {
		t.Error("Meldung zu ungleichen Passwörtern")
	}
	if b.count(`SELECT count(*) FROM users`) != 0 {
		t.Error("trotzdem ein Konto")
	}
}

func TestFirstAccountNeedsTheCode(t *testing.T) {
	b := start(t, nil)
	code, err := EnsureSetupCode(t.Context(), b.server.cfg, b.store)
	if err != nil || !regexp.MustCompile(`^[A-Z2-9]{5}(-[A-Z2-9]{5}){3}$`).MatchString(code) {
		t.Fatalf("Code %q, %v", code, err)
	}
	file := filepath.Join(b.server.cfg.Storage, "app", "private", "setup.token")
	if info, err := os.Stat(file); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("Datei des Codes: %v, %v", info, err)
	}
	if again, _ := EnsureSetupCode(t.Context(), b.server.cfg, b.store); again != code {
		t.Errorf("nach einem Neustart ein anderer Code: %s", again)
	}
	if _, body := b.get("/setup"); !strings.Contains(body, "Steht im Container-Log: docker logs pk95-proxapps") {
		t.Error("die Seite sagt nicht, wo der Code steht")
	}
	for _, wrong := range []string{"", "FALSCH", code[:22] + "0"} {
		res, _ := b.post("/setup", "/setup", account("code", wrong))
		b.leads(res, "/setup")
		if _, body := b.get("/setup"); !strings.Contains(body, "Der Einrichtungscode stimmt nicht. Er steht im Container-Log (docker logs pk95-proxapps).") {
			t.Errorf("Code %q ohne Meldung", wrong)
		}
	}
	res, _ := b.post("/setup", "/setup", account("code", " "+strings.ToLower(code)+" "))
	b.leads(res, "/connections/new")
	if _, body := b.get("/connections/new"); !strings.Contains(body, "Konto angelegt. Verbinde jetzt deinen Proxmox-Server.") {
		t.Error("keine Meldung nach dem Anlegen")
	}
	if _, err := os.Stat(file); !os.IsNotExist(err) {
		t.Error("der Code liegt noch da")
	}
	// only once
	b.clean()
	res, _ = b.get("/setup")
	b.leads(res, "/login")
	res, _ = b.post("/login", "/setup", account("username", "evil"))
	b.leads(res, "/login")
	if b.count(`SELECT count(*) FROM users`) != 1 {
		t.Error("ein zweites Konto")
	}
	// a left-over file goes
	if err := os.WriteFile(file, []byte(code), 0o600); err != nil {
		t.Fatal(err)
	}
	if again, err := EnsureSetupCode(t.Context(), b.server.cfg, b.store); again != "" || err != nil {
		t.Errorf("Code trotz Konto: %q %v", again, err)
	}
	if _, err := os.Stat(file); !os.IsNotExist(err) {
		t.Error("der alte Code liegt noch da")
	}
}

func TestEmptyCodeFileLetsNobodyIn(t *testing.T) {
	b := start(t, nil)
	file := setupCodeFile(b.server.cfg)
	if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	b.post("/setup", "/setup", account("code", ""))
	if b.count(`SELECT count(*) FROM users`) != 0 {
		t.Error("ein Konto ohne Code")
	}
	code, err := EnsureSetupCode(t.Context(), b.server.cfg, b.store)
	if info, stat := os.Stat(file); err != nil || code == "" || stat != nil || info.Mode().Perm() != 0o600 {
		t.Error("der neue Code ist nicht geschützt:", err, stat)
	}
}

func TestOnlyOneOfTwoSetupsWins(t *testing.T) {
	b := start(t, nil)
	_, body := b.get("/setup")
	b.user("other", password) // was faster
	form := account("_token", csrf.FindStringSubmatch(body)[1])
	res, err := b.http.PostForm(b.base+"/setup", form)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	b.leads(res, "/login")
	if _, err := b.store.CreateFirstUser(t.Context(), "third", password); !errors.Is(err, store.ErrNotFound) {
		t.Error("noch ein erstes Konto:", err)
	}
	if b.count(`SELECT count(*) FROM users`) != 1 {
		t.Error("zwei erste Konten")
	}
}

func TestGuestsSignInFirst(t *testing.T) {
	b := start(t, nil)
	b.user("admin", password)
	for _, path := range []string{"/", "/apps", "/apps/adguard-home", "/apps/adguard-home/icon", "/connections", "/deployments", "/updates", "/settings", "/profile"} {
		res, _ := b.get(path)
		b.leads(res, "/login")
	}
	// what a browser asks for by itself is no page to come back to
	b.clean()
	b.get("/deployments")
	if res, body := b.get("/apple-touch-icon.png"); res.StatusCode != http.StatusNotFound || strings.Contains(body, "/logout") {
		t.Errorf("unbekannte Adresse: %d", res.StatusCode)
	}
	b.leads(b.login("admin", password), "/deployments")
	b.clean()
	for _, path := range []string{"/api/summary", "/api/settings"} {
		if res, body := b.get(path); res.StatusCode != http.StatusUnauthorized || !strings.Contains(body, `"error"`) {
			t.Errorf("%s: %d %s", path, res.StatusCode, body)
		}
	}
}

func TestSigningInAndOut(t *testing.T) {
	b := start(t, nil)
	b.user("admin", password)
	res, _ := b.get("/settings")
	b.leads(res, "/login")
	before := b.cookie(sessionCookie)
	b.leads(b.login("admin", "falsch"), "/login")
	_, body := b.get("/login")
	for _, want := range []string{"Anmeldung", "pk-sheetpage--plan", "/pk95/logos/proxapps.svg", "Benutzername oder Passwort ist falsch.", `value="admin"`, `src="/pk95/plans/proxapps.svg"`, `src="/pk95/plans/proxapps-dark.svg"`, "Apps als Debian-LXC auf Proxmox VE ausrollen."} {
		if !strings.Contains(body, want) {
			t.Errorf("auf der Anmeldeseite fehlt %q", want)
		}
	}
	if strings.Contains(body, "data-demo-login") || strings.Contains(body, demo.Password) || strings.Contains(body, `value="`+demo.User+`"`) {
		t.Error("Zugang der Demo außerhalb der Demo")
	}
	b.leads(b.login("admin", password), "/settings")
	if b.cookie(sessionCookie) == before {
		t.Error("die Sitzung von vor der Anmeldung gilt weiter")
	}
	res, _ = b.get("/settings")
	if res.StatusCode != 200 || res.Header.Get("X-Frame-Options") != "DENY" || res.Header.Get("X-Content-Type-Options") != "nosniff" || res.Header.Get("Cache-Control") != "no-store" {
		t.Errorf("Einstellungen: %d %v", res.StatusCode, res.Header)
	}
	res, _ = b.get("/login")
	b.leads(res, "/")
	if res, body := b.get("/gibt-es-nicht"); res.StatusCode != 404 || !strings.Contains(body, "Seite nicht gefunden") {
		t.Errorf("unbekannte Seite: %d", res.StatusCode)
	}
	res, _ = b.post("/settings", "/logout", url.Values{})
	b.leads(res, "/login")
	res, _ = b.get("/settings")
	b.leads(res, "/login")
}

func TestTheDrawingsLoadNothing(t *testing.T) {
	for _, name := range []string{"proxapps", "proxapps-dark"} {
		raw, err := os.ReadFile("../../public/pk95/plans/" + name + ".svg")
		if err != nil {
			t.Fatal(err)
		}
		if regexp.MustCompile(`(?i)<script|<image|(href|src)=|url\(["']?[^#"')]|@import`).Match(raw) {
			t.Errorf("%s lädt etwas nach", name)
		}
	}
}

func TestWrongPasswordsAreLimited(t *testing.T) {
	b := start(t, map[string]string{"TRUSTED_PROXIES": "127.0.0.1"})
	b.user("admin", password)
	for range 8 {
		b.login("admin", "falsch")
	}
	b.leads(b.login("admin", password), "/login")
	if _, body := b.get("/login"); !strings.Contains(body, "Zu viele Fehlversuche. Bitte in einigen Minuten erneut versuchen.") {
		t.Error("keine Meldung nach zu vielen Versuchen")
	}
	b.later(11 * time.Minute)
	b.leads(b.login("admin", password), "/")
}

func TestWrongPasswordsAreLimitedPerNameToo(t *testing.T) {
	b := start(t, map[string]string{"TRUSTED_PROXIES": "127.0.0.1"})
	b.user("admin", password)
	from := func(ip, name, password string) {
		_, body := b.get("/login")
		r, err := http.NewRequest("POST", b.base+"/login", strings.NewReader(url.Values{"username": {name}, "password": {password}, "_token": {csrf.FindStringSubmatch(body)[1]}}.Encode()))
		if err == nil {
			r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			r.Header.Set("X-Forwarded-For", ip)
		}
		b.do(r, err)
	}
	for i := range 8 {
		from("198.51.100."+id(int64(i+1)), []string{"admin", "ADMIN"}[i%2], "falsch")
	}
	from("198.51.100.99", "Admin", password)
	if _, body := b.get("/login"); !strings.Contains(body, "Zu viele Fehlversuche") {
		t.Error("andere Adressen helfen beim Raten")
	}
}

func TestAddressBehindAProxy(t *testing.T) {
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	r.Header.Set("X-Forwarded-For", "198.51.100.7")
	r.Header.Set("X-Forwarded-Proto", "https")
	r.RemoteAddr = "203.0.113.5:1234"
	if s := start(t, nil).server; s.clientIP(r) != "203.0.113.5" || s.secure(r) {
		t.Error("ohne vertrauten Proxy zählt, was der Absender behauptet")
	}
	s := start(t, map[string]string{"TRUSTED_PROXIES": "203.0.113.0/24"}).server
	if s.clientIP(r) != "198.51.100.7" || !s.secure(r) {
		t.Error("der vertraute Proxy zählt nicht")
	}
	if r.RemoteAddr = "192.0.2.9:1234"; s.clientIP(r) != "192.0.2.9" || s.secure(r) {
		t.Error("ein fremder Proxy zählt")
	}
}

func TestFormsNeedTheirToken(t *testing.T) {
	b := member(t)
	for _, path := range []string{"/logout", "/profile", "/api/updates/check"} {
		if res, _ := b.do(http.NewRequest(http.MethodPost, b.base+path, nil)); res.StatusCode != 419 {
			t.Errorf("%s ohne Merkmal: %d", path, res.StatusCode)
		}
	}
	r, err := http.NewRequest(http.MethodPost, b.base+b.server.live.Prefix+"/update", strings.NewReader(`{"_token":"x","components":[{"snapshot":"{}"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	r.Header.Set("X-Livewire", "1")
	r.Header.Set("Content-Type", "application/json")
	if res, _ := b.do(r, nil); res.StatusCode != 419 {
		t.Errorf("Aktualisierung ohne Merkmal: %d", res.StatusCode)
	}
}

// The API of the own session, for scripts of the user: the same as under PK95 Core.
func TestAPIWithTheOwnSession(t *testing.T) {
	b := member(t)
	if res, body := b.get("/api/settings"); res.StatusCode != 200 || !strings.Contains(body, `"vmid_min"`) {
		t.Errorf("%d %s", res.StatusCode, body)
	}
	if code, out := b.json("POST", "/api/profiles/preview", step{"vmid_pattern": "{o4}", "cidr": "192.0.2.0/24"}); code != 200 || out["text"] == "" {
		t.Errorf("%d %v", code, out)
	}
	for _, path := range []string{"/core/health", "/core/manifest"} {
		if res, _ := b.get(path); res.StatusCode != 404 {
			t.Errorf("%s: %d", path, res.StatusCode)
		}
	}
}

func TestStaySignedIn(t *testing.T) {
	b := start(t, nil)
	b.user("admin", password)
	b.login("admin", password, "remember")
	remember := b.cookie(laravel.RememberCookie)
	if remember == "" {
		t.Fatal("kein Cookie")
	}
	with := func(value string) int {
		b.clean()
		u, _ := url.Parse(b.base)
		b.http.Jar.SetCookies(u, []*http.Cookie{{Name: laravel.RememberCookie, Value: value, Path: "/"}})
		res, _ := b.get("/settings")
		return res.StatusCode
	}
	if code := with(remember); code != 200 {
		t.Errorf("mit Cookie: %d", code)
	}
	if code := with(url.QueryEscape(remember)); code != 200 { // how Laravel writes it
		t.Errorf("mit Cookie von 1.x: %d", code)
	}
	res, _ := b.post("/settings", "/logout", url.Values{})
	b.leads(res, "/login")
	if code := with(remember); code != 302 {
		t.Errorf("der Cookie gilt nach dem Abmelden weiter: %d", code)
	}
}

func TestPasswordChange(t *testing.T) {
	b := member(t)
	u, err := b.store.UserByName(t.Context(), "admin")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := b.store.RememberToken(t.Context(), u); err != nil {
		t.Fatal(err)
	}
	old := u.RememberToken
	other, _, err := b.store.NewSession(t.Context(), u.ID, time.Hour) // another browser
	if err != nil {
		t.Fatal(err)
	}
	change := func(current, password, again string) string {
		t.Helper()
		res, _ := b.post("/profile", "/profile", url.Values{"current": {current}, "password": {password}, "password2": {again}})
		b.leads(res, "/profile")
		return second(b.get("/profile"))
	}
	if body := change("falsch", "kurz", "kurz"); !strings.Contains(body, "Das aktuelle Passwort ist falsch.") || strings.Count(body, "Mindestens 10 Zeichen.") != 2 {
		t.Error("Meldungen beim falschen Passwort")
	}
	if body := change(password, "noch-laenger-2", "anders-lang-3"); !strings.Contains(body, "Die Passwörter stimmen nicht überein.") {
		t.Error("Meldung bei ungleichen Passwörtern")
	}
	if body := change(password, "noch-laenger-2", "noch-laenger-2"); !strings.Contains(body, "Passwort geändert.") {
		t.Error("Passwort nicht geändert")
	}
	if u, err = b.store.UserByName(t.Context(), "admin"); err != nil || !u.CheckPassword("noch-laenger-2") || u.RememberToken == old {
		t.Errorf("Konto danach: %v", err)
	}
	if b.count(`SELECT count(*) FROM web_sessions WHERE user_id = ?`, u.ID) != 1 || other == nil {
		t.Error("andere Anmeldungen gelten weiter")
	}
}

func TestFilesAreServedButFoldersAreNot(t *testing.T) {
	b := start(t, nil)
	b.user("admin", password)
	for path, want := range map[string]int{"/pk95/logos/proxapps.svg": 200, "/pk95/logos/": 404, "/build/manifest.json": 200, "/build/assets/a.css": 200, "/up": 200, "/pk95/fehlt.svg": 404, "/index.php": 404, "/img/logo.svg": 404} {
		if res, _ := b.get(path); res.StatusCode != want {
			t.Errorf("%s: %d statt %d", path, res.StatusCode, want)
		}
	}
	if res, _ := b.get("/build/assets/a.css"); !strings.Contains(res.Header.Get("Cache-Control"), "immutable") {
		t.Error("gebaute Dateien werden nicht behalten")
	}
	res, body := b.get(b.server.env.LiveScript)
	if res.StatusCode != 200 || len(body) < 10000 {
		t.Errorf("Skript der Seiten: %d", res.StatusCode)
	}
}

func TestUpAndBrokenDatabase(t *testing.T) {
	b := start(t, nil)
	if err := b.store.DB.Close(); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"/up", "/login"} {
		if res, body := b.get(path); res.StatusCode != 500 || strings.Contains(body, sql.ErrConnDone.Error()) || strings.Contains(body, "closed") {
			t.Errorf("%s: %d %s", path, res.StatusCode, body)
		}
	}
}

// Under PK95 Core the interface is off: every page answers with a word why.
func TestCoreModeHasNoPages(t *testing.T) {
	b := start(t, map[string]string{"PK95_CORE_MODE": "1", "PK95_CORE_TOKEN": strings.Repeat("t", 40)})
	for _, path := range []string{"/", "/login", "/setup", "/apps", "/profile", "/passkeys/login/options", "/user/passkeys/options", "/pk95/logos/proxapps.svg"} {
		res, body := b.get(path)
		if res.StatusCode != 404 || body != "PK95 ProxApps wird über PK95 Core verwaltet." || !strings.HasPrefix(res.Header.Get("Content-Type"), "text/plain") {
			t.Errorf("%s: %d %s", path, res.StatusCode, body)
		}
	}
	if res, _ := b.get("/core/health"); res.StatusCode != 200 {
		t.Errorf("/core/health: %d", res.StatusCode)
	}
	if res, _ := b.get("/api/summary"); res.StatusCode != 401 {
		t.Errorf("/api ohne Token: %d", res.StatusCode)
	}
	if res, _ := b.get("/up"); res.StatusCode != 200 {
		t.Errorf("/up: %d", res.StatusCode)
	}
}

func TestExpiredSessionsGo(t *testing.T) {
	b := member(t)
	b.later(b.server.cfg.SessionLifetime + time.Minute)
	res, _ := b.get("/settings")
	b.leads(res, "/login")
	if err := b.store.PruneSessions(context.Background()); err != nil {
		t.Fatal(err)
	}
}

// Without a file with a code, as in a development setup, the first visitor creates the account.
func TestSetupWithoutACode(t *testing.T) {
	b := start(t, nil)
	res, _ := b.post("/setup", "/setup", account())
	b.leads(res, "/connections/new")
	if b.count(`SELECT count(*) FROM users`) != 1 {
		t.Error("kein Konto")
	}
}

func TestCookieBehindAProxyWithHTTPS(t *testing.T) {
	b := start(t, map[string]string{"TRUSTED_PROXIES": "127.0.0.1"})
	b.user("admin", password)
	for proto, want := range map[string]bool{"https": true, "HTTPS": true, "https, http": true, "http, https": false, "": false} {
		r, err := http.NewRequest("GET", b.base+"/login", nil)
		if err != nil {
			t.Fatal(err)
		}
		r.Header.Set("X-Forwarded-Proto", proto)
		b.clean()
		res, _ := b.do(r, nil)
		if cookies := res.Cookies(); len(cookies) != 1 || cookies[0].Secure != want {
			t.Errorf("%q: %v", proto, cookies)
		}
	}
}
