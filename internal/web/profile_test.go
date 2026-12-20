package web

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"math/big"
	"net/http"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"
)

const address = "https://proxapps.example.com"

var b64 = base64.RawURLEncoding

// device is a small authenticator in software: ES256, no statement about its maker.
type device struct {
	key    *ecdsa.PrivateKey
	id     []byte
	handle string // base64url
	origin string
	flags  byte
	count  uint32
}

func newDevice(t *testing.T) *device {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	d := &device{key: key, id: make([]byte, 32), origin: address, flags: 0x05} // present and verified
	rand.Read(d.id)
	return d
}

func (d *device) client(kind string, options step) []byte {
	raw, _ := json.Marshal(step{"type": kind, "challenge": options["challenge"], "origin": d.origin, "crossOrigin": false})
	return raw
}

func (d *device) data(rp string, flags byte) []byte {
	sum := sha256.Sum256([]byte(rp))
	d.count++
	return binary.BigEndian.AppendUint32(append(sum[:], flags), d.count)
}

func (d *device) credential(response step) step {
	id := b64.EncodeToString(d.id)
	return step{"id": id, "rawId": id, "type": "public-key", "response": response, "clientExtensionResults": step{}}
}

// create is navigator.credentials.create().
func (d *device) create(options step) step {
	d.handle = options["user"].(step)["id"].(string)
	auth := append(d.data(options["rp"].(step)["id"].(string), d.flags|0x40), make([]byte, 16)...)
	auth = append(binary.BigEndian.AppendUint16(auth, uint16(len(d.id))), d.id...)
	x, y := make([]byte, 32), make([]byte, 32)
	d.key.X.FillBytes(x)
	d.key.Y.FillBytes(y)
	auth = append(auth, 0xa5, 1, 2, 3, 0x26, 0x20, 1, 0x21, 0x58, 32)
	auth = append(append(append(auth, x...), 0x22, 0x58, 32), y...)
	statement := []byte("\xa3\x63fmt\x64none\x67attStmt\xa0\x68authData\x58")
	statement = append(append(statement, byte(len(auth))), auth...)
	return d.credential(step{"clientDataJSON": b64.EncodeToString(d.client("webauthn.create", options)), "attestationObject": b64.EncodeToString(statement), "transports": []string{"internal"}})
}

// get is navigator.credentials.get().
func (d *device) get(options step) step {
	client, auth := d.client("webauthn.get", options), d.data(options["rpId"].(string), d.flags)
	hash := sha256.Sum256(client)
	signed := sha256.Sum256(append(bytes.Clone(auth), hash[:]...))
	signature, _ := ecdsa.SignASN1(rand.Reader, d.key, signed[:])
	return d.credential(step{"clientDataJSON": b64.EncodeToString(client), "authenticatorData": b64.EncodeToString(auth), "signature": b64.EncodeToString(signature), "userHandle": d.handle})
}

// json sends a request the way resources/js/passkeys.js does.
func (b *browser) json(method, path string, body any) (int, step) {
	b.t.Helper()
	res, page := b.get("/login")
	if res.StatusCode != http.StatusOK {
		_, page = b.get("/settings")
	}
	var raw []byte
	if body != nil {
		raw, _ = json.Marshal(body)
	}
	r, err := http.NewRequest(method, b.base+path, bytes.NewReader(raw))
	if err == nil {
		r.Header.Set("Accept", "application/json")
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("X-CSRF-TOKEN", csrf.FindStringSubmatch(page)[1])
	}
	res, text := b.do(r, err)
	out := step{}
	if text != "" && json.Unmarshal([]byte(text), &out) != nil {
		b.t.Fatalf("%s %s: %s", method, path, text)
	}
	return res.StatusCode, out
}

func (b *browser) wants(code int, method, path string, body any) step {
	b.t.Helper()
	got, out := b.json(method, path, body)
	if got != code {
		b.t.Fatalf("%s %s: %d statt %d: %v", method, path, got, code, out)
	}
	return out
}

func (b *browser) options(path string) step {
	b.t.Helper()
	return b.wants(200, "GET", path, nil)["options"].(step)
}

func (b *browser) signedIn() bool {
	b.t.Helper()
	res, _ := b.get("/profile")
	return res.StatusCode == http.StatusOK
}

func passkeyBrowser(t *testing.T) *browser {
	t.Helper()
	b := start(t, map[string]string{"APP_URL": address})
	b.user("admin", password)
	b.login("admin", password)
	return b
}

func (b *browser) confirm() {
	b.t.Helper()
	b.wants(204, "POST", "/profile/confirm", step{"password": password})
}

func (b *browser) register(d *device) (int, step) {
	b.t.Helper()
	b.confirm()
	return b.json("POST", "/user/passkeys", step{"name": " MacBook ", "credential": d.create(b.options("/user/passkeys/options"))})
}

func (b *browser) leave() { b.t.Helper(); b.post("/settings", "/logout", url.Values{}) }

func TestAddingAPasskeyNeedsThePasswordAgain(t *testing.T) {
	b := passkeyBrowser(t)
	b.wants(423, "GET", "/user/passkeys/options", nil)
	b.wants(423, "POST", "/user/passkeys", step{"name": "x"})
	b.wants(423, "DELETE", "/user/passkeys/1", nil)
	if res, _ := b.get("/user/passkeys/options"); res.Header.Get("Location") != "/profile" {
		t.Errorf("ohne Skript: %d %s", res.StatusCode, res.Header.Get("Location"))
	}
	if out := b.wants(422, "POST", "/profile/confirm", step{"password": "falsch"}); out["errors"].(step)["password"].([]any)[0] != "Das Passwort ist falsch." {
		t.Errorf("Antwort: %v", out)
	}
	b.wants(423, "GET", "/user/passkeys/options", nil)

	b.confirm()
	o := b.options("/user/passkeys/options")
	user, choice := o["user"].(step), o["authenticatorSelection"].(step)
	if o["rp"].(step)["id"] != "proxapps.example.com" || user["name"] != "admin" || user["displayName"] != "admin" || choice["residentKey"] != "required" ||
		choice["userVerification"] != "required" || o["timeout"] != 120000.0 {
		t.Errorf("Frage: %v", o)
	}
	b.later(3*time.Hour + time.Second)
	b.wants(423, "GET", "/user/passkeys/options", nil)
}

func TestConfirmingThePasswordIsLimited(t *testing.T) {
	b := passkeyBrowser(t)
	for range 8 {
		b.wants(422, "POST", "/profile/confirm", step{"password": "falsch"})
	}
	b.wants(429, "POST", "/profile/confirm", step{"password": password})
	b.wants(423, "GET", "/user/passkeys/options", nil)
	// the form for a new password is no way around it
	b.post("/profile", "/profile", url.Values{"current": {password}, "password": {"noch-laenger-2"}, "password2": {"noch-laenger-2"}})
	if _, body := b.get("/profile"); !strings.Contains(body, "Zu viele Fehlversuche") {
		t.Error("Passwort ohne Grenze zu raten")
	}
}

func TestSigningInWithAPasskey(t *testing.T) {
	b, d := passkeyBrowser(t), newDevice(t)
	if b.leave(); !strings.Contains(visible(second(b.get("/login"))), "Angemeldet bleiben") || strings.Contains(second(b.get("/login")), "data-passkey-login") ||
		strings.Contains(second(b.get("/login")), "username webauthn") {
		t.Error("Anmeldeseite ohne Passkeys")
	}
	b.login("admin", password)
	if code, out := b.register(d); code != 200 || out["name"] != "MacBook" {
		t.Fatalf("Passkey nicht angelegt: %d %v", code, out)
	}
	page := visible(second(b.get("/profile")))
	if !strings.Contains(page, "MacBook") || !strings.Contains(page, "noch nicht benutzt") {
		t.Errorf("Konto: %s", page)
	}
	if o := b.options("/user/passkeys/options"); o["excludeCredentials"].([]any)[0].(step)["id"] != b64.EncodeToString(d.id) {
		t.Errorf("das Gerät kann einen zweiten Passkey anlegen: %v", o)
	}
	b.leave()

	if login := second(b.get("/login")); !strings.Contains(login, "Mit Passkey anmelden") || !strings.Contains(login, "proxapps.example.com") {
		t.Error("Anmeldeseite bietet den Passkey nicht an")
	}
	b.get("/apps?x=1")
	o := b.options("/passkeys/login/options")
	if o["user"] != nil || o["allowCredentials"] != nil || o["userVerification"] != "required" {
		t.Errorf("Frage: %v", o)
	}
	answer := d.get(o)
	if out := b.wants(200, "POST", "/passkeys/login", step{"credential": answer}); out["redirect"] != "/apps?x=1" {
		t.Errorf("Antwort: %v", out)
	}
	if !b.signedIn() || !strings.Contains(visible(second(b.get("/profile"))), "zuletzt benutzt") {
		t.Error("nicht angemeldet")
	}
	// the same answer does not work a second time
	b.leave()
	b.wants(422, "POST", "/passkeys/login", step{"credential": answer})
	b.options("/passkeys/login/options")
	b.wants(422, "POST", "/passkeys/login", step{"credential": answer})
	if b.signedIn() {
		t.Error("alte Antwort angenommen")
	}
	// "Angemeldet bleiben"
	b.wants(200, "POST", "/passkeys/login", step{"credential": d.get(b.options("/passkeys/login/options")), "remember": true})
	b.exec(`DELETE FROM web_sessions`)
	if !b.signedIn() {
		t.Error("nach dem Ende der Sitzung nicht angemeldet")
	}
}

func TestUnsuitablePasskeysAreRefused(t *testing.T) {
	b, d := passkeyBrowser(t), newDevice(t)
	evil := newDevice(t)
	evil.origin = "https://evil.example.com"
	if code, _ := b.register(evil); code != 422 || b.count(`SELECT count(*) FROM passkeys`) != 0 {
		t.Errorf("andere Adresse beim Anlegen: %d", code)
	}
	b.wants(422, "POST", "/user/passkeys", step{"name": "", "credential": d.create(b.options("/user/passkeys/options"))})
	b.wants(422, "POST", "/user/passkeys", step{"name": "ohne Frage", "credential": step{}})
	b.options("/user/passkeys/options")
	b.wants(422, "POST", "/user/passkeys", "kein Objekt")
	if code, _ := b.register(d); code != 200 {
		t.Fatal("Passkey nicht angelegt")
	}
	if code, _ := b.register(d); code != 422 {
		t.Errorf("derselbe Schlüssel zweimal: %d", code)
	}
	b.leave()

	try := func(name string, change func(d *device)) {
		t.Helper()
		other := *d
		change(&other)
		if code, _ := b.json("POST", "/passkeys/login", step{"credential": other.get(b.options("/passkeys/login/options"))}); code != 422 || b.signedIn() {
			t.Errorf("%s: %d", name, code)
		}
	}
	try("andere Adresse", func(d *device) { d.origin = "https://evil.example.com" })
	try("nur berührt", func(d *device) { d.flags = 0x01 })
	try("fremder Schlüssel", func(d *device) { d.key = evil.key })
	try("unbekannter Schlüssel", func(d *device) { d.id = evil.id })
	try("anderer Benutzer", func(d *device) { d.handle = b64.EncodeToString([]byte("jemand")) })
	b.wants(200, "POST", "/passkeys/login", step{"credential": d.get(b.options("/passkeys/login/options"))})
	b.leave()
	try("Kopie mit altem Zähler", func(d *device) { d.count = 0 })
}

func TestOnlyTheOwnerRemovesAPasskey(t *testing.T) {
	b, d := passkeyBrowser(t), newDevice(t)
	if code, _ := b.register(d); code != 200 {
		t.Fatal("Passkey nicht angelegt")
	}
	b.exec(`INSERT INTO users (username, password) SELECT 'gast', password FROM users`)
	b.leave()
	b.login("gast", password)
	b.confirm()
	b.wants(403, "DELETE", "/user/passkeys/1", nil)
	b.wants(404, "DELETE", "/user/passkeys/2", nil)
	if page := visible(second(b.get("/profile"))); strings.Contains(page, "MacBook") {
		t.Error("fremder Passkey zu sehen")
	}
	b.leave()
	b.login("admin", password)
	b.confirm()
	b.wants(200, "DELETE", "/user/passkeys/1", nil)
	b.leave()
	b.wants(422, "POST", "/passkeys/login", step{"credential": d.get(b.options("/passkeys/login/options"))})
}

// testdata/passkey-php.json is a passkey as 1.x (PHP, the package PK95 Core uses too) stores it, with an invented key.
func TestPasskeysOfPHPKeepWorking(t *testing.T) {
	raw, err := os.ReadFile("testdata/passkey-php.json")
	if err != nil {
		t.Fatal(err)
	}
	var sample struct {
		Credential json.RawMessage
		Key        string
	}
	var old step
	if json.Unmarshal(raw, &sample) != nil || json.Unmarshal(sample.Credential, &old) != nil {
		t.Fatal("Beispiel nicht lesbar")
	}
	b, d := passkeyBrowser(t), newDevice(t)
	scalar, _ := hex.DecodeString(sample.Key)
	d.key.D = new(big.Int).SetBytes(scalar)
	d.key.X, d.key.Y = elliptic.P256().ScalarBaseMult(scalar)
	d.id, _ = b64.DecodeString(old["publicKeyCredentialId"].(string))
	d.handle, d.flags = old["userHandle"].(string), 0x1d // may be and is backed up
	b.exec(`INSERT INTO passkeys (user_id, name, credential_id, credential, created_at, updated_at) VALUES (1, 'iPhone', ?, ?, '2026-11-01 08:00:00', '2026-11-01 08:00:00')`,
		old["publicKeyCredentialId"], string(sample.Credential))

	if page := visible(second(b.get("/profile"))); !strings.Contains(page, "Chrome on Mac · angelegt 01.11.2026 09:00 · noch nicht benutzt") {
		t.Errorf("Konto: %s", page)
	}
	b.leave()
	b.wants(200, "POST", "/passkeys/login", step{"credential": d.get(b.options("/passkeys/login/options"))})

	// what 1.x reads after going back: the same fields, only the counter moved
	var stored string
	if err := b.server.store.DB.QueryRowContext(context.Background(), `SELECT credential FROM passkeys`).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	var now step
	json.Unmarshal([]byte(stored), &now)
	if now["counter"] != 1.0 {
		t.Errorf("Zähler: %v", now["counter"])
	}
	now["counter"] = old["counter"]
	a, _ := json.Marshal(old)
	if c, _ := json.Marshal(now); !bytes.Equal(a, c) {
		t.Errorf("anderes Format:\n%s\n%s", a, c)
	}
}

// ---- password ----------------------------------------------------------------------------------

func TestChangingThePassword(t *testing.T) {
	b := passkeyBrowser(t)
	change := func(current, password, again string) string {
		t.Helper()
		res, _ := b.post("/profile", "/profile", url.Values{"current": {current}, "password": {password}, "password2": {again}})
		if res.Header.Get("Location") != "/profile" {
			t.Fatalf("Antwort: %d %s", res.StatusCode, res.Header.Get("Location"))
		}
		return visible(second(b.get("/profile")))
	}
	page := change("falsch", "kurz", "kurz")
	if !strings.Contains(page, "Das aktuelle Passwort ist falsch.") || strings.Count(page, "Mindestens 10 Zeichen.") != 2 {
		t.Errorf("Meldungen: %s", page)
	}
	if page := change(password, "noch-laenger-2", "noch-laenger-3"); !strings.Contains(page, "Die Passwörter stimmen nicht überein.") {
		t.Errorf("Meldungen: %s", page)
	}

	// every other sign-in ends, also the old one of 1.x; other users stay
	b.exec(`INSERT INTO users (username, password, remember_token) VALUES ('gast', 'x', 'bleibt')`)
	b.exec(`INSERT INTO sessions (id, user_id, payload, last_activity) VALUES ('a', 1, '', 0), ('c', 2, '', 0)`)
	b.exec(`INSERT INTO web_sessions (id, user_id, csrf, last_use, expires_at) VALUES ('a', 1, '', 0, 9999999999), ('c', 2, '', 0, 9999999999)`)
	b.exec(`UPDATE users SET remember_token = 'alt' WHERE id = 1`)
	b.post("/profile", "/profile", url.Values{"current": {password}, "password": {"noch-laenger-2"}, "password2": {"noch-laenger-2"}})
	if page := second(b.get("/profile")); !strings.Contains(page, "Passwort geändert.") {
		t.Error("keine Bestätigung")
	}
	for _, table := range []string{"sessions", "web_sessions"} {
		if b.count(`SELECT count(*) FROM `+table+` WHERE id = 'a'`) != 0 || b.count(`SELECT count(*) FROM `+table+` WHERE id = 'c'`) != 1 {
			t.Errorf("falsche Einträge in %s", table)
		}
	}
	if b.count(`SELECT count(*) FROM users WHERE length(remember_token) = 60 AND id = 1 OR remember_token = 'bleibt'`) != 2 {
		t.Error("falsche Merker für „Angemeldet bleiben“")
	}
	b.leave()
	if b.login("admin", password); b.signedIn() {
		t.Error("das alte Passwort gilt noch")
	}
	if b.login("admin", "noch-laenger-2"); !b.signedIn() {
		t.Error("das neue Passwort gilt nicht")
	}
}

func TestPasskeysNeedHTTPS(t *testing.T) {
	b := start(t, map[string]string{"APP_URL": "http://192.0.2.10:8080"})
	b.user("admin", password)
	b.login("admin", password)
	if _, body := b.get("/profile"); !strings.Contains(body, "data-passkey-hint") {
		t.Error("kein Hinweis, warum es nicht geht")
	}
}
