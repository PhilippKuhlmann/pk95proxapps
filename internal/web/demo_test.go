package web

import (
	"fmt"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"pk95proxapps/internal/demo"
	"pk95proxapps/internal/remote"
	"pk95proxapps/internal/store"
)

// visitor is signed in to the demo.
func visitor(t *testing.T) *browser {
	t.Helper()
	b := start(t, map[string]string{"PK95_DEMO": "yes", "TRUSTED_PROXIES": "127.0.0.1"})
	b.leads(b.login(demo.User, demo.Password), "/")
	return b
}

// stored is everything in the database except what a visitor may change.
func (b *browser) stored() string {
	b.t.Helper()
	var out strings.Builder
	tables, err := b.store.DB.Query(`SELECT name FROM sqlite_master WHERE type = 'table' AND name NOT IN ('web_sessions') ORDER BY name`)
	if err != nil {
		b.t.Fatal(err)
	}
	var names []string
	for tables.Next() {
		var name string
		if err := tables.Scan(&name); err != nil {
			b.t.Fatal(err)
		}
		names = append(names, name)
	}
	tables.Close()
	for _, name := range names {
		rows, err := b.store.DB.Query(`SELECT * FROM "` + name + `"`)
		if err != nil {
			b.t.Fatal(err)
		}
		columns, _ := rows.Columns()
		for rows.Next() {
			values := make([]any, len(columns))
			for i := range values {
				values[i] = new(any)
			}
			if err := rows.Scan(values...); err != nil {
				b.t.Fatal(err)
			}
			for i, v := range values {
				if name != "users" || columns[i] != "remember_token" && columns[i] != "updated_at" {
					fmt.Fprint(&out, name, ".", columns[i], "=", *v.(*any), ";")
				}
			}
		}
		rows.Close()
	}
	return out.String()
}

func TestDemoShowsItsSamples(t *testing.T) {
	b := start(t, map[string]string{"PK95_DEMO": "yes"})
	if _, body := b.get("/login"); !strings.Contains(body, "data-demo-login") || !strings.Contains(body, "<dd>"+demo.Password+"</dd>") ||
		!strings.Contains(body, `value="`+demo.User+`"`) || !strings.Contains(body, `value="`+demo.Password+`"`) {
		t.Error("die Anmeldeseite nennt den Zugang nicht oder füllt die Felder nicht aus")
	}
	b.leads(b.login(demo.User, demo.Password), "/")
	for _, path := range []string{"/", "/apps", "/apps/vaultwarden", "/deployments", page(1), page(6), page(7), "/updates", "/settings", "/connections", "/connections/1/edit", "/settings/profiles/2/edit", "/profile"} {
		if res, body := b.get(path); res.StatusCode != 200 || !strings.Contains(body, "data-demo-banner") {
			t.Errorf("%s: %d oder ohne Hinweis", path, res.StatusCode)
		}
	}
	b.open("/deployments", "deployments").shows("Aktive Apps", "paperless", "nextcloud", "192.168.10.51", "Verlauf", "Immich")
	b.open("/updates", "updates").shows("nextcloud", "11.7.0")
	b.open("/", "dashboard").child("connection-status").shows("Proxmox-Cluster Musterstadt", "Proxmox VE 9.1.2 · 2 Node(s)", "pve1", "16 CPU")
	p := b.open(page(2), "deployment").shows("vault", "Vaultwarden ist bereit")
	p.child("container-status").shows("läuft")
	b.open(page(7), "deployment").shows("Ausrollen fehlgeschlagen", "Immich braucht für die Gesichtserkennung", "Container wurde automatisch entfernt.")
	b.open("/connections", "connections").call("test", 1).notice("success", "Verbindung OK – Proxmox VE 9.1.2, 2 Node(s), 12 Gäste.")
	b.open("/profile", "profile.passkeys").shows("Passkeys sind in der Demo abgeschaltet.").hides("Passkey hinzufügen")
	if strings.Contains(b.log.String(), "level=ERROR") {
		t.Errorf("Log: %s", b.log)
	}
}

// What a visitor may call. Extend it only for actions that store nothing.
var harmless = map[string][]string{
	"deploy":          {"loadNodes", "resetResources", "setNetMode", "suggestIp", "suggestVmid"},
	"connections":     {"test"},
	"connection-form": {"accept", "discard", "setTls"}, // only what stands in the form
	"deployments":     {"goToPage"},
	"deployment":      {"refreshLive", "toggleReveal"},
}

func TestDemoNotesAreFilledIn(t *testing.T) {
	b := visitor(t)
	if n := b.count(`SELECT count(*) FROM deployments WHERE result GLOB '*{[A-Z]*'`); n != 0 {
		t.Error("Platzhalter in den Hinweisen:", n)
	}
	b.open(page(2), "deployment").shows("https://vault.muster.example/admin")
	b.open(page(4), "deployment").hides("{ACCESS_URL}", "{LOGIN_HINT}")
}

func TestDemoRefusesEveryActionThatWrites(t *testing.T) {
	b := visitor(t)
	before := b.stored()
	where := map[string]string{"dashboard": "/", "connection-status": "/", "apps": "/apps", "deploy": "/apps/vaultwarden", "deployments": "/deployments", "deployment": page(1),
		"container-status": page(1), "updates": "/updates", "connections": "/connections", "connection-form": "/connections/1/edit", "settings": "/settings", "profile-form": "/settings/profiles/1/edit",
		"profile.passkeys": "/profile"}
	refused := 0
	for name, actions := range b.server.live.Actions() {
		path, ok := where[name]
		if !ok {
			t.Fatalf("unbekannte Komponente %s: hier und in der Demo prüfen", name)
		}
		for _, action := range actions {
			args := []any{1}
			switch action {
			case "action":
				args = []any{"stop"}
			case "rollback":
				args = []any{7}
			case "submit", "save":
				args = []any{step{}}
			}
			_, body := b.get(path)
			p := (&screen{b: b, token: csrf.FindStringSubmatch(body)[1], html: body}).child(name).call(action, args...)
			if p.status != http.StatusOK {
				t.Errorf("%s.%s: %d", name, action, p.status)
			}
			told := slices.ContainsFunc(p.dispatched("notice"), func(n step) bool { return n["text"] == demo.Message })
			if told == slices.Contains(harmless[name], action) {
				t.Errorf("%s.%s: abgelehnt = %v", name, action, told)
			}
			if told {
				refused++
				if p.effects["redirect"] != nil || len(p.dispatched("notice")) != 1 {
					t.Errorf("%s.%s tut trotzdem etwas: %v", name, action, p.effects)
				}
			}
			if b.stored() != before {
				t.Fatalf("%s.%s hat die Datenbank geändert", name, action)
			}
		}
	}
	if refused < 18 {
		t.Errorf("nur %d Aktionen geprüft", refused)
	}
}

func TestDemoFormsCanBeFilledIn(t *testing.T) {
	b := visitor(t)
	before := b.stored()
	p := b.open("/apps/vaultwarden", "deploy").shows("Proxmox-Cluster Musterstadt").holds("v.ip", "192.168.10.50").holds("checks.ip.ok", true)
	p.set("v.hostname", "probe").set("v.net_mode", "dhcp").set("v.node", "pve2").holds("v.hostname", "probe").holds("v.node", "pve2").holds("v.rootfs_storage", "local-zfs")
	p.call("submit").notice("error", demo.Message).holds("v.hostname", "probe")
	b.open("/deployments", "deployments").set("status", store.Failed).shows("Immich").hides("Vaultwarden")
	b.open("/apps", "apps").set("search", "vault").shows("Vaultwarden").hides("Immich")
	b.open("/settings", "settings").set("form.timezone", "UTC").holds("form.timezone", "UTC")
	b.open("/settings/profiles/2/edit", "profile-form").shows("VMID")
	if b.stored() != before {
		t.Error("das Ausfüllen hat etwas gespeichert")
	}
}

func TestDemoRefusesEveryWriteRoute(t *testing.T) {
	b := visitor(t)
	before := b.stored()
	change := url.Values{"current": {demo.Password}, "password": {"etwas-neues-1"}, "password2": {"etwas-neues-1"}}
	res, _ := b.post("/profile", "/profile", change)
	b.leads(res, "/") // without the page it came from
	_, form := b.get("/profile")
	sent := url.Values{"_token": {csrf.FindStringSubmatch(form)[1]}, "current": {demo.Password}}
	back, err := http.NewRequest("POST", b.base+"/profile", strings.NewReader(sent.Encode()))
	if err != nil {
		t.Fatal(err)
	}
	back.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	back.Header.Set("Referer", b.base+"/profile")
	res, _ = b.do(back, nil)
	b.leads(res, "/profile")
	if _, body := b.get("/profile"); !strings.Contains(body, demo.Message) {
		t.Error("keine Meldung")
	}
	for _, call := range [][2]string{{"POST", "/profile"}, {"POST", "/profile/confirm"}, {"GET", "/user/passkeys/options"}, {"POST", "/user/passkeys"}, {"DELETE", "/user/passkeys/1"}, {"POST", "/setup"},
		{"POST", "/passkeys/login"}, {"POST", "/api/deployments"}, {"DELETE", "/api/deployments/1"}, {"POST", "/api/deployments/1/remove"}, {"POST", "/api/updates"}, {"PUT", "/api/settings"},
		{"POST", "/api/connections"}, {"POST", "/api/connections/fingerprint"}, {"DELETE", "/api/connections/1"}, {"POST", "/api/deployer-key"}, {"PATCH", "/api/settings"}, {"POST", "/api/gibt/es/nicht"}} {
		if out := b.wants(403, call[0], call[1], step{"name": "x"}); out["error"] != demo.Message {
			t.Errorf("%s %s: %v", call[0], call[1], out)
		}
	}
	if b.stored() != before {
		t.Error("die Datenbank hat sich geändert")
	}
	// another address on the way back is no way out
	_, body := b.get("/profile")
	change.Set("_token", csrf.FindStringSubmatch(body)[1])
	r, err := http.NewRequest("POST", b.base+"/profile", strings.NewReader(change.Encode()))
	if err != nil {
		t.Fatal(err)
	}
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	r.Header.Set("Referer", "https://evil.example.com//evil.example.com/")
	res, _ = b.do(r, nil)
	b.leads(res, "/")
}

// The database is the last layer: what the others let through by mistake stops here.
func TestDemoDatabaseIsLocked(t *testing.T) {
	b := visitor(t)
	before := b.stored()
	for _, query := range []string{`UPDATE users SET password = 'x'`, `UPDATE users SET remember_token = 'x', password = 'x'`, `INSERT INTO jobs (queue, payload, attempts, available_at, created_at) VALUES ('default', '', 0, 0, 0)`,
		`DELETE FROM deployments`, `UPDATE deployments SET status = 'removed'`, `INSERT OR REPLACE INTO settings (key, value) VALUES ('timezone', '"UTC"')`, `DELETE FROM users`} {
		if _, err := b.store.DB.Exec(query); err == nil || !strings.Contains(err.Error(), demo.Message) {
			t.Errorf("%s: %v", query, err)
		}
	}
	if b.stored() != before {
		t.Error("die Datenbank hat sich geändert")
	}
	b.later(6 * time.Hour)
	if err := demo.Checked(t.Context(), b.store); err != nil {
		t.Error(err)
	}
	if d := b.reload(&store.Deployment{ID: 1}); d.CheckedAt.Unix() != b.now().Unix() {
		t.Errorf("geprüft: %v", d.CheckedAt)
	}
}

func TestDemoSignInIsLimitedPerAddress(t *testing.T) {
	b := start(t, map[string]string{"PK95_DEMO": "1", "TRUSTED_PROXIES": "127.0.0.1"})
	from := func(ip, password string) string {
		_, body := b.get("/login")
		r, err := http.NewRequest("POST", b.base+"/login", strings.NewReader(url.Values{"username": {demo.User}, "password": {password}, "remember": {"1"}, "_token": {csrf.FindStringSubmatch(body)[1]}}.Encode()))
		if err == nil {
			r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			r.Header.Set("X-Forwarded-For", ip)
		}
		res, _ := b.do(r, err)
		return res.Header.Get("Location")
	}
	for range 8 {
		from("198.51.100.7", "falsch")
	}
	if to := from("198.51.100.7", demo.Password); to != "/login" {
		t.Error("ohne Grenze")
	}
	// everybody uses the same account: another address still gets in, also to stay signed in
	if to := from("203.0.113.5", demo.Password); to != "/" {
		t.Error("ein Besucher sperrt die anderen aus")
	}
	res, _ := b.post("/settings", "/logout", url.Values{})
	b.leads(res, "/login")
	if to := from("198.51.100.7", demo.Password); to != "/login" {
		t.Error("die Grenze ist weg")
	}
}

func TestDemoNeverLeavesTheProgram(t *testing.T) {
	b := visitor(t)
	e := b.server.engine
	for name, client := range map[string]*http.Client{"HTTP": e.HTTP, "Probe": e.Probe, "Proxmox": {Transport: e.Transport}} {
		res, err := client.Get("https://192.0.2.2:8006/")
		if err != nil || res.StatusCode < 400 {
			t.Errorf("%s: %v", name, err)
		}
		if err == nil {
			res.Body.Close()
		}
	}
	if _, err := e.Inspect(t.Context(), "https://192.0.2.2:8006"); err == nil {
		t.Error("ein Zertifikat von außen")
	}
	if e.Dial(t.Context(), "192.0.2.51:22") == nil || e.Ping(t.Context(), "192.0.2.51") {
		t.Error("ein Port oder eine Adresse von außen")
	}
	if len(b.pve.Calls("")) != 0 {
		t.Error("das Cluster der Tests wurde gefragt")
	}
}

func TestWithoutDemoNothingIsLocked(t *testing.T) {
	b := member(t)
	if b.server.cfg.Demo || b.count(`SELECT count(*) FROM sqlite_master WHERE type = 'trigger'`) != 0 {
		t.Error("gesperrt ohne Demo")
	}
	b.wants(200, "PUT", "/api/settings", step{"timezone": "UTC"})
}

// A new address that writes must not be forgotten here, so the list comes from the code itself.
func TestDemoRefusesWhateverWrites(t *testing.T) {
	b := visitor(t)
	before := b.stored()
	var found []string
	for _, file := range []string{"web.go", "../api/api.go"} {
		raw, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range regexp.MustCompile(`"((?:POST|PUT|PATCH|DELETE) /[^"]+)"`).FindAllStringSubmatch(string(raw), -1) {
			found = append(found, m[1])
		}
	}
	if len(found) < 25 {
		t.Fatal(found)
	}
	for _, route := range found {
		switch route {
		case "POST /login", "POST /logout", "POST /api/apps/{id}/form", "POST /api/profiles/preview", "POST /core/backup/prepare": // change nothing that stays, the last is closed without PK95 Core
			continue
		}
		method, path, _ := strings.Cut(route, " ")
		if out := b.wants(403, method, strings.ReplaceAll(path, "{id}", "1"), step{}); out["error"] != demo.Message {
			t.Errorf("%s: %v", route, out)
		}
	}
	if b.stored() != before {
		t.Error("die Datenbank hat sich geändert")
	}
}

func TestDemoHasNoSSH(t *testing.T) {
	b := visitor(t)
	if _, err := b.server.engine.SSH(t.Context(), remote.Target{Address: "192.0.2.51:22", Timeout: time.Second}); err == nil {
		t.Error("eine Verbindung aus der Demo")
	}
}
