package web

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"pk95proxapps/internal/proxmox"
	"pk95proxapps/internal/pvetest"
)

// The way from 1.7 to 2.0 and back, with both programs on the same data. PK95_UPGRADE is a command that runs
// them: "old" and "new" start that version, "php …" runs tools/upgrade/old.php in 1.7 and prints JSON, "file …"
// prints the mode and owner of a file in the storage volume and "sum …" its checksum. tools/upgrade/docker.sh
// does it with the images, tools/upgrade/local.sh without Docker. Both versions talk to the same made-up Proxmox.
type crossing struct {
	*browser
	command string
	docker  bool

	ids map[string]int64 // deployments by host name

	gate     sync.Mutex
	held     map[int64]chan struct{} // containers whose calls wait
	waiting  map[int64]int
	stranger string // a call without the right token
}

const tokenOfTest = "beispiel-secret-äöü"

// proxmox is the made-up cluster behind a real certificate on this machine.
func (x *crossing) proxmox() *httptest.Server {
	x.held, x.waiting = map[int64]chan struct{}{}, map[int64]int{}
	container := regexp.MustCompile(`/lxc/(\d+)`)
	ts := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var vmid int64
		if m := container.FindStringSubmatch(r.URL.Path); m != nil {
			fmt.Sscan(m[1], &vmid)
		}
		x.gate.Lock()
		if got := r.Header.Get("Authorization"); got != "PVEAPIToken=proxapps@pve!deploy="+tokenOfTest {
			x.stranger = r.Method + " " + r.URL.Path
		}
		wait := x.held[vmid]
		if wait != nil {
			x.waiting[vmid]++
		}
		x.gate.Unlock()
		if wait != nil {
			select {
			case <-wait:
			case <-r.Context().Done():
				return
			}
		}
		r.URL.Scheme, r.URL.Host = "https", "pve.test"
		res, err := x.pve.RoundTrip(r)
		if err != nil {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		defer res.Body.Close()
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(res.StatusCode)
		_, _ = io.Copy(w, res.Body)
	}))
	x.t.Cleanup(ts.Close)
	return ts
}

func (x *crossing) hold(hosts ...string) {
	x.gate.Lock()
	defer x.gate.Unlock()
	for _, h := range hosts {
		x.held[x.vmid(h)] = make(chan struct{})
	}
}

func (x *crossing) release() {
	x.gate.Lock()
	defer x.gate.Unlock()
	for id, wait := range x.held {
		close(wait)
		delete(x.held, id)
	}
}

// stuck waits until the workers hang in the containers.
func (x *crossing) stuck(hosts ...string) {
	x.t.Helper()
	x.until("die Aufträge laufen nicht an", func() bool {
		x.gate.Lock()
		defer x.gate.Unlock()
		for _, h := range hosts {
			if x.waiting[x.vmid(h)] == 0 {
				return false
			}
		}
		return true
	})
}

func (x *crossing) until(problem string, ok func() bool) {
	x.t.Helper()
	for range 120 {
		if ok() {
			return
		}
		time.Sleep(500 * time.Millisecond)
	}
	x.t.Error(problem)
}

// vmid of a seeded deployment: 2000 and the last number of its address.
func (x *crossing) vmid(host string) int64 {
	return map[string]int64{"adguard": 2053, "weg-a": 2061, "weg-b": 2062, "weg-c": 2063, "weg-d": 2064, "weg-e": 2065, "weg-f": 2066}[host]
}

func (x *crossing) run(args ...string) string {
	x.t.Helper()
	cmd := exec.Command("sh", append([]string{x.command}, args...)...)
	cmd.Stderr = os.Stderr
	out, err := cmd.Output()
	if err != nil {
		x.t.Fatalf("%v: %v\n%s", args[0], err, out)
	}
	return strings.TrimSpace(string(out))
}

func (x *crossing) php(out any, args ...string) {
	x.t.Helper()
	text := x.run(append([]string{"php"}, args...)...)
	if err := json.Unmarshal([]byte(text[strings.LastIndex(text, "\n")+1:]), out); err != nil {
		x.t.Fatalf("%v: %v\n%s", args[0], err, text)
	}
}

func (x *crossing) dump() step {
	x.t.Helper()
	out := step{}
	x.php(&out, "dump")
	return out
}

// start changes the version that runs and waits until it answers.
func (x *crossing) start(which string) {
	x.t.Helper()
	x.t.Log("== ", which)
	x.run(which)
	for range 90 {
		if res, err := http.Get(x.base + "/up"); err == nil {
			res.Body.Close()
			if res.StatusCode == http.StatusOK {
				return
			}
		}
		time.Sleep(time.Second)
	}
	x.t.Fatal(which, "antwortet nicht")
}

// remembered is a browser that was closed: only the cookie of "Angemeldet bleiben" is left.
func (x *crossing) remembered(name, value string) {
	x.clean()
	at, _ := url.Parse(x.base)
	x.http.Jar.SetCookies(at, []*http.Cookie{{Name: name, Value: value, Path: "/"}})
}

func (x *crossing) remember(name string) string {
	x.t.Helper()
	value := x.cookie(name)
	if value == "" {
		x.t.Fatal("kein Cookie", name)
	}
	return value
}

func (x *crossing) passkey(d *device, who string) {
	x.t.Helper()
	x.clean()
	if code, out := x.json("POST", "/passkeys/login", step{"credential": d.get(x.options("/passkeys/login/options"))}); code != 200 || !x.signedIn() {
		x.t.Errorf("Anmeldung mit dem Passkey %s: %d %v", who, code, out)
	}
}

var endpointOfPage = regexp.MustCompile(`data-update-uri="(?:https?://[^/"]+)?([^"]+)"`)

func (x *crossing) endpoint() string {
	x.t.Helper()
	_, page := x.get("/settings")
	m := endpointOfPage.FindStringSubmatch(page)
	if m == nil {
		x.t.Fatal("die Seite nennt ihre Adresse nicht")
	}
	return m[1]
}

// stale is a page that stayed open while the version changed: its next request must ask to reload.
func (x *crossing) stale(address string) {
	x.t.Helper()
	r, err := http.NewRequest("POST", x.base+address, strings.NewReader(`{"_token":"alt","components":[{"snapshot":"{}","updates":{},"calls":[]}]}`))
	if err == nil {
		r.Header.Set("X-Livewire", "1")
		r.Header.Set("Content-Type", "application/json")
	}
	if res, _ := x.do(r, err); res.StatusCode != 419 {
		x.t.Errorf("eine noch offene Seite bekommt %d statt 419", res.StatusCode)
	}
}

// tour opens every page there is and looks for the data of the old version.
func (x *crossing) tour() {
	x.t.Helper()
	pages := []string{"/", "/apps", "/apps/adguard-home", "/deployments", "/updates", "/connections", "/connections/new", "/connections/1/edit",
		"/connections/2/edit", "/settings", "/settings/profiles/new", "/settings/profiles/1/edit", "/settings/profiles/2/edit", "/profile"}
	for _, id := range x.ids {
		pages = append(pages, page(id))
	}
	for _, path := range pages {
		if res, _ := x.get(path); res.StatusCode != 200 {
			x.t.Errorf("%s: %d", path, res.StatusCode)
		}
	}
	for path, texts := range map[string][]string{
		"/connections":          {"Prüfstand", "Zweites „Haus“"},
		"/settings":             {"Gäste (VLAN 20)"},
		page(x.ids["kaputt"]):   {"Funktionsprüfung fehlgeschlagen: „http://192.0.2.71/“ antwortet nicht."},
		page(x.ids["entfernt"]): {"Entfernt"},
	} {
		_, body := x.get(path)
		text := visible(body)
		for _, want := range texts {
			if !strings.Contains(text, want) {
				x.t.Errorf("%s ohne %q", path, want)
			}
		}
	}
	x.t.Log(len(pages), "Seiten geöffnet")
}

func rows(dump step, table string) (out []step) {
	list, _ := dump[table].([]any)
	for _, r := range list {
		out = append(out, r.(step))
	}
	return out
}

func row(t *testing.T, dump step, table, field string, value any) step {
	t.Helper()
	for _, r := range rows(dump, table) {
		if fmt.Sprint(r[field]) == fmt.Sprint(value) {
			return r
		}
	}
	t.Errorf("%s: %s %v fehlt", table, field, value)
	return step{}
}

// kept compares what 1.7 read before with what it reads now; names in but may have changed.
func kept(t *testing.T, what string, before, after step, but ...string) {
	t.Helper()
	for field, old := range before {
		was, _ := json.Marshal(old)
		is, _ := json.Marshal(after[field])
		if string(was) != string(is) && !slices.Contains(but, field) {
			t.Errorf("%s, %s: vorher %s, jetzt %s", what, field, was, is)
		}
	}
}

// deployment as the API of 2.0 gives it.
func (x *crossing) shown(host string) step {
	x.t.Helper()
	return x.wants(200, "GET", fmt.Sprint("/api/deployments/", x.ids[host]), nil)
}

func (x *crossing) removed(host string) {
	x.t.Helper()
	want := fmt.Sprint("DELETE /nodes/pve1/lxc/", x.vmid(host))
	x.until(host+" wurde nicht in Proxmox gelöscht", func() bool { return len(x.pve.Calls(want)) == 1 })
}

func TestUpgradeAndBack(t *testing.T) {
	command := os.Getenv("PK95_UPGRADE")
	if command == "" {
		t.Skip("braucht PK95 ProxApps 1.7, siehe tools/upgrade")
	}
	x := &crossing{browser: &browser{t: t, base: os.Getenv("PK95_UPGRADE_URL"), pve: pvetest.New()}, command: command, docker: os.Getenv("PK95_UPGRADE_DOCKER") != ""}
	x.clean()
	pve := x.proxmox()
	t.Cleanup(func() { x.release(); x.run("stop") })
	certificate, err := proxmox.Inspect(t.Context(), pve.URL)
	if err != nil {
		t.Fatal(err)
	}
	const name, first, second = "beispiel", "beispiel-passwort-1", "beispiel-passwort-2"
	laptop, phone := newDevice(t), newDevice(t)
	add := func(d *device, label string) {
		t.Helper()
		x.wants(204, "POST", "/profile/confirm", step{"password": first})
		if code, out := x.json("POST", "/user/passkeys", step{"name": label, "credential": d.create(x.options("/user/passkeys/options"))}); code >= 300 {
			t.Fatalf("Passkey %s: %d %v", label, code, out)
		}
	}

	// ---- 1.7: somebody has used it for a while
	x.start("old")
	var seeded struct {
		Cookie string
		IDs    map[string]int64
	}
	x.php(&seeded, "seed", pve.URL, certificate.Fingerprint, certificate.Pin, tokenOfTest)
	x.ids = seeded.IDs
	for i, host := range []string{"adguard", "weg-a", "weg-b", "weg-c", "weg-d", "weg-e", "weg-f"} {
		id, at := x.ids[host], fmt.Sprint("/nodes/pve1/lxc/", x.vmid(host))
		marks := []step{{"tags": fmt.Sprintf("lab;pk95proxapps;pk95proxapps-d%d", id)}, {"tags": fmt.Sprintf("proxapps;proxapps-d%d", id)},
			{"tags": "pk95proxapps", "description": fmt.Sprintf("AdGuard Home%%0ADeployment #%d", id)}}[i%3] // of 1.3, before that, and without tag
		marks["hostname"], marks["net0"] = host, fmt.Sprintf("name=eth0,bridge=vmbr0,ip=192.0.2.%d/24,gw=192.0.2.1", x.vmid(host)-2000)
		x.pve.Set("GET "+at+"/config", marks)
		x.pve.Set("GET "+at+"/status/current", step{"status": "stopped"})
		x.pve.Task("DELETE "+at, fmt.Sprintf("UPID:pve1:0001:0:0:vzdestroy:%d:proxapps@pve!deploy:", x.vmid(host)), "OK", "Beispielzeile")
		for _, action := range []string{"reboot", "start"} {
			x.pve.Task("POST "+at+"/status/"+action, fmt.Sprintf("UPID:pve1:0002:0:0:vz%s:%d:proxapps@pve!deploy:", action, x.vmid(host)), "OK")
		}
	}
	x.login(name, first, "remember")
	remember := x.remember(seeded.Cookie)
	add(laptop, "Laptop")
	x.passkey(laptop, "Laptop in 1.7")
	x.tour()
	x.run("php", "action", fmt.Sprint(x.ids["adguard"]), "reboot")
	open := x.endpoint()
	before := x.dump()
	if v := before["versions"].([]any)[0]; v != "9.0.3" {
		t.Fatal("1.7 erreicht den Proxmox des Tests nicht:", v)
	}
	// two removals hang in Proxmox and the third waits for its turn
	x.hold("weg-a", "weg-b")
	x.run("php", "remove", fmt.Sprint(x.ids["weg-a"]), fmt.Sprint(x.ids["weg-b"]), fmt.Sprint(x.ids["weg-c"]))
	x.stuck("weg-a", "weg-b")

	// ---- 2.0 takes over
	x.start("new")
	x.release()
	x.remembered(seeded.Cookie, remember)
	if !x.signedIn() {
		t.Fatal("„Angemeldet bleiben“ von 1.7 gilt nicht mehr")
	}
	x.stale(open)
	x.prefix = strings.TrimSuffix(x.endpoint(), "/update")
	x.removed("weg-c")
	for _, host := range []string{"weg-a", "weg-b"} {
		if d := x.shown(host); d["status"] != "success" || !strings.Contains(fmt.Sprint(d), "neu gestartet") {
			t.Errorf("das unterbrochene Entfernen von %s: %v", host, d["status"])
		}
	}
	if d := x.shown("laeuft"); d["status"] != "failed" || d["error"] != "Abgebrochen: ProxApps wurde während des Ausrollens neu gestartet." {
		t.Error("das unterbrochene Ausrollen:", d["status"], d["error"])
	}
	if d := x.shown("wartet"); d["status"] != "queued" {
		t.Error("das eingeplante Ausrollen:", d["status"])
	}
	x.tour()
	x.passkey(laptop, "Laptop in 2.0")
	if got := x.wants(200, "GET", fmt.Sprintf("/api/deployments/%d/secrets", x.ids["adguard"]), nil); got["root_password"] != "root-adguard-äöü" || got["password"] != `geheim/\"53` {
		t.Error("die Passwörter von 1.7 in 2.0:", len(fmt.Sprint(got)), "Zeichen")
	}
	copied := x.run("sum", "database-vor-2.0.sqlite")
	if x.docker {
		for file, want := range map[string]string{"app/private/app.key": "600 82", "database.sqlite": "640 82", "database-vor-2.0.sqlite": "640 82"} {
			if got := x.run("file", file); got != want {
				t.Errorf("%s: %s statt %s", file, got, want)
			}
		}
	} else if got, _, _ := strings.Cut(x.run("file", "database-vor-2.0.sqlite"), " "); got != "640" {
		t.Error("Rechte der Kopie:", got)
	}

	// ---- and it is used
	x.remembered(seeded.Cookie, remember)
	p := x.open("/settings", "settings").holds("form.timezone", "Europe/Vienna").holds("form.default_tags", "pk95proxapps;lab").holds("form.apt_upgrade", false)
	p.set("form.vmid_min", "300").call("save").notice("success", "Einstellungen gespeichert.")
	x.wants(200, "PUT", "/api/settings", step{"keep_snapshots": 5, "auto_update_enabled": true, "auto_update_time": "05:45"})
	x.wants(204, "POST", fmt.Sprintf("/api/deployments/%d/action", x.ids["adguard"]), step{"action": "start"})
	x.wants(200, "POST", "/api/profiles", step{"name": "Neu aus 2.0 – ä", "bridge": "vmbr1", "vlan": 30, "cidr": "203.0.113.0/24", "gateway": "203.0.113.1",
		"pool_start": "203.0.113.10", "pool_end": "203.0.113.20", "is_default": true, "firewall": true})
	x.wants(200, "POST", "/api/connections", step{"name": "Neu aus 2.0", "url": pve.URL, "token_id": "proxapps@pve!deploy", "token_secret": tokenOfTest,
		"tls_mode": "pin", "fingerprint": certificate.Fingerprint})
	const form = "/api/apps/adguard-home/form"
	values := x.wants(200, "POST", form, nil)["values"].(step)
	values["connection_id"] = 1
	values = x.wants(200, "POST", form, step{"values": values, "changed": "connection_id"})["values"].(step)
	values["profile_id"] = 1
	values = x.wants(200, "POST", form, step{"values": values, "changed": "profile_id"})["values"].(step)
	values["hostname"], values["ip"], values["vmid"], values["root_password"] = "aus-2-0", "192.0.2.110", "2110", "root-aus-2.0-äöü"
	values["params"].(step)["ADMIN_PASS"] = "geheim-aus-2.0-äöü"
	made := x.wants(201, "POST", "/api/deployments", step{"app_id": "adguard-home", "values": values})
	x.ids["aus-2-0"] = int64(made["id"].(float64))
	x.until("das neue Deployment wird nicht fertig", func() bool { return x.shown("aus-2-0")["status"] == "failed" }) // the made-up Proxmox has no templates
	add(phone, "Telefon")
	if res, _ := x.post("/profile", "/profile", url.Values{"current": {first}, "password": {second}, "password2": {second}}); res.StatusCode != http.StatusFound {
		t.Error("neues Passwort:", res.StatusCode)
	}
	x.clean()
	x.login(name, second, "remember")
	if !x.signedIn() {
		t.Fatal("Anmeldung mit dem neuen Passwort in 2.0")
	}
	since := x.remember(seeded.Cookie)
	open = x.endpoint()
	x.hold("weg-d", "weg-e")
	for _, host := range []string{"weg-d", "weg-e", "weg-f"} {
		x.wants(202, "POST", fmt.Sprintf("/api/deployments/%d/remove", x.ids[host]), nil)
	}
	x.stuck("weg-d", "weg-e")

	// ---- back to 1.7
	x.start("old")
	x.release()
	x.removed("weg-f") // 1.7 runs what 2.0 has queued
	x.until("1.7 vermerkt das Entfernen nicht", func() bool { return row(t, x.dump(), "deployments", "hostname", "weg-f")["status"] == "removed" })
	after := x.dump()
	x.remembered(seeded.Cookie, since)
	if !x.signedIn() {
		t.Error("„Angemeldet bleiben“ von 2.0 gilt in 1.7 nicht")
	}
	x.stale(open)
	x.tour()
	x.passkey(laptop, "Laptop zurück in 1.7")
	x.passkey(phone, "Telefon, angelegt in 2.0, in 1.7")
	x.clean()
	if x.login(name, first); x.signedIn() {
		t.Error("das alte Passwort gilt noch")
	}
	x.clean()
	if x.login(name, second); !x.signedIn() {
		t.Error("das neue Passwort gilt in 1.7 nicht")
	}
	x.compare(before, after)
	x.run("php", "change")

	// ---- and forward again
	x.start("new")
	x.clean()
	x.login(name, second)
	if !x.signedIn() {
		t.Fatal("Anmeldung nach dem zweiten Umstieg")
	}
	x.prefix = strings.TrimSuffix(x.endpoint(), "/update")
	x.tour()
	x.open("/settings", "settings").shows("Neu aus 2.0 – ä", "Wieder aus 1.7")
	if v := x.wants(200, "GET", "/api/settings", nil); v["vmid_min"] != 300.0 || v["keep_snapshots"] != 6.0 {
		t.Error("Einstellungen nach dem zweiten Umstieg:", v["vmid_min"], v["keep_snapshots"])
	}
	for _, host := range []string{"weg-d", "weg-e"} {
		if d := x.shown(host); d["status"] != "success" {
			t.Errorf("das unterbrochene Entfernen von %s: %v", host, d["status"])
		}
	}
	x.passkey(phone, "Telefon nach dem zweiten Umstieg")
	if got := x.run("sum", "database-vor-2.0.sqlite"); got != copied {
		t.Error("die Kopie der alten Datenbank wurde verändert")
	}
	for _, c := range x.pve.Calls("DELETE") {
		if c.Path != "/nodes/pve1/lxc/2063" && c.Path != "/nodes/pve1/lxc/2066" {
			t.Error("gelöscht:", c.Path)
		}
	}
	if x.stranger != "" {
		t.Error("Aufruf ohne das gespeicherte Token:", x.stranger)
	}
}

// compare checks every record 1.7 wrote: 2.0 may only have changed what was changed on purpose.
func (x *crossing) compare(before, after step) {
	t := x.t
	t.Helper()
	settings := after["settings"].(step)
	kept(t, "Einstellungen", before["settings"].(step), settings, "vmid_min", "keep_snapshots", "auto_update_enabled", "auto_update_time", "auto_update_last_run")
	for key, want := range (step{"vmid_min": 300.0, "keep_snapshots": 5.0, "auto_update_enabled": true, "auto_update_time": "05:45"}) {
		if settings[key] != want {
			t.Errorf("Einstellung %s: %#v statt %#v", key, settings[key], want)
		}
	}
	// whatever sorts by it or shows it expects the same kind of time
	times := regexp.MustCompile(`^\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d\.000000Z$`)
	for _, table := range []string{"users", "connections", "profiles", "deployments", "runs", "logs"} {
		for _, r := range rows(after, table) {
			for _, field := range []string{"created_at", "updated_at", "finished_at", "started_at", "updates_checked_at"} {
				if v, ok := r[field].(string); ok && !times.MatchString(v) {
					t.Errorf("%s %v, %s: %q", table, r["id"], field, v)
				}
			}
		}
	}

	kept(t, "Konto", rows(before, "users")[0], rows(after, "users")[0], "password", "remember_token", "updated_at")
	for _, r := range rows(before, "connections") {
		kept(t, fmt.Sprint("Verbindung ", r["name"]), r, row(t, after, "connections", "id", r["id"]))
	}
	if c := row(t, after, "connections", "name", "Neu aus 2.0"); c["token_secret"] != tokenOfTest || c["tls_mode"] != "pin" || c["pin"] != rows(before, "connections")[0]["pin"] {
		t.Error("die Verbindung aus 2.0 in 1.7:", c["tls_mode"], c["pin"])
	}
	for _, r := range rows(before, "profiles") {
		var but []string
		if r["is_default"] == true { // the new one took over
			but = []string{"is_default", "updated_at"}
		}
		kept(t, fmt.Sprint("Profil ", r["name"]), r, row(t, after, "profiles", "id", r["id"]), but...)
	}
	if p := row(t, after, "profiles", "name", "Neu aus 2.0 – ä"); p["vlan"] != 30.0 || p["is_default"] != true || p["firewall"] != true || p["pool_end"] != "203.0.113.20" {
		t.Error("das Profil aus 2.0 in 1.7:", p)
	}

	for _, r := range rows(before, "deployments") {
		now, host := row(t, after, "deployments", "id", r["id"]), r["hostname"].(string)
		switch {
		case host == "laeuft":
			kept(t, host, r, now, "status", "error", "finished_at", "updated_at")
			if now["status"] != "failed" || now["error"] == nil || now["finished_at"] == nil {
				t.Error("das unterbrochene Ausrollen in 1.7:", now["status"], now["error"])
			}
		case strings.HasPrefix(host, "weg-"):
			kept(t, host, r, now, "status", "step", "result", "updated_at")
			result := now["result"].(step)
			want := map[string]string{"weg-c": "removed", "weg-f": "removed", "weg-d": "removing", "weg-e": "removing"}[host]
			if want == "" {
				want = "success"
			}
			if now["status"] != want || result["container_removed"] != (map[bool]any{true: true})[want == "removed"] || result["url"] != r["result"].(step)["url"] {
				t.Errorf("%s in 1.7: %v %v", host, now["status"], result)
			}
		default:
			kept(t, host, r, now)
		}
	}
	d := row(t, after, "deployments", "hostname", "aus-2-0")
	was := rows(before, "deployments")[0]
	secrets, _ := d["secrets"].(step)
	if d["status"] != "failed" || d["vmid"] != 2110.0 || secrets["root_password"] != "root-aus-2.0-äöü" || secrets["params"].(step)["ADMIN_PASS"] != "geheim-aus-2.0-äöü" {
		t.Error("das Deployment aus 2.0 in 1.7:", d["status"], d["vmid"], d["error"])
	}
	for field := range was["spec"].(step) {
		if _, ok := d["spec"].(step)[field]; !ok {
			t.Errorf("dem Deployment aus 2.0 fehlt %s", field)
		}
	}

	for _, r := range rows(before, "runs") {
		now := row(t, after, "runs", "id", r["id"])
		if r["status"] != "running" {
			kept(t, fmt.Sprint("Update ", r["status"]), r, now)
			continue
		}
		kept(t, "unterbrochenes Update", r, now, "status", "error", "finished_at", "updated_at")
		if now["status"] != "failed" || !strings.Contains(fmt.Sprint(now["error"]), "pk95proxapps_upd_4 steht für einen Rollback bereit") {
			t.Error("das unterbrochene Update in 1.7:", now["status"], now["error"])
		}
	}
	for _, r := range rows(before, "logs") {
		kept(t, "Protokoll", r, row(t, after, "logs", "id", r["id"]))
	}
	for _, r := range rows(before, "failed_jobs") {
		kept(t, "gescheiterter Auftrag", r, row(t, after, "failed_jobs", "id", r["id"]))
	}
	for _, r := range rows(before, "jobs") { // both planned for tomorrow
		kept(t, "eingeplanter Auftrag", r, row(t, after, "jobs", "id", r["id"]))
	}
	if len(rows(before, "jobs")) != 2 {
		t.Error("eingeplante Aufträge vor dem Umstieg:", before["jobs"])
	}
	if was, is := fmt.Sprint(before["migrations"]), fmt.Sprint(after["migrations"]); was != is {
		t.Errorf("Migrationen: %s statt %s", is, was)
	}
	old := rows(before, "passkeys")[0]
	now := row(t, after, "passkeys", "id", old["id"])
	kept(t, "Passkey", old, now, "credential", "last_used_at", "updated_at")
	credential := old["credential"].(step)
	kept(t, "Passkey", credential, now["credential"].(step), "counter")
	if fresh, _ := row(t, after, "passkeys", "name", "Telefon")["credential"].(step); len(fresh) < len(credential)-1 {
		t.Errorf("ein Passkey aus 2.0 hat andere Felder: %v", len(fresh))
	}
}
