package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"pk95proxapps/internal/catalog"
	"pk95proxapps/internal/config"
	"pk95proxapps/internal/doc"
	"pk95proxapps/internal/engine"
	"pk95proxapps/internal/jobs"
	"pk95proxapps/internal/proxmox"
	"pk95proxapps/internal/pvetest"
	"pk95proxapps/internal/store"
)

var ctx = context.Background()

const token = "core-token-0123456789-abcdefghijklmnopqrstuvwxyz"

var secretValues = []string{pvetest.TokenSecret, pvetest.RootPassword, pvetest.AppPassword, token, "PRIVATE KEY"}

type syncBuffer struct {
	mu sync.Mutex
	bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.Buffer.Write(p)
}
func (b *syncBuffer) String() string { b.mu.Lock(); defer b.mu.Unlock(); return b.Buffer.String() }

type env struct {
	*API
	t    *testing.T
	pve  *pvetest.Cluster
	conn *store.Connection
	log  *syncBuffer
	web  http.Handler
}

// setup is an instance under PK95 Core with the cluster of pvetest.
func setup(t *testing.T) *env {
	t.Helper()
	s, buf := pvetest.Store(t), &syncBuffer{}
	log := slog.New(slog.NewTextHandler(buf, nil))
	e := engine.New(s, jobs.New(s, log), catalog.New(os.DirFS("../../catalog"), false), &config.Config{Version: "2.3.4", Core: true, CoreToken: token,
		SSHKey: filepath.Join(t.TempDir(), "ssh", "id_ed25519"), DeployBudget: time.Hour}, log)
	v := &env{API: New(e), t: t, pve: pvetest.New(), log: buf, conn: pvetest.Connection(t, s)}
	v.web = v.Core()
	e.Transport = v.pve
	e.Ping = func(context.Context, string) bool { return false }
	e.Inspect = func(_ context.Context, url string) (proxmox.Certificate, error) {
		address, err := proxmox.NormalizeURL(url)
		return proxmox.Certificate{URL: address, Fingerprint: pvetest.Fingerprint, Pin: v.conn.Pin}, err
	}
	t.Cleanup(func() {
		e.Wait()
		v.noSecrets("log", buf.String())
	})
	return v
}

func (v *env) noSecrets(where, text string) {
	v.t.Helper()
	for _, s := range secretValues {
		if strings.Contains(text, s) {
			v.t.Errorf("Geheimnis in %s: %s", where, text)
		}
	}
}

func (v *env) raw(method, path, body, bearer string) *httptest.ResponseRecorder {
	v.t.Helper()
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	if bearer != "" {
		r.Header.Set("Authorization", "Bearer "+bearer)
	}
	w := httptest.NewRecorder()
	v.web.ServeHTTP(w, r)
	return w
}

// call asks with the token, checks the status and that no list is null and no secret is in the answer.
func (v *env) call(method, path string, body any, status int) doc.Doc {
	v.t.Helper()
	sent := ""
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			v.t.Fatal(err)
		}
		sent = string(raw)
	}
	w := v.raw(method, path, sent, token)
	text := w.Body.String()
	if w.Code != status {
		v.t.Fatalf("%s %s: %d statt %d: %s", method, path, w.Code, status, text)
	}
	if !strings.HasSuffix(path, "/secrets") {
		v.noSecrets(method+" "+path, text)
	}
	if text == "" {
		return nil
	}
	if ct := w.Header().Get("Content-Type"); ct != "application/json" {
		v.t.Errorf("%s %s: Content-Type %s", method, path, ct)
	}
	out, err := doc.Parse([]byte(text))
	if err != nil {
		v.t.Fatalf("%s %s: %v: %s", method, path, err, text)
	}
	if status >= 400 && out.Str("error") == "" {
		v.t.Errorf("%s %s: kein error: %s", method, path, text)
	}
	v.lists(path, map[string]any(out))
	return out
}

var listNames = strings.Fields(`apps errors tags parameters nodes rootdir vztmpl bridges local downloadable connections profiles ports items
	running live lines steps remove_steps update_runs deploy remove update`)

// lists complains about a list that is null.
func (v *env) lists(path string, x any) {
	v.t.Helper()
	switch x := x.(type) {
	case map[string]any:
		for k, e := range x {
			if e == nil && slices.Contains(listNames, k) {
				v.t.Errorf("%s: %s ist null", path, k)
			}
			v.lists(path, e)
		}
	case doc.Doc:
		v.lists(path, map[string]any(x))
	case []any:
		for _, e := range x {
			v.lists(path, e)
		}
	}
}

// keys checks that exactly these names are there.
func (v *env) keys(what string, d doc.Doc, names string) {
	v.t.Helper()
	got, want := slices.Sorted(maps.Keys(d)), strings.Fields(names)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		v.t.Errorf("%s:\n hat  %v\n soll %v", what, got, want)
	}
}

func (v *env) is(what string, got, want any) {
	v.t.Helper()
	if fmt.Sprint(got) != fmt.Sprint(want) {
		v.t.Errorf("%s: %v statt %v", what, got, want)
	}
}

func list(d doc.Doc, name string) []doc.Doc {
	var out []doc.Doc
	items, _ := d[name].([]any)
	for _, x := range items {
		switch x := x.(type) {
		case map[string]any:
			out = append(out, x)
		case doc.Doc:
			out = append(out, x)
		}
	}
	return out
}

func (v *env) deployment(vmid int, f store.Fields) *store.Deployment {
	v.t.Helper()
	return pvetest.Deployment(v.t, v.Store, v.conn.ID, vmid, f)
}

func (v *env) reload(d *store.Deployment) *store.Deployment {
	v.t.Helper()
	d, err := v.Store.Deployment(ctx, d.ID)
	if err != nil {
		v.t.Fatal(err)
	}
	return d
}

func (v *env) queued(kind string) int {
	v.t.Helper()
	waiting, _, err := v.Jobs.All(ctx)
	if err != nil {
		v.t.Fatal(err)
	}
	n := 0
	for _, j := range waiting {
		if j.Kind == kind {
			n++
		}
	}
	return n
}

func at(d *store.Deployment, rest string) string {
	return fmt.Sprintf("/api/deployments/%d%s", d.ID, rest)
}

const (
	appKeys        = "id name summary category version website tags has_icon resources deployed template"
	connectionKeys = "id name url token_id has_secret tls_mode fingerprint pool deployments active_deployments"
	profileKeys    = "id name bridge vlan cidr prefix gateway dns searchdomain pool_start pool_end vmid_pattern firewall is_default"
	deploymentKeys = `id app_id app_name has_icon connection node vmid hostname net_mode ip status step error cancel_requested active managed app_version
		latest_version app_update os_updates has_updates updates_checked_at update_check_error created_at finished_at`
	runKeys = `id deployment_id status status_label trigger step step_label snapshot snapshot_exists from_version to_version os_packages error active
		created_at started_at finished_at`
	settingsKeys = `vmid_min vmid_max vmid_pattern timezone default_tags apt_upgrade destroy_on_failure authorized_keys auto_update_enabled
		auto_update_time snapshot_before_update auto_rollback keep_snapshots`
	valueKeys = `connection_id node hostname vmid cores memory swap disk rootfs_storage template_storage template profile_id net_mode ip prefix gateway
		bridge vlan dns searchdomain firewall unprivileged nesting onboot tags ssh_keys apt_upgrade destroy_on_failure subdomain proxy params`
)

// ---- protocol --------------------------------------------------------------------------------

func TestNothingOfCoreExistsWithoutCoreMode(t *testing.T) {
	v := setup(t)
	v.Config.Core = false
	for _, path := range []string{"/core/health", "/core/manifest", "/api/summary"} {
		if w := v.raw("GET", path, "", token); w.Code != 404 {
			t.Errorf("%s: %d", path, w.Code)
		}
	}
	if w := v.raw("GET", "/api/summary", "", token); !strings.Contains(w.Body.String(), "Diese Instanz läuft nicht unter PK95 Core") {
		t.Error(w.Body.String())
	}
}

func TestCoreModeNeedsTheToken(t *testing.T) {
	v := setup(t)
	if w := v.raw("GET", "/core/health", "", ""); w.Code != 200 || strings.TrimSpace(w.Body.String()) != `{"ok":true}` {
		t.Error(w.Code, w.Body.String())
	}
	for _, call := range []string{"GET /core/manifest", "POST /core/backup/prepare", "GET /api/summary", "POST /api/deployments", "GET /api/nope",
		"GET /api/apps/adguard-home/icon"} {
		method, path, _ := strings.Cut(call, " ")
		for _, bearer := range []string{"", "falsch-falsch-falsch-falsch-falsch-falsch", token + "x"} {
			if w := v.raw(method, path, "", bearer); w.Code != 401 || !strings.Contains(w.Body.String(), "Ungültiger Service-Token") {
				t.Errorf("%s mit %q: %d %s", call, bearer, w.Code, w.Body.String())
			}
		}
	}
	v.Config.CoreToken = "" // too short: nobody gets in, not even without one
	for _, bearer := range []string{"", token} {
		if w := v.raw("GET", "/api/summary", "", bearer); w.Code != 401 {
			t.Error("ohne Token offen:", w.Code)
		}
	}
	r := httptest.NewRequest("GET", "/api/summary", nil)
	r.Header.Set("Authorization", "Bearer ")
	w := httptest.NewRecorder()
	if v.web.ServeHTTP(w, r); w.Code != 401 {
		t.Error("leerer Token:", w.Code)
	}
}

func TestManifestAndBackup(t *testing.T) {
	v := setup(t)
	m := v.call("GET", "/core/manifest", nil, 200)
	v.keys("Manifest", m, "id name version protocol icon menu capabilities events")
	v.is("id", m.Str("id"), "proxapps")
	v.is("name", m.Str("name"), "PK95 ProxApps")
	v.is("version", m.Str("version"), "2.3.4")
	v.is("protocol", m.Int("protocol"), 1)
	var keys []string
	for _, x := range list(m, "menu") {
		keys = append(keys, x.Str("key"))
	}
	v.is("menu", keys, "[dashboard apps deployments updates connections settings]")
	if w := v.raw("POST", "/core/backup/prepare", "", token); w.Code != 204 || w.Body.Len() != 0 {
		t.Error(w.Code, w.Body.String())
	}
}

func TestUnknownAndUnreadable(t *testing.T) {
	v := setup(t)
	for _, call := range []string{"GET /api/nope", "GET /core/nope", "POST /api/bridge/connections", "GET /api/deployments/99", "GET /api/deployments/abc",
		"GET /api/deployments/99/logs", "GET /api/deployments/99/status", "GET /api/deployments/99/secrets", "POST /api/deployments/99/cancel",
		"POST /api/deployments/99/remove", "DELETE /api/deployments/99", "POST /api/deployments/99/check", "POST /api/deployments/abc/check",
		"POST /api/deployments/99/update", "POST /api/deployments/99/rollback", "GET /api/connections/99", "PUT /api/connections/99",
		"DELETE /api/connections/99", "GET /api/connections/99/status", "GET /api/profiles/99", "PUT /api/profiles/99", "DELETE /api/profiles/99",
		"GET /api/apps/nope", "GET /api/apps/nope/icon", "POST /api/apps/nope/form", "GET /api/apps/nope/form/lists", "GET /api/apps/..%2Fconfig/icon"} {
		method, path, _ := strings.Cut(call, " ")
		v.call(method, path, nil, 404)
	}
	v.call("POST", "/api/deployments/99/action", doc.Doc{"action": "start"}, 404)
	v.call("POST", "/api/deployments", doc.Doc{"app_id": "nope"}, 404)
	if n := v.queued("CheckUpdates"); n != 0 {
		t.Error("eine unbekannte id sucht nach allen Updates")
	}

	for _, body := range []string{"{", "[1]", `"x"`, `{"token_secret":"` + pvetest.TokenSecret} {
		w := v.raw("POST", "/api/connections", body, token)
		if w.Code != 400 || !strings.Contains(w.Body.String(), "kein gültiges JSON") {
			t.Errorf("%s: %d %s", body, w.Code, w.Body.String())
		}
		v.noSecrets("Antwort", w.Body.String())
	}
	if w := v.raw("POST", "/api/connections", `{"name":"`+strings.Repeat("x", maxBody)+`"}`, token); w.Code != 400 {
		t.Error("zu groß:", w.Code)
	}
}

func TestAnInternalErrorTellsNothing(t *testing.T) {
	v := setup(t)
	v.Store.DB.Close()
	out := v.call("GET", "/api/summary", nil, 500)
	v.is("error", out.Str("error"), "Interner Fehler")
	if !strings.Contains(v.log.String(), "Anfrage fehlgeschlagen") {
		t.Error("nicht im Log")
	}
	if w := v.raw("GET", "/core/health", "", ""); w.Code != 500 {
		t.Error("health:", w.Code)
	}
}

// ---- overview and catalog --------------------------------------------------------------------

func TestSummary(t *testing.T) {
	v := setup(t)
	out := v.call("GET", "/api/summary", nil, 200)
	v.keys("Übersicht", out, "deployments connections profiles apps updates")
	v.keys("Zustände", out.Sub("deployments"), "queued running removing success failed cancelled removed")

	f := pvetest.Finished()
	f["os_updates"] = 3
	v.deployment(201, f)
	v.deployment(202, store.Fields{"status": store.Failed})
	pvetest.Profile(t, v.Store, nil)
	out = v.call("GET", "/api/summary", nil, 200)
	v.is("success", out.Sub("deployments").Int("success"), 1)
	v.is("failed", out.Sub("deployments").Int("failed"), 1)
	v.is("connections", out.Int("connections"), 1)
	v.is("profiles", out.Int("profiles"), 1)
	v.is("apps", out.Int("apps"), 12)
	v.is("updates", out.Int("updates"), 1)
}

func TestSteps(t *testing.T) {
	v := setup(t)
	out := v.call("GET", "/api/steps", nil, 200)
	v.keys("Schritte", out, "deploy remove update")
	for _, k := range []string{"deploy", "remove", "update"} {
		if len(list(out, k)) < 3 {
			t.Error(k, out[k])
		}
		for _, s := range list(out, k) {
			v.keys(k, s, "key label")
		}
	}
	v.is("erster", list(out, "deploy")[0].Str("key"), "validate")
	v.is("Name", list(out, "remove")[2].Str("label"), "Container löschen")
}

func TestApps(t *testing.T) {
	v := setup(t)
	v.deployment(201, pvetest.Finished())
	out := v.call("GET", "/api/apps", nil, 200)
	v.keys("Katalog", out, "apps errors")
	if len(list(out, "apps")) != 12 {
		t.Error(len(list(out, "apps")))
	}
	for _, x := range list(out, "apps") {
		v.keys("App", x, appKeys)
		v.keys("resources", x.Sub("resources"), "cores memory swap disk")
		want := 0
		if x.Str("id") == "adguard-home" {
			want = 1
		}
		v.is("deployed "+x.Str("id"), x.Int("deployed"), want)
		one := v.call("GET", "/api/apps/"+x.Str("id"), nil, 200)
		v.keys("App einzeln", one, appKeys+" description source hostname has_app_update proxy parameters")
		for _, p := range list(one, "parameters") {
			v.keys("Parameter", p, "key label type required help generate min_length pattern min max options")
			if p["options"] == nil {
				t.Errorf("%s: options ist null", p.Str("key"))
			}
			for _, o := range list(p, "options") {
				v.keys("Auswahl", o, "value label")
			}
		}
	}
	v.is("proxy", v.call("GET", "/api/apps/vaultwarden", nil, 200).Bool("proxy"), true)
}

func TestIcon(t *testing.T) {
	v := setup(t)
	w := v.raw("GET", "/api/apps/adguard-home/icon", "", token)
	if w.Code != 200 || !strings.Contains(w.Body.String(), "<svg") || !strings.HasPrefix(w.Header().Get("Content-Type"), "image/svg+xml") ||
		!strings.Contains(w.Header().Get("Content-Security-Policy"), "sandbox") || w.Header().Get("Cache-Control") != "public, max-age=3600" {
		t.Error(w.Code, w.Header())
	}
}

// ---- deploy form -----------------------------------------------------------------------------

func TestFormFromNewToDeployment(t *testing.T) {
	v := setup(t)
	pvetest.Profile(t, v.Store, func(p *store.Profile) { p.VMIDPattern = "{o3}{o4:03}" })
	path := "/api/apps/adguard-home/form"

	out := v.call("POST", path, nil, 200)
	v.keys("neues Formular", out, "values checks fields problem vmid_pattern nodes options")
	values := out.Sub("values")
	v.keys("values", values, valueKeys)
	v.keys("checks", out.Sub("checks"), "vmid ip")
	v.keys("options", out.Sub("options"), "rootdir vztmpl bridges templates")
	if p := values.Sub("params"); p.Has("ADMIN_PASS") || !p.Has("ADMIN_USER") {
		t.Error("params:", p)
	}

	values["connection_id"] = v.conn.ID
	out = v.call("POST", path, doc.Doc{"values": values, "changed": "connection_id"}, 200)
	values = out.Sub("values")
	v.is("node", values.Str("node"), "pve1")
	if len(list(out, "nodes")) != 2 || len(list(out.Sub("options"), "rootdir")) != 1 || out.Sub("checks").Sub("vmid").Str("msg") == "" {
		t.Error(out)
	}
	for _, n := range list(out, "nodes") {
		v.keys("Node", n, "node status maxcpu cpu maxmem mem")
	}
	for _, n := range list(out.Sub("options"), "rootdir") {
		v.keys("Storage", n, "storage type avail total")
	}
	for _, n := range list(out.Sub("options"), "bridges") {
		v.keys("Bridge", n, "iface comments cidr vlan_aware")
	}

	out = v.call("POST", path, doc.Doc{"values": values, "action": "suggest_ip"}, 200)
	v.is("ip", out.Sub("values").Str("ip"), "192.0.2.50")
	v.keys("IP-Badge", out.Sub("checks").Sub("ip"), "ok msg")
	if out.Has("nodes") || out.Has("options") {
		t.Error("nodes und options ohne neues Lesen")
	}
	values = out.Sub("values")

	// a typed password sent along never comes back
	values["root_password"] = pvetest.RootPassword
	values["params"] = values.Sub("params").With(doc.Doc{"ADMIN_PASS": pvetest.AppPassword})
	values["vmid"] = "abc"
	out = v.call("POST", path, doc.Doc{"values": values, "changed": "vmid"}, 200)
	v.is("vmid", out.Sub("values").Str("vmid"), "abc")
	v.keys("values", out.Sub("values"), valueKeys)

	// nothing was stored by all that
	if _, n, err := v.Store.Deployments(ctx, "", 1, 0); n != 0 || err != nil {
		t.Error(n, err)
	}

	values["vmid"], values["hostname"] = "2050", "kein gültiger name!"
	out = v.call("POST", "/api/deployments", doc.Doc{"app_id": "adguard-home", "values": values}, 422)
	if out.Sub("fields").Str("hostname") == "" {
		t.Error(out)
	}
	values["hostname"] = "dns-neu"
	out = v.call("POST", "/api/deployments", doc.Doc{"app_id": "adguard-home", "values": values}, 201)
	v.keys("angelegt", out, "id")
	if v.queued("RunDeployment") != 1 {
		t.Error("nicht eingeplant")
	}

	// the next form does not offer the address that has just been given away
	taken := v.reload(&store.Deployment{ID: int64(out.Int("id"))}).IP
	next := v.call("POST", path, doc.Doc{"values": values, "action": "suggest_ip"}, 200).Sub("values").Str("ip")
	if taken == "" || next == "" || next == taken {
		t.Errorf("vergeben %q, danach vorgeschlagen %q", taken, next)
	}

	copied := v.call("POST", path, doc.Doc{"from": out.Int("id")}, 200)
	v.is("cloned_from", copied.Int("cloned_from"), out.Int("id"))
	v.is("unbekannte Vorlage", v.call("POST", path, doc.Doc{"from": 999}, 200).Has("cloned_from"), false)
}

func TestFormErrorsOfParameters(t *testing.T) {
	v := setup(t)
	out := v.call("POST", "/api/deployments", doc.Doc{"app_id": "adguard-home", "values": doc.Doc{"connection_id": v.conn.ID, "node": "pve1",
		"params": doc.Doc{"WEB_PORT": "99999999"}}}, 422)
	if out.Sub("fields").Str("param_WEB_PORT") == "" || out.Str("error") == "" {
		t.Error(out)
	}
}

func TestFormWithoutProxmox(t *testing.T) {
	v := setup(t)
	v.pve.Set("*", pvetest.Answer{Err: errors.New("connection refused")})
	out := v.call("POST", "/api/apps/adguard-home/form", doc.Doc{"values": doc.Doc{"connection_id": v.conn.ID}, "changed": "connection_id"}, 200)
	if out.Str("problem") == "" {
		t.Error(out)
	}
	values := out.Sub("values").With(doc.Doc{"node": "pve1", "vmid": "2050", "hostname": "x y", "rootfs_storage": "local-lvm",
		"template_storage": "local", "net_mode": "dhcp", "bridge": "vmbr0"})
	out = v.call("POST", "/api/deployments", doc.Doc{"app_id": "adguard-home", "values": values}, 502)
	if out.Sub("fields").Str("hostname") == "" {
		t.Error("gefundene Felder fehlen:", out)
	}
}

func TestLists(t *testing.T) {
	v := setup(t)
	pvetest.Profile(t, v.Store, nil)
	out := v.call("GET", "/api/apps/adguard-home/form/lists", nil, 200)
	v.keys("Listen", out, "connections profiles public_key ports")
	v.keys("Verbindung", list(out, "connections")[0], "id name url")
	v.keys("Profil", list(out, "profiles")[0], profileKeys)
	if !strings.HasPrefix(out.Str("public_key"), "ssh-ed25519 ") {
		t.Error(out.Str("public_key"))
	}
	for _, p := range list(out, "ports") {
		v.keys("Port", p, "port proto label")
	}
	if !strings.Contains(fmt.Sprint(out["ports"]), "{WEB_PORT}") {
		t.Error("Platzhalter ersetzt:", out["ports"])
	}
}

// ---- deployments -----------------------------------------------------------------------------

func TestDeploymentLists(t *testing.T) {
	v := setup(t)
	out := v.call("GET", "/api/deployments", nil, 200)
	v.keys("leer", out, "running live history")
	v.keys("Seite", out.Sub("history"), "items page pages total")
	v.is("pages", out.Sub("history").Int("pages"), 1)

	v.deployment(201, pvetest.Finished())
	v.deployment(202, nil)
	for i := range 52 {
		v.deployment(300+i, store.Fields{"status": store.Failed, "error": "kaputt"})
	}
	out = v.call("GET", "/api/deployments", nil, 200)
	v.is("running", len(list(out, "running")), 1)
	v.is("live", len(list(out, "live")), 1)
	v.is("history", len(list(out.Sub("history"), "items")), 50)
	v.is("pages", out.Sub("history").Int("pages"), 2)
	v.is("neueste zuerst", list(out.Sub("history"), "items")[0].Int("vmid"), 351)
	for _, d := range append(list(out, "running"), append(list(out, "live"), list(out.Sub("history"), "items")...)...) {
		v.keys("Deployment", d, deploymentKeys)
		v.keys("connection", d.Sub("connection"), "id name")
	}
	for _, page := range []string{"2", "99"} {
		out = v.call("GET", "/api/deployments?page="+page, nil, 200)
		v.is("Seite "+page, len(list(out.Sub("history"), "items")), 2)
		v.is("page", out.Sub("history").Int("page"), 2)
	}

	out = v.call("GET", "/api/deployments?status=failed&page=2", nil, 200)
	v.keys("gefiltert", out, "list active")
	v.is("total", out.Sub("list").Int("total"), 52)
	v.is("active", out.Bool("active"), true)
	v.is("aktive", v.call("GET", "/api/deployments?status=active", nil, 200).Sub("list").Int("total"), 1)
	v.is("unbekannter Zustand", v.call("GET", "/api/deployments?status=nope", nil, 200).Sub("list").Int("total"), 0)
	v.is("limit", len(list(v.call("GET", "/api/deployments?limit=8", nil, 200).Sub("list"), "items")), 8)
}

func TestDeploymentDetail(t *testing.T) {
	v := setup(t)
	d := v.deployment(201, pvetest.Finished())
	// what 1.x might have left behind in the open part
	spec := d.Spec.With(doc.Doc{"params": doc.Doc{"ADMIN_USER": "admin", "ADMIN_PASS": pvetest.AppPassword}, "root_password": pvetest.RootPassword})
	if err := v.Store.SetDeployment(ctx, d.ID, store.Fields{"spec": spec}); err != nil {
		t.Fatal(err)
	}
	for i := range 12 {
		pvetest.Run(t, v.Store, d.ID, store.Fields{"status": store.Success, "step": "done", "os_packages": i, "finished_at": "2026-12-01 10:00:00"})
	}
	out := v.call("GET", at(d, ""), nil, 200)
	v.keys("Detail", out, deploymentKeys+` spec result secrets can_manage steps remove_steps update_runs update_active rollback_active action_running last_log_id`)
	v.is("finished_at", out.Int("finished_at"), time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC).UnixMilli())
	v.keys("result", out.Sub("result"), "container_created url user")
	v.is("root_password", out.Sub("secrets").Bool("root_password"), true)
	v.is("password", out.Sub("secrets").Bool("password"), true)
	v.keys("params", out.Sub("spec").Sub("params"), "ADMIN_USER")
	v.is("can_manage", out.Bool("can_manage"), true)
	v.is("last_log_id", out.Int("last_log_id") > 0, true)
	runs := list(out, "update_runs")
	if len(runs) != 10 {
		t.Fatal(len(runs))
	}
	v.keys("Lauf", runs[0], runKeys)
	v.is("neuester Lauf zuerst", runs[0].Int("os_packages"), 11)
	for _, k := range []string{"steps", "remove_steps"} {
		for _, s := range list(out, k) {
			v.keys(k, s, "key label state")
			if !slices.Contains([]string{"done", "active", "error", "pending"}, s.Str("state")) {
				t.Error(s)
			}
		}
	}

	// a connection that is gone and nothing stored yet
	lone := pvetest.Deployment(t, v.Store, 0, 202, nil)
	out = v.call("GET", at(lone, ""), nil, 200)
	if out["connection"] != nil || out["finished_at"] != nil || len(out.Sub("result")) != 0 {
		t.Error(out)
	}
}

func TestRemovalSteps(t *testing.T) {
	v := setup(t)
	states := func(d *store.Deployment) string {
		var s []string
		for _, x := range list(v.call("GET", at(d, ""), nil, 200), "remove_steps") {
			s = append(s, x.Str("key")+"="+x.Str("state"))
		}
		return strings.Join(s, " ")
	}
	d := v.deployment(201, store.Fields{"status": store.Removing, "step": "r_destroy"})
	v.is("läuft", states(d), "r_check=done r_stop=done r_destroy=active r_cleanup=pending")
	failed := v.deployment(202, store.Fields{"status": store.Success, "step": "done", "result": doc.Doc{"removal_error": "kaputt", "removal_step": "r_stop"}})
	if s := states(failed); !strings.Contains(s, "r_stop=error") {
		t.Error(s)
	}
}

func TestLogs(t *testing.T) {
	v := setup(t)
	d := v.deployment(201, pvetest.Finished())
	run := pvetest.Run(t, v.Store, d.ID, nil)
	for i := range 5 {
		if err := v.Store.AddLog(ctx, d.ID, run.ID, "info", "u_os", fmt.Sprint("Zeile ", i)); err != nil {
			t.Fatal(err)
		}
	}
	out := v.call("GET", at(d, "/logs"), nil, 200)
	v.keys("Protokoll", out, "lines last_id")
	lines := list(out, "lines")
	v.keys("Zeile", lines[0], "id level step message at update_run_id")
	if lines[0]["update_run_id"] != nil || lines[len(lines)-1].Int("update_run_id") != int(run.ID) || lines[0].Str("message") != "Eingeplant." {
		t.Error(lines)
	}
	last := out.Int("last_id")
	v.is("älteste zuerst", lines[len(lines)-1].Int("id"), last)
	out = v.call("GET", at(d, fmt.Sprintf("/logs?after=%d", last-2)), nil, 200)
	v.is("danach", len(list(out, "lines")), 2)
	out = v.call("GET", at(d, fmt.Sprintf("/logs?after=%d", last)), nil, 200)
	v.is("nichts Neues", len(list(out, "lines")), 0)
	v.is("last_id bleibt", out.Int("last_id"), last)
	out = v.call("GET", at(d, "/logs?limit=3"), nil, 200)
	v.is("die letzten", list(out, "lines")[2].Int("id"), last)
}

func TestStatus(t *testing.T) {
	v := setup(t)
	d := v.deployment(201, pvetest.Finished())
	v.pve.Set("GET /nodes/pve1/lxc/201/status/current", pvetest.M{"status": "running", "uptime": 60, "mem": 1, "maxmem": 2, "cpu": 0.5, "cpus": 1,
		"tags": "pk95proxapps"})
	out := v.call("GET", at(d, "/status"), nil, 200)
	v.keys("Status", out, "status uptime mem maxmem cpu cpus")
	v.is("status", out.Str("status"), "running")

	v.pve.Set("*", pvetest.Answer{Err: errors.New("connection refused")})
	out = v.call("GET", at(d, "/status"), nil, 200)
	v.keys("Fehler", out, "status error")
	v.is("status", out.Str("status"), "unbekannt")

	out = v.call("GET", at(v.deployment(202, nil), "/status"), nil, 200)
	if v.keys("noch keiner", out, "status"); out["status"] != nil {
		t.Error(out)
	}
}

func TestSecretsOnlyOnDemand(t *testing.T) {
	v := setup(t)
	d := v.deployment(201, pvetest.Finished())
	w := v.raw("GET", at(d, "/secrets"), "", token)
	if w.Header().Get("Cache-Control") != "no-store" {
		t.Error(w.Header())
	}
	out := v.call("GET", at(d, "/secrets"), nil, 200)
	v.keys("Passwörter", out, "root_password password")
	v.is("root_password", out.Str("root_password"), pvetest.RootPassword)
	v.is("password", out.Str("password"), pvetest.AppPassword)
	v.noSecrets("Log", v.log.String())
}

func TestCancelAndDeleteEntry(t *testing.T) {
	v := setup(t)
	d := v.deployment(201, nil)
	v.call("DELETE", at(d, ""), nil, 409)
	v.is("wartend", v.call("POST", at(d, "/cancel"), nil, 200).Bool("cancelled"), true)
	v.call("POST", at(d, "/cancel"), nil, 409)
	running := v.deployment(202, store.Fields{"status": store.Running, "step": "create"})
	v.is("laufend", v.call("POST", at(running, "/cancel"), nil, 200).Bool("cancelled"), false)
	v.is("gewünscht", v.reload(running).CancelRequested, true)

	v.call("DELETE", at(d, ""), nil, 204)
	v.call("GET", at(d, ""), nil, 404)
	if calls := v.pve.Calls("DELETE"); len(calls) != 0 {
		t.Error("Proxmox gefragt:", calls)
	}
}

func TestAction(t *testing.T) {
	v := setup(t)
	d := v.deployment(201, pvetest.Finished())
	v.pve.Set("GET /nodes/pve1/lxc/201/config", pvetest.M{"hostname": "adguard", "tags": fmt.Sprintf("pk95proxapps;pk95proxapps-d%d", d.ID)})
	v.pve.Task("POST /nodes/pve1/lxc/201/status/start", "UPID:pve1:0001:0:0:vzstart:201:proxapps@pve!deploy:", "OK")
	v.call("POST", at(d, "/action"), doc.Doc{"action": "start"}, 204)
	v.call("POST", at(d, "/action"), doc.Doc{"action": "destroy"}, 422)
	v.call("POST", at(d, "/action"), nil, 422)
	v.call("POST", at(v.deployment(202, nil), "/action"), doc.Doc{"action": "start"}, 409)
	v.pve.Set("POST /nodes/pve1/lxc/201/status/stop", pvetest.Answer{Status: 500, Body: `{"data":null}`})
	v.call("POST", at(d, "/action"), doc.Doc{"action": "stop"}, 502)
}

func TestRemove(t *testing.T) {
	v := setup(t)
	d := v.deployment(201, pvetest.Finished())
	v.call("POST", at(d, "/remove"), nil, 202)
	v.is("Zustand", v.reload(d).Status, store.Removing)
	v.is("eingeplant", v.queued("RemoveContainer"), 1)
	v.call("POST", at(d, "/remove"), nil, 409)
	v.is("nicht doppelt", v.queued("RemoveContainer"), 1)
}

// ---- updates ---------------------------------------------------------------------------------

func TestUpdates(t *testing.T) {
	v := setup(t)
	out := v.call("GET", "/api/updates", nil, 200)
	v.keys("Updates", out, "deployments active pending timezone")
	if out["deployments"] == nil || out.Str("timezone") != "Europe/Berlin" {
		t.Error(out)
	}
	f := pvetest.Finished()
	f["os_updates"] = 3
	d, current := v.deployment(201, f), v.deployment(202, pvetest.Finished())
	pvetest.Run(t, v.Store, current.ID, store.Fields{"status": store.Success, "finished_at": "2026-12-01 10:00:00"})
	out = v.call("GET", "/api/updates", nil, 200)
	v.is("pending", out.Int("pending"), 1)
	v.is("active", out.Bool("active"), false)
	for _, x := range list(out, "deployments") {
		v.keys("Container", x, deploymentKeys+" last_run")
		if x.Int("id") == int(current.ID) {
			v.keys("last_run", x.Sub("last_run"), runKeys)
		} else if x["last_run"] != nil {
			t.Error(x["last_run"])
		}
	}

	v.call("POST", at(d, "/check"), nil, 202)
	v.is("sucht", v.call("GET", "/api/updates", nil, 200).Bool("active"), true)
	v.call("POST", "/api/updates/check", nil, 202)
	v.call("POST", at(v.deployment(203, store.Fields{"status": store.Failed}), "/check"), nil, 409)

	v.is("queued", v.call("POST", "/api/updates", nil, 202).Int("queued"), 1)
	v.is("alle laufen schon", v.call("POST", "/api/updates", nil, 202).Int("queued"), 0)
	v.call("POST", at(d, "/update"), nil, 409)
	v.is("update_active", v.call("GET", at(d, ""), nil, 200).Bool("update_active"), true)
	out = v.call("POST", at(current, "/update"), nil, 202)
	v.keys("Update", out, "run_id")
	v.is("eingeplant", v.queued("RunUpdate"), 2)
}

func TestRollback(t *testing.T) {
	v := setup(t)
	d, other := v.deployment(201, pvetest.Finished()), v.deployment(202, pvetest.Finished())
	run := pvetest.Run(t, v.Store, d.ID, store.Fields{"status": store.Success, "snapshot": "pa-update-1", "snapshot_exists": true,
		"finished_at": "2026-12-01 10:00:00"})
	v.call("POST", at(other, "/rollback"), doc.Doc{"run_id": run.ID}, 404)
	v.call("POST", at(d, "/rollback"), nil, 404)
	out := v.call("POST", at(d, "/rollback"), doc.Doc{"run_id": run.ID}, 202)
	v.is("run_id", out.Int("run_id"), run.ID)
	detail := v.call("GET", at(d, ""), nil, 200)
	v.is("rollback_active", detail.Bool("rollback_active"), true)
	v.is("update_active", detail.Bool("update_active"), true)
	v.is("active", v.call("GET", "/api/updates", nil, 200).Bool("active"), true)
	v.call("POST", at(d, "/rollback"), doc.Doc{"run_id": run.ID}, 409)
	v.is("nicht doppelt", v.queued("RollbackUpdate"), 1)
	v.call("POST", at(d, "/update"), nil, 409)
	v.call("POST", at(d, "/remove"), nil, 409)
	v.call("POST", at(d, "/action"), doc.Doc{"action": "stop"}, 409)
}

// ---- connections, profiles, settings ---------------------------------------------------------

func TestConnections(t *testing.T) {
	v := setup(t)
	out := v.call("GET", "/api/connections", nil, 200)
	v.keys("Liste", out, "connections")
	v.keys("Verbindung", list(out, "connections")[0], connectionKeys)
	path := fmt.Sprintf("/api/connections/%d", v.conn.ID)
	out = v.call("GET", path, nil, 200)
	v.keys("Verbindung", out, connectionKeys)
	v.is("has_secret", out.Bool("has_secret"), true)

	// only what is sent changes, the secret stays
	out = v.call("PUT", path, doc.Doc{"name": "Keller"}, 200)
	v.keys("gespeichert", out, "id version nodes")
	v.is("version", out.Str("version"), "9.0.3")
	now := v.call("GET", path, nil, 200)
	v.is("name", now.Str("name"), "Keller")
	v.is("url", now.Str("url"), v.conn.URL)
	v.is("token_id", now.Str("token_id"), v.conn.TokenID)
	c, _ := v.Store.Connection(ctx, v.conn.ID)
	if secret, err := v.Store.ConnectionSecret(c); err != nil || secret != pvetest.TokenSecret {
		t.Error("Secret verändert", err)
	}

	out = v.call("PUT", path, doc.Doc{"url": "https://other.test:8006"}, 422)
	if out.Sub("fields").Str("token_secret") == "" {
		t.Error("altes Secret für eine neue Adresse:", out)
	}
	if calls := v.pve.Calls("GET /version"); slices.ContainsFunc(calls, func(r pvetest.Request) bool { return r.Host != "pve.test:8006" }) {
		t.Error("Secret an eine fremde Adresse geschickt")
	}

	out = v.call("POST", "/api/connections", doc.Doc{"token_secret": pvetest.TokenSecret}, 422)
	if f := out.Sub("fields"); f.Str("name") == "" || f.Str("url") == "" {
		t.Error(out)
	}
	added := doc.Doc{"name": "Zweite", "url": "pve.test", "token_id": "proxapps@pve!zwei", "token_secret": pvetest.TokenSecret, "tls_mode": "pin",
		"fingerprint": pvetest.Fingerprint}
	out = v.call("POST", "/api/connections", added, 200)
	second := fmt.Sprintf("/api/connections/%d", out.Int("id"))

	changed := strings.Replace(pvetest.Fingerprint, "AB", "CD", 1)
	out = v.call("POST", "/api/connections", added.With(doc.Doc{"fingerprint": changed}), 409)
	v.is("fetched", out.Str("fetched"), pvetest.Fingerprint)
	if out.Sub("fields").Str("fingerprint") == "" {
		t.Error(out)
	}

	v.pve.Set("GET /version", pvetest.Answer{Status: 401, Body: "{}"})
	v.call("POST", "/api/connections", added.With(doc.Doc{"name": "Dritte"}), 502)

	v.call("DELETE", second, nil, 204)
	v.call("GET", second, nil, 404)
	v.deployment(201, nil)
	v.call("DELETE", path, nil, 409)
}

func TestFingerprintAndConnectionStatus(t *testing.T) {
	v := setup(t)
	out := v.call("POST", "/api/connections/fingerprint", doc.Doc{"url": "pve.test"}, 200)
	v.keys("Zertifikat", out, "url fingerprint")
	v.is("url", out.Str("url"), "https://pve.test:8006")
	v.Inspect = func(context.Context, string) (proxmox.Certificate, error) {
		return proxmox.Certificate{}, &proxmox.Error{Message: "Keine Verbindung"}
	}
	v.is("Fehler", v.call("POST", "/api/connections/fingerprint", doc.Doc{"url": "pve.test"}, 502).Str("error"), "Keine Verbindung")

	path := fmt.Sprintf("/api/connections/%d/status", v.conn.ID)
	out = v.call("GET", path, nil, 200)
	v.keys("erreichbar", out, "ok error version nodes guests")
	v.is("ok", out.Bool("ok"), true)
	v.is("guests", out.Int("guests"), 2) // without the template
	if out["error"] != nil || len(list(out, "nodes")) != 2 {
		t.Error(out)
	}
	v.pve.Set("*", pvetest.Answer{Err: errors.New("connection refused")})
	out = v.call("GET", path, nil, 200)
	v.keys("nicht erreichbar", out, "ok error version nodes guests")
	if out.Bool("ok") || out.Str("error") == "" || out["version"] != nil {
		t.Error(out)
	}
}

func TestProfiles(t *testing.T) {
	v := setup(t)
	in := doc.Doc{"name": "LAN", "bridge": "vmbr0", "vlan": 20, "cidr": "192.0.2.0/24", "gateway": "192.0.2.1", "dns": "192.0.2.1", "searchdomain": "",
		"pool_start": "192.0.2.50", "pool_end": "192.0.2.99", "vmid_pattern": "", "firewall": true, "is_default": false}
	out := v.call("POST", "/api/profiles", in, 200)
	v.keys("gespeichert", out, "id")
	path := fmt.Sprintf("/api/profiles/%d", out.Int("id"))
	p := v.call("GET", path, nil, 200)
	v.keys("Profil", p, profileKeys)
	v.is("vlan", p.Int("vlan"), 20)
	v.is("prefix", p.Int("prefix"), 24)
	v.is("das erste ist Standard", p.Bool("is_default"), true)

	v.call("PUT", path, in.With(doc.Doc{"vlan": nil, "name": "Server"}), 200)
	p = v.call("GET", path, nil, 200)
	if p["vlan"] != nil || p.Str("name") != "Server" {
		t.Error(p)
	}
	out = v.call("PUT", path, in.With(doc.Doc{"gateway": "198.51.100.1", "name": ""}), 422)
	if f := out.Sub("fields"); f.Str("gateway") == "" || f.Str("name") == "" {
		t.Error(out)
	}
	v.is("Anzahl", len(list(v.call("GET", "/api/profiles", nil, 200), "profiles")), 1)
	v.call("DELETE", path, nil, 204)
	v.call("DELETE", path, nil, 404)

	preview := v.call("POST", "/api/profiles/preview", doc.Doc{"vmid_pattern": "{o3}{o4:03}", "cidr": "192.0.2.0/24", "pool_start": "192.0.2.10"}, 200)
	v.is("Vorschau", preview.Str("text"), "192.0.2.10 → VMID 2010")
	preview = v.call("POST", "/api/profiles/preview", nil, 200)
	if v.keys("Vorschau", preview, "text"); preview.Str("text") != "" {
		t.Error(preview)
	}
}

func TestSettings(t *testing.T) {
	v := setup(t)
	same := func(what string, got, want doc.Doc) {
		t.Helper()
		v.is(what, map[string]any(got), map[string]any(want))
	}
	before := v.call("GET", "/api/settings", nil, 200)
	v.keys("Einstellungen", before, settingsKeys)
	after := v.call("PUT", "/api/settings", doc.Doc{"timezone": "Europe/Vienna"}, 200)
	v.keys("Einstellungen", after, settingsKeys)
	same("nur das Gesendete", after, before.With(doc.Doc{"timezone": "Europe/Vienna"}))

	after = v.call("PUT", "/api/settings", doc.Doc{"auto_update_enabled": true, "auto_update_time": "03:30", "keep_snapshots": "5"}, 200)
	v.is("Uhrzeit", after.Str("auto_update_time"), "03:30")
	v.is("Snapshots", after.Int("keep_snapshots"), 5)
	v.is("bleibt", after.Str("timezone"), "Europe/Vienna")
	after = v.call("PUT", "/api/settings", doc.Doc{"auto_update_enabled": false}, 200)
	v.is("aus", after.Bool("auto_update_enabled"), false)

	out := v.call("PUT", "/api/settings", doc.Doc{"timezone": "Mond/Krater", "vmid_min": "x", "apt_upgrade": false}, 422)
	if f := out.Sub("fields"); f.Str("timezone") == "" || f.Str("vmid_min") == "" {
		t.Error(out)
	}
	same("nichts gespeichert", v.call("GET", "/api/settings", nil, 200), after)
}

func TestDeployerKey(t *testing.T) {
	v := setup(t)
	first := v.call("GET", "/api/deployer-key", nil, 200)
	v.keys("Schlüssel", first, "public_key")
	v.is("bleibt", v.call("GET", "/api/deployer-key", nil, 200).Str("public_key"), first.Str("public_key"))
	second := v.call("POST", "/api/deployer-key", nil, 200)
	if second.Str("public_key") == first.Str("public_key") || !strings.HasPrefix(second.Str("public_key"), "ssh-ed25519 ") {
		t.Error(second)
	}
}

// A slow Proxmox must not hold a call for ever, and somebody who has gone gets nothing and is no error.
func TestTimeoutAndGoneCaller(t *testing.T) {
	v := setup(t)
	wait := func(ctx context.Context, _ *http.Request) (answer, error) {
		<-ctx.Done()
		return answer{}, ctx.Err()
	}
	w := httptest.NewRecorder()
	v.serve(w, httptest.NewRequest("GET", "/api/x", nil), time.Millisecond, wait)
	if w.Code != 502 || !strings.Contains(w.Body.String(), "Zeitüberschreitung") {
		t.Error(w.Code, w.Body.String())
	}
	gone, cancel := context.WithCancel(ctx)
	cancel()
	w = httptest.NewRecorder()
	v.serve(w, httptest.NewRequest("GET", "/api/x", nil).WithContext(gone), time.Minute, wait)
	if w.Body.Len() != 0 || strings.Contains(v.log.String(), "fehlgeschlagen") {
		t.Error(w.Body.String(), v.log.String())
	}
}
