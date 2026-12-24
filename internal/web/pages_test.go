package web

import (
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"testing"

	"pk95proxapps/internal/doc"
	"pk95proxapps/internal/engine"
	"pk95proxapps/internal/pvetest"
	"pk95proxapps/internal/store"
)

var unauthorized = pvetest.Answer{Status: 401, Body: `{"data":null}`}

func (b *browser) connection() *store.Connection {
	b.t.Helper()
	return pvetest.Connection(b.t, b.store)
}

func (b *browser) deployment(connection int64, vmid int, f store.Fields) *store.Deployment {
	b.t.Helper()
	return pvetest.Deployment(b.t, b.store, connection, vmid, f)
}

// finished is a deployment that worked, with more fields changed.
func (b *browser) finished(connection int64, vmid int, more store.Fields) *store.Deployment {
	b.t.Helper()
	f := pvetest.Finished()
	for name, v := range more {
		f[name] = v
	}
	return b.deployment(connection, vmid, f)
}

func (b *browser) reload(d *store.Deployment) *store.Deployment {
	b.t.Helper()
	d, err := b.store.Deployment(b.t.Context(), d.ID)
	if err != nil {
		b.t.Fatal(err)
	}
	return d
}

// setting is a stored value, as JSON.
func (b *browser) setting(name string) string {
	b.t.Helper()
	var value string
	if err := b.store.DB.QueryRowContext(b.t.Context(), `SELECT value FROM settings WHERE key = ?`, name).Scan(&value); err != nil {
		return err.Error()
	}
	return strings.Trim(value, `"`)
}

// jobs counts what waits for a worker.
func (b *browser) jobs() int { b.t.Helper(); return b.count(`SELECT count(*) FROM jobs`) }

var sshKey = regexp.MustCompile(`ssh-ed25519 [A-Za-z0-9+/=]{40,}`)

func page(id int64) string { return fmt.Sprint("/deployments/", id) }

// ---- start, catalog ----------------------------------------------------------------------------

func TestStart(t *testing.T) {
	b := member(t)
	_, body := b.get("/")
	for _, want := range []string{"<title>PK95 ProxApps - ", "PK95 ProxApps " + b.server.cfg.Version, `<script type="module"`} {
		if !strings.Contains(body, want) {
			t.Errorf("es fehlt %s", want)
		}
	}
	// what needs doing stands above the figures
	b.open("/", "dashboard").shows("Noch keine Proxmox-Verbindung", "Apps im Katalog", "Noch nichts ausgerollt.", "AdGuard Home").hides("fehlgeschlagen")

	conn := b.connection()
	b.finished(conn.ID, 2053, store.Fields{"hostname": "adguard-01"})
	p := b.open("/", "dashboard").shows("Erfolgreich ausgerollt", "Tipp: Netzwerkprofil anlegen", "Proxmox-Verbindungen", "adguard-01", "CT 2053", "192.0.2.53", "Erfolgreich").hides("Noch keine Proxmox-Verbindung")
	p.child("connection-status").shows("Homelab", "Proxmox VE 9.0.3 · 2 Node(s) · 2 Gäste", "pve1", "offline").has(`aria-label="erreichbar"`)

	b.pve.Set("GET /version", unauthorized)
	b.open("/", "dashboard").child("connection-status").shows("Homelab", "Anmeldung fehlgeschlagen").has(`aria-label="nicht erreichbar"`)

	pvetest.Profile(t, b.store, nil)
	b.open("/", "dashboard").hides("Tipp: Netzwerkprofil anlegen")

	b.deployment(conn.ID, 2054, store.Fields{"status": store.Failed, "error": "kaputt"})
	b.open("/", "dashboard").shows("1 Deployment ist fehlgeschlagen", "Ansehen", "Verbindungen").has(`href="/deployments?status=failed"`)
}

func TestCatalog(t *testing.T) {
	b := member(t)
	p := b.open("/apps", "apps").shows("App-Katalog", "AdGuard Home", "512 MB RAM", "Ausrollen", "Nextcloud AIO", "Vaultwarden").has("/apps/adguard-home/icon")
	p.lacks("@js(", "{{")
	res, _ := b.get("/apps/adguard-home/icon")
	if res.StatusCode != 200 || res.Header.Get("Content-Type") != "image/svg+xml" || !strings.Contains(res.Header.Get("Content-Security-Policy"), "default-src 'none'") {
		t.Errorf("Symbol: %d %v", res.StatusCode, res.Header)
	}
	for _, path := range []string{"/apps/nope/icon", "/apps/nope", "/apps/..%2f..%2fetc"} {
		if res, _ := b.get(path); res.StatusCode != 404 {
			t.Errorf("%s: %d", path, res.StatusCode)
		}
	}
}

// ---- rolling out -------------------------------------------------------------------------------

func TestFormShowsWhatProxmoxOffers(t *testing.T) {
	b := member(t)
	b.connection()
	pvetest.Profile(t, b.store, func(p *store.Profile) { p.PoolStart, p.PoolEnd, p.Default = "192.0.2.20", "192.0.2.30", true })
	p := b.open("/apps/adguard-home", "deploy")
	p.shows("AdGuard Home ausrollen", "Homelab", "pve1", "local-lvm (lvmthin)", "Empfohlen: 512 MB", "Admin-Passwort", "Jetzt ausrollen").has(`placeholder="leer = generieren"`)
	p.holds("v.node", "pve1").holds("v.rootfs_storage", "local-lvm").holds("v.template_storage", "local").holds("v.bridge", "vmbr0").holds("problem", "")
	// .20 and .21 belong to guests
	p.holds("v.ip", "192.0.2.22").holds("checks.ip.ok", true).holds("checks.vmid.ok", true)
	p.forgets(pvetest.TokenSecret)
}

func TestFormSaysWhatIsWrong(t *testing.T) {
	b := member(t)
	p := b.open("/apps/adguard-home", "deploy")
	p.set("v.hostname", "not_valid!").set("v.cores", "0").call("submit", step{"params.ADMIN_PASS": "ganz-geheim-99"})
	p.shows("Bitte die rot markierten Felder prüfen.").hides("ganz-geheim-99").forgets("ganz-geheim-99")
	for _, want := range []string{"Bitte eine Proxmox-Verbindung wählen.", "Gültiger Hostname: Buchstaben, Ziffern und Bindestriche.", "Wert zwischen 1 und 512."} {
		p.shows(want)
	}
	if b.count(`SELECT count(*) FROM deployments`) != 0 {
		t.Error("trotzdem ein Deployment")
	}
	p.set("v.hostname", "gut").hides("Gültiger Hostname")
}

// Only the browser has what was typed into a password field. Messages and fields come and go around it, so what
// stays needs a place the browser finds again: else it builds the fields anew, and empty.
func TestFormsKeepWhatWasTyped(t *testing.T) {
	b := member(t)
	rollOut := []string{`<form wire:key="form"`, `<div wire:key="errors">`, `<div wire:key="problem">`, `wire:key="f-param_ADMIN_PASS"`, `wire:key="f-rootpw"`, `wire:key="f-vlan"`}
	p := b.open("/apps/adguard-home", "deploy").has(rollOut...)
	p.call("submit", step{}).shows("Bitte die rot markierten Felder prüfen.").has(rollOut...)
	p.call("setNetMode", "dhcp").lacks(`wire:key="ip"`).has(rollOut...)

	connect := []string{`<div wire:key="errors">`, `wire:key="f-secret"`, `wire:key="help"`}
	p = b.open("/connections/new", "connection-form").has(connect...)
	p.set("form.name", "Homelab").set("form.url", "pve.test").set("form.token_id", "proxapps@pve!deploy").call("setTls", "verify")
	b.pve.Set("GET /version", unauthorized)
	p.call("save", step{"token_secret": "aaaa-bbbb"}).shows("Anmeldung fehlgeschlagen").has(connect...)
}

func TestFormChecksWhileTyping(t *testing.T) {
	b := member(t)
	b.connection()
	p := b.open("/apps/adguard-home", "deploy").call("setNetMode", "static")
	p.set("v.vmid", "101").holds("checks.vmid.ok", false).holds("checks.vmid.msg", "bereits vergeben")
	p.set("v.ip", "192.0.2.20").holds("checks.ip.ok", false).shows("vergeben an 101 dns")
	p.set("v.ip", "kaputt").holds("checks.ip.msg", "keine gültige IPv4-Adresse")

	p.set("v.ip", "192.0.2.20").set("v.vmid", "101").set("v.prefix", "24").call("submit")
	p.shows("Die VMID 101 ist bereits vergeben.", "Nächste freie IP")
	p.set("v.vmid", "").call("submit").shows("VMID zwischen 100 und 999999999.")
	p.shows("Bereits vergeben an 101 dns.")
}

func TestFormResources(t *testing.T) {
	p := member(t).open("/apps/adguard-home", "deploy").hides("Auf Empfehlung zurücksetzen")
	p.set("v.memory", "1024").shows("Auf Empfehlung zurücksetzen")
	p.call("resetResources").holds("v.memory", "512").hides("Auf Empfehlung zurücksetzen")
}

func TestTheVMIDFollowsTheAddress(t *testing.T) {
	b := member(t)
	follow := func(p *screen) {
		t.Helper()
		p.call("setNetMode", "static").set("v.ip", "198.51.100.55").holds("v.vmid", "100055")
		p.shows("Abgeleitet aus der IP", "{o3}{o4:03}").set("v.ip", "203.0.113.40").holds("v.vmid", "113040")
		p.call("setNetMode", "dhcp").hides("Abgeleitet aus der IP")
	}
	follow(b.open("/apps/adguard-home", "deploy")) // the pattern needs no Proxmox

	b.connection()
	p := b.open("/apps/adguard-home", "deploy")
	b.pve.Set("*", pvetest.Answer{Err: errors.New("unreachable")})
	follow(p)
}

func TestRollingOut(t *testing.T) {
	b := member(t)
	b.connection()
	p := b.open("/apps/adguard-home", "deploy").call("setNetMode", "static")
	p.set("v.ip", "192.0.2.40").set("v.prefix", "24").set("v.gateway", "192.0.2.1").holds("v.vmid", "2040")
	p.call("submit", step{"root_password": "Wurzel-4711x", "params.ADMIN_PASS": ""}).forgets("Wurzel-4711x")
	p.goes(page(1))
	d := b.reload(&store.Deployment{ID: 1})
	if d.VMID != 2040 || d.IP != "192.0.2.40" || d.Status != store.Queued || b.jobs() != 1 {
		t.Errorf("angelegt: %+v, %d Aufträge", d, b.jobs())
	}
	secrets, err := b.store.Secrets(d)
	if err != nil || secrets.RootPassword != "Wurzel-4711x" || len(secrets.Params["ADMIN_PASS"]) < 12 {
		t.Errorf("Passwörter: %v", err)
	}
	if strings.Contains(b.log.String(), "Wurzel-4711x") {
		t.Error("das Passwort steht im Log")
	}
}

func TestValuesOfAnEarlierDeployment(t *testing.T) {
	b := member(t)
	d := b.finished(0, 2053, store.Fields{"hostname": "adguard-alt"})
	d.Spec["hostname"], d.Spec["memory"] = "adguard-alt", 1024
	if err := b.store.SetDeployment(t.Context(), d.ID, store.Fields{"spec": d.Spec}); err != nil {
		t.Fatal(err)
	}
	b.open("/apps/adguard-home?from=1", "deploy").shows("Werte übernommen aus", "adguard-alt").holds("v.memory", "1024").forgets(pvetest.AppPassword)
	if res, _ := b.get("/apps/adguard-home?from=99"); res.StatusCode != 200 && res.StatusCode != 404 {
		t.Errorf("unbekannte Vorlage: %d", res.StatusCode)
	}
}

// ---- deployments -------------------------------------------------------------------------------

func TestDeploymentsInThreeParts(t *testing.T) {
	b := member(t)
	b.open("/deployments", "deployments").shows("Noch nichts ausgerollt.")
	b.finished(0, 9121, store.Fields{"hostname": "dns-live"})
	b.deployment(0, 9122, store.Fields{"hostname": "dns-new", "status": store.Running, "step": "install"})
	b.deployment(0, 9123, store.Fields{"hostname": "dns-old", "status": store.Removed})
	b.deployment(0, 9124, store.Fields{"hostname": "adguard-07", "status": store.Failed})
	p := b.open("/deployments", "deployments").has("/apps/adguard-home/icon", "wire:poll")
	p.shows("Läuft gerade", "dns-new", "Aktive Apps", "dns-live", "Verlauf", "adguard-07")
	p.shows("Verlauf", "dns-old").shows("9124").shows("Fehlgeschlagen")
	p.set("status", store.Failed).shows("adguard-07").hides("dns-old", "dns-live")
	b.open("/deployments?status=removed", "deployments").shows("dns-old").hides("adguard-07")
}

func TestLongListsHavePages(t *testing.T) {
	b := member(t)
	for i := range 60 {
		b.deployment(0, 5000+i, store.Fields{"hostname": fmt.Sprintf("alt-%02d", i), "status": store.Removed})
	}
	p := b.open("/deployments?status=removed", "deployments").shows("alt-59", "Seite 1 von 2", "60 Deployments").hides("alt-00")
	p.call("goToPage", 2).shows("alt-00", "Seite 2 von 2").hides("alt-59")
	p.set("status", store.Failed).holds("page", 1.0)
}

func TestDeploymentPage(t *testing.T) {
	b := member(t)
	d := b.finished(b.connection().ID, 2053, store.Fields{"hostname": "adguard-07"})
	if err := b.store.AddLog(t.Context(), d.ID, 0, "info", "validate", "Hallo aus dem Protokoll"); err != nil {
		t.Fatal(err)
	}
	p := b.open(page(d.ID), "deployment")
	for _, want := range []string{"adguard-07", "Debian-Vorlage", "Funktionsprüfung", "AdGuard Home ist bereit", "http://192.0.2.53:80/", "Erneut ausrollen", "Container entfernen"} {
		p.shows(want)
	}
	p.has("Hallo aus dem Protokoll", "action('shutdown')").lacks("@js(", "wire:poll.1500ms").forgets(pvetest.AppPassword)

	p.call("toggleReveal").holds("showSecrets", true).shows(pvetest.AppPassword).shows(pvetest.RootPassword)
	for _, secret := range []string{pvetest.AppPassword, pvetest.RootPassword} {
		if strings.Contains(p.snapshot, secret) {
			t.Errorf("%s steht im Zustand der Seite", secret)
		}
	}
	p.call("toggleReveal").forgets(pvetest.AppPassword)
	if res, _ := b.get(page(99)); res.StatusCode != 404 {
		t.Errorf("unbekanntes Deployment: %d", res.StatusCode)
	}
}

func TestAnActiveDeploymentIsFollowed(t *testing.T) {
	b := member(t)
	d := b.deployment(0, 2053, store.Fields{"status": store.Running, "step": "create"})
	p := b.open(page(d.ID), "deployment").has("wire:poll.1500ms", "Eingeplant.")
	if err := b.store.AddLog(t.Context(), d.ID, 0, "step", "create", "zweite Zeile"); err != nil {
		t.Fatal(err)
	}
	p.call("refreshLive")
	sent := p.dispatched("log-lines")
	if len(sent) != 1 || len(sent[0]["lines"].([]any)) != 1 || sent[0]["lines"].([]any)[0].(step)["message"] != "zweite Zeile" {
		t.Errorf("Zeilen: %v", sent)
	}
	if p.call("refreshLive"); len(p.dispatched("log-lines")) != 0 {
		t.Error("eine Zeile kommt zweimal")
	}
	p.call("action", "stop").notice("error", "Aktion nicht möglich.")
	p.call("deleteEntry").notice("error", "")
	b.reload(d)
	p.call("cancel").notice("success", "Abbruch angefordert.")
	if d = b.reload(d); !d.CancelRequested || d.Status != store.Running {
		t.Errorf("nach dem Abbrechen: %+v", d)
	}
}

// The log keeps its lines in the browser, which finds it by these keys when sections above it come and go.
func TestTheLogStaysInPlace(t *testing.T) {
	b := member(t)
	keys := []string{`<div wire:key="columns"`, `<div wire:ignore wire:key="log"`}
	d := b.finished(b.connection().ID, 2053, nil)
	p := b.open(page(d.ID), "deployment").has(`wire:key="ready"`).has(keys...)
	p.call("destroyContainer").lacks(`wire:key="ready"`).has(`aria-label="Fortschritt beim Entfernen"`).has(keys...)
	b.open(page(b.deployment(0, 2054, store.Fields{"status": store.Failed, "error": "kaputt"}).ID), "deployment").has(keys...)
}

func TestCancellingAQueuedDeployment(t *testing.T) {
	b := member(t)
	d := b.deployment(0, 2053, nil)
	b.open(page(d.ID), "deployment").call("cancel").notice("success", "Deployment abgebrochen.").shows("Ausrollen abgebrochen").lacks("wire:poll.1500ms")
	if d = b.reload(d); d.Status != store.Cancelled || d.Error != "Vom Benutzer abgebrochen." || d.FinishedAt.IsZero() {
		t.Errorf("danach: %+v", d)
	}
}

func TestDeletingAnEntry(t *testing.T) {
	b := member(t)
	d := b.finished(0, 2053, store.Fields{"hostname": "weg"})
	b.open(page(d.ID), "deployment").call("deleteEntry").goes("/deployments")
	if b.count(`SELECT count(*) FROM deployments`) != 0 {
		t.Error("der Eintrag ist noch da")
	}
	if _, body := b.get("/deployments"); !strings.Contains(body, "Eintrag für weg gelöscht (der Container selbst bleibt unberührt).") {
		t.Error("keine Bestätigung auf der nächsten Seite")
	}
}

// What may be done with the container depends on whether there is one.
func TestContainerActions(t *testing.T) {
	b := member(t)
	conn := b.connection().ID
	open := func(f store.Fields) *screen {
		t.Helper()
		return b.open(page(b.deployment(conn, 2053, f).ID), "deployment")
	}
	p := open(store.Fields{"status": store.Failed, "step": "validate", "error": "kaputt"})
	p.shows("Ausrollen fehlgeschlagen", "kaputt").hides("Container entfernen", "Container wurde automatisch entfernt.").lacks("action('shutdown')", "wire:poll.1500ms")
	p.call("destroyContainer").notice("error", "Container kann gerade nicht entfernt werden.")
	p.call("action", "start").notice("error", "Aktion nicht möglich.")
	p.call("action", "format").notice("error", "Aktion nicht möglich.")

	open(store.Fields{"status": store.Failed, "step": "install", "error": "kaputt", "result": doc.Doc{"container_created": true}}).shows("Container entfernen").has("action('shutdown')")

	for _, status := range []string{store.Failed, store.Cancelled} {
		p = open(store.Fields{"status": status, "step": "install", "error": "kaputt", "result": doc.Doc{"container_created": true, "container_removed": true}})
		p.shows("Container wurde automatisch entfernt.").hides("Container entfernen").lacks("action('shutdown')")
		p.call("action", "start").notice("error", "Aktion nicht möglich.")
	}

	d := b.finished(conn, 2054, nil)
	b.pve.Task("POST /nodes/pve1/lxc/2054/status/shutdown", "UPID:pve1:down", "OK")
	b.pve.Set("GET /nodes/pve1/lxc/2054/config", pvetest.M{"hostname": d.Hostname, "tags": fmt.Sprintf("%s;%s-d%d", engine.Tag, engine.Tag, d.ID)})
	b.pve.Set("GET /nodes/pve1/lxc/2054/status/current", pvetest.M{"status": "stopped"})
	b.open(page(d.ID), "deployment").call("action", "shutdown").notice("success", "Container 2054 heruntergefahren.")

	// the steps of the removal stay, the button goes
	open(store.Fields{"status": store.Removed, "step": "done", "result": doc.Doc{"container_created": true}}).
		has(`aria-label="Fortschritt beim Entfernen"`).lacks("$wire.destroyContainer()", "action('shutdown')")
}

func TestUpdateCardAndRollback(t *testing.T) {
	b := member(t)
	conn := b.connection()
	b.pve.Set("GET /nodes/pve1/lxc/2053/status/current", pvetest.M{"status": "running", "uptime": 90000, "cpu": 0.02, "cpus": 1, "mem": 1 << 28, "maxmem": 1 << 29})
	d := b.finished(conn.ID, 2053, store.Fields{"app_version": "v0.107.80"})
	run := pvetest.Run(t, b.store, d.ID, store.Fields{"status": store.Success, "snapshot": "pk95proxapps_upd_20261108_030000", "snapshot_exists": true, "finished_at": "2026-11-08 03:00:00"})
	p := b.open(page(d.ID), "deployment").shows("Updates", "v0.107.80", "Zurückrollen")
	p.child("container-status").shows("läuft")
	p.call("rollback", run.ID).notice("success", "Rollback auf pk95proxapps_upd_20261108_030000 eingeplant.")
	if b.jobs() != 1 {
		t.Error("kein Auftrag")
	}
}

// ---- updates -----------------------------------------------------------------------------------

func TestUpdatesPage(t *testing.T) {
	b := member(t)
	conn := b.connection().ID
	b.finished(conn, 2053, store.Fields{"hostname": "adguard-a", "app_version": "v0.107.80", "latest_version": "v0.107.81", "os_updates": 3})
	current := b.finished(conn, 2054, store.Fields{"hostname": "adguard-b", "os_updates": 0, "app_version": "v1", "latest_version": "v1"})
	b.deployment(conn, 2055, store.Fields{"hostname": "still-running", "status": store.Running})
	p := b.open("/updates", "updates").shows("Alle aktualisieren (1)", "adguard-a", "v0.107.81", "3 Paket(e)").hides("still-running")

	p.call("updateAll").notice("success", "1 Update(s) eingeplant.")
	p.call("update", 1).notice("error", "")
	if n := b.count(`SELECT count(*) FROM update_runs WHERE deployment_id = 1`); n != 1 || b.jobs() != 1 {
		t.Errorf("%d Läufe, %d Aufträge", n, b.jobs())
	}
	p.call("update", current.ID).notice("success", "Update für adguard-b eingeplant.")
	p.call("checkAll").notice("success", "Prüfung gestartet – die Ergebnisse erscheinen gleich.").has("wire:poll")
	if b.jobs() != 3 {
		t.Errorf("%d Aufträge", b.jobs())
	}

	p.set("form.auto_update_time", "25:00").set("form.keep_snapshots", "0").call("saveSettings")
	p.lacks(`"notice"`)
	if b.setting("auto_update_time") == "25:00" {
		t.Error("ungültige Uhrzeit gespeichert")
	}
	p.set("form.auto_update_time", "04:30").set("form.keep_snapshots", "5").set("form.auto_update_enabled", true).call("saveSettings").notice("success", "Update-Einstellungen gespeichert.")
	if b.setting("auto_update_enabled") != "true" || b.setting("auto_update_time") != "04:30" || b.setting("keep_snapshots") != "5" {
		t.Error("Einstellungen nicht gespeichert")
	}
}

// ---- connections -------------------------------------------------------------------------------

func TestConnectionsPage(t *testing.T) {
	b := member(t)
	conn := b.connection()
	d := b.deployment(conn.ID, 2053, store.Fields{"status": store.Running})
	p := b.open("/connections", "connections").shows("Homelab", "https://pve.test:8006").lacks("@js(").forgets(pvetest.TokenSecret)
	p.call("test", conn.ID).notice("success", "Verbindung OK – Proxmox VE 9.0.3, 2 Node(s), 2 Gäste.")
	p.call("delete", conn.ID).notice("error", "Die Verbindung wird gerade von einem laufenden Deployment genutzt.")
	if err := b.store.SetDeployment(t.Context(), d.ID, pvetest.Finished()); err != nil {
		t.Fatal(err)
	}
	p.call("delete", conn.ID).notice("success", "Verbindung „Homelab“ gelöscht.").hides("https://pve.test:8006")
	if b.count(`SELECT count(*) FROM connections`) != 0 || b.reload(d).ConnectionID != 0 {
		t.Error("Verbindung noch da oder am Deployment")
	}
	p.call("delete", 99).notice("error", "")
}

func TestNewConnection(t *testing.T) {
	b := member(t)
	p := b.open("/connections/new", "connection-form").shows("Neue Proxmox-Verbindung", "Fingerabdruck abrufen").has("pveum role add PK95ProxApps")
	p.set("form.token_id", "root").call("save", step{"token_secret": ""})
	p.shows("Format: benutzer@realm!tokenname, z. B. pk95proxapps@pve!deploy")
	p.shows("Bitte den SHA-256-Fingerabdruck abrufen und bestätigen.")
	if b.count(`SELECT count(*) FROM connections`) != 0 {
		t.Error("ungültige Verbindung gespeichert")
	}

	p.set("form.name", "Homelab").set("form.url", "pve.test").set("form.token_id", "proxapps@pve!deploy").call("setTls", "verify")
	b.pve.Set("GET /version", unauthorized)
	p.call("save", step{"token_secret": "aaaa-bbbb"}).shows("Anmeldung fehlgeschlagen").forgets("aaaa-bbbb")
	if b.count(`SELECT count(*) FROM connections`) != 0 {
		t.Error("Verbindung trotz falscher Anmeldung gespeichert")
	}
	b.pve.Set("GET /version", pvetest.M{"version": "9.0.3"})
	p.call("save", step{"token_secret": "aaaa-bbbb"}).goes("/connections")
	if _, body := b.get("/connections"); !strings.Contains(body, "Verbindung gespeichert – Proxmox VE 9.0.3, Nodes: pve1, pve2.") {
		t.Error("keine Bestätigung")
	}
	conn, err := b.store.Connection(t.Context(), 1)
	if err != nil || conn.URL != "https://pve.test:8006" || conn.TLSMode != "verify" {
		t.Fatalf("%+v %v", conn, err)
	}
	if strings.Contains(b.log.String(), "aaaa-bbbb") {
		t.Error("das Geheimnis steht im Log")
	}
}

func TestAcceptingACertificate(t *testing.T) {
	b := member(t)
	p := b.open("/connections/new", "connection-form").set("form.name", "Homelab").set("form.url", "pve.test").set("form.token_id", "proxapps@pve!deploy")
	p.call("fetchFingerprint").holds("fetched", pvetest.Fingerprint).holds("form.url", "https://pve.test:8006").shows(pvetest.Fingerprint)
	p.call("discard").holds("fetched", "")
	p.call("fetchFingerprint").call("accept").holds("fingerprint", pvetest.Fingerprint).holds("fetched", "")
	p.call("save", step{"token_secret": "aaaa-bbbb"}).goes("/connections")
	if res := p.send(step{"fingerprint": "selbst gesetzt"}); res.status == http.StatusOK {
		t.Error("der Fingerabdruck lässt sich von außen setzen")
	}
}

func TestEditingAConnection(t *testing.T) {
	b := member(t)
	conn := b.connection()
	b.exec(`UPDATE connections SET tls_mode = 'verify'`)
	path := fmt.Sprintf("/connections/%d/edit", conn.ID)
	secret := func() string {
		t.Helper()
		c, err := b.store.Connection(t.Context(), conn.ID)
		if err != nil {
			t.Fatal(err)
		}
		s, err := b.store.ConnectionSecret(c)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	p := b.open(path, "connection-form").forgets(pvetest.TokenSecret)
	p.set("form.name", "Neu").set("form.url", "pve.test").call("save", step{"token_secret": ""}).goes("/connections") // the same address in other words
	if secret() != pvetest.TokenSecret {
		t.Error("das Geheimnis ist weg")
	}
	p = b.open(path, "connection-form").holds("form.name", "Neu").set("form.url", "https://other.test:8006")
	p.call("save", step{"token_secret": ""}).shows("Die Adresse hat sich geändert – bitte das Token-Secret erneut eingeben.")
	if slices.ContainsFunc(b.pve.Calls(""), func(r pvetest.Request) bool { return r.Host == "other.test:8006" }) {
		t.Error("das Geheimnis ging an die neue Adresse")
	}
	if c, err := b.store.Connection(t.Context(), conn.ID); err != nil || c.URL != "https://pve.test:8006" || secret() != pvetest.TokenSecret {
		t.Error("die Ablehnung hat etwas geändert:", err)
	}
	if res, _ := b.get("/connections/99/edit"); res.StatusCode != 404 {
		t.Errorf("unbekannte Verbindung: %d", res.StatusCode)
	}
}

// ---- settings ----------------------------------------------------------------------------------

func TestSettingsPage(t *testing.T) {
	b := member(t)
	pvetest.Profile(t, b.store, func(p *store.Profile) { p.Name, p.VMIDPattern = "Server-VLAN", "{vlan}{o4:03}" })
	p := b.open("/settings", "settings").shows("Allgemein", "Server-VLAN", "{vlan}{o4:03}").shows("Deployer-Schlüssel").has("ssh-ed25519").lacks("@js(", "PRIVATE KEY")

	p.set("form.vmid_min", "50").set("form.vmid_max", "10").set("form.timezone", "Mars/Olympus").set("form.authorized_keys", "ssh-ed25519 AAAAC3Nza user@host\nkein schlüssel").call("save")
	p.shows("Mindestens 100.").shows("Unbekannte Zeitzone.")

	p.set("form.vmid_min", "200").set("form.vmid_max", "299").set("form.timezone", "UTC").set("form.default_tags", "Prod; DNS!").set("form.apt_upgrade", false).
		set("form.authorized_keys", "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5 user@host").call("save").notice("success", "Einstellungen gespeichert.").holds("form.default_tags", "prod; dns")
	for name, want := range map[string]string{"vmid_min": "200", "vmid_max": "299", "timezone": "UTC", "default_tags": "prod; dns", "apt_upgrade": "false"} {
		if got := b.setting(name); got != want {
			t.Errorf("%s = %s statt %s", name, got, want)
		}
	}

	key := func() string { return string(sshKey.Find([]byte(p.html))) }
	before := key()
	if p.call("regenerateKey").notice("success", ""); before == "" || key() == before {
		t.Error("kein neuer Schlüssel")
	}
	p.call("deleteProfile", 1).notice("success", "Netzwerkprofil gelöscht.").hides("Server-VLAN")
	p.call("deleteProfile", 1).notice("success", "Netzwerkprofil gelöscht.") // another tab was faster
}

func TestNetworkProfiles(t *testing.T) {
	b := member(t)
	p := b.open("/settings/profiles/new", "profile-form").shows("Neues Netzwerkprofil")
	for name, v := range map[string]string{"bridge": "vmbr 0", "vlan": "5000", "cidr": "198.51.100.0/24", "gateway": "203.0.113.1", "pool_start": "198.51.100.90", "pool_end": "198.51.100.10", "dns": "192.0.2.1 kein", "vmid_pattern": "{foo}"} {
		p.set("form."+name, v)
	}
	p.call("save").shows("Liegt nicht im Netz 198.51.100.0/24.").shows("Das Ende muss nach dem Anfang liegen.")
	if b.count(`SELECT count(*) FROM network_profiles`) != 0 {
		t.Error("ungültiges Profil gespeichert")
	}

	p = b.open("/settings/profiles/new", "profile-form")
	p.set("form.name", "Server").set("form.cidr", "198.51.100.7/24").set("form.vlan", "250").set("form.vmid_pattern", "{vlan}{o4:03}").shows("VMID 250001")
	p.call("save").goes("/settings")
	made, err := b.store.Profile(t.Context(), 1)
	if err != nil || made.CIDR != "198.51.100.0/24" || !made.Default || made.VLAN != 250 {
		t.Errorf("%+v %v", made, err)
	}
	b.open("/settings/profiles/1/edit", "profile-form").holds("form.cidr", "198.51.100.0/24").holds("form.vlan", "250").holds("form.is_default", true)
}

// ---- all of them -------------------------------------------------------------------------------

func TestEveryPageIsComplete(t *testing.T) {
	b := member(t)
	conn := b.connection()
	pvetest.Profile(t, b.store, nil)
	b.finished(conn.ID, 2053, nil)
	for path, title := range map[string]string{"/": "Dashboard", "/apps": "App-Katalog", "/apps/adguard-home": "AdGuard Home ausrollen", "/deployments": "Deployments", page(1): "adguard · Deployment #1",
		"/updates": "Updates", "/connections": "Proxmox-Verbindungen", "/connections/new": "Neue Verbindung", "/connections/1/edit": "Verbindung bearbeiten", "/settings": "Einstellungen",
		"/settings/profiles/new": "Neues Netzwerkprofil", "/settings/profiles/1/edit": "Netzwerkprofil bearbeiten", "/profile": "Passwort und Passkeys"} {
		res, body := b.get(path)
		if res.StatusCode != 200 || !strings.Contains(body, "<title>PK95 ProxApps - "+title) || !strings.Contains(body, `lang="de"`) {
			got, _, _ := strings.Cut(body[strings.Index(body, "<title>")+7:], "<")
			t.Errorf("%s: %d, Titel %q", path, res.StatusCode, got)
		}
		for _, no := range []string{"<nil>", "%!", "@js(", pvetest.TokenSecret, pvetest.AppPassword, pvetest.RootPassword} {
			if strings.Contains(body, no) {
				t.Errorf("%s enthält %q", path, no)
			}
		}
	}
}
