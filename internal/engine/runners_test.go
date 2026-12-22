package engine

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"pk95proxapps/internal/catalog"
	"pk95proxapps/internal/doc"
	"pk95proxapps/internal/jobs"
	"pk95proxapps/internal/pvetest"
	"pk95proxapps/internal/remote"
	"pk95proxapps/internal/store"

	"golang.org/x/crypto/ssh"
)

// Host keys as Proxmox prints them when it creates a container.
const (
	keyEd25519 = "Xv8b3Qb6f0FQx2bqvHkqzLwE4m3cBf5iUZ1k8gYpNnA"
	keyRSA     = "k2l9P0aQ1sR2tU3vW4xY5zA6bC7dE8fG9hI0jK1lM2n"
	template   = "local:vztmpl/debian-13-standard_13.1-2_amd64.tar.zst"
)

var createLog = []string{
	"Creating SSH host key 'ssh_host_ed25519_key' - this may take some time ...", "done: SHA256:" + keyEd25519 + " root@adguard",
	"Creating SSH host key 'ssh_host_rsa_key' - this may take some time ...", "done: SHA256:" + keyRSA + "= root@adguard",
}

// machine is a container that notes the scripts and answers them as the test says.
type machine struct {
	targets []remote.Target
	scripts []remote.Script
	exits   []int
	print   func(n int, s remote.Script) // n = 1 for the first script
	block   bool                         // scripts run until they are stopped
	closed  int
}

func (m *machine) Run(ctx context.Context, s remote.Script) (int, error) {
	m.scripts = append(m.scripts, s)
	n := len(m.scripts)
	if m.print != nil {
		m.print(n, s)
	}
	if m.block {
		<-ctx.Done()
		return 0, context.Cause(ctx)
	}
	if n <= len(m.exits) {
		return m.exits[n-1], nil
	}
	return 0, nil
}
func (m *machine) Close() { m.closed++ }

// containers makes the engine sign in to m; the app answers with status 200.
func (v *env) containers(m *machine) *machine {
	v.Base = "apt-get update"
	v.SSH = func(_ context.Context, t remote.Target) (remote.Machine, error) {
		m.targets = append(m.targets, t)
		return m, nil
	}
	v.answers("ok", 200, nil)
	return m
}

func (v *env) answers(body string, status int, err error) {
	v.Probe = &http.Client{Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
		if err != nil {
			return nil, err
		}
		return &http.Response{StatusCode: status, Header: http.Header{}, Body: readCloser(body), Request: r}, nil
	})}
}

// ready is a waiting deployment whose container can be created and started.
func (v *env) ready(spec doc.Doc) *store.Deployment {
	v.t.Helper()
	d := v.deployment(2053, nil) // the VMID that fits 192.0.2.53
	if spec != nil {
		d = v.change(d, store.Fields{"spec": d.Spec.With(spec)})
	}
	v.pve.Set("GET /nodes/pve1/storage/local/content", []pvetest.M{{"volid": template, "size": 1}})
	v.pve.Set("GET /nodes/pve1/aplinfo", []pvetest.M{})
	v.pve.Task("POST /nodes/pve1/lxc", "UPID:pve1:create", "OK", createLog...)
	v.pve.Set("PUT /nodes/pve1/lxc/2053/config", nil)
	v.pve.Set("GET /nodes/pve1/lxc/2053/config", pvetest.M{"hostname": "adguard", "tags": "adblock;dns;" + Tag + ";" + deploymentTag(d.ID)})
	v.pve.Task("POST /nodes/pve1/lxc/2053/status/start", "UPID:pve1:start", "OK", "starting")
	v.pve.Task("DELETE /nodes/pve1/lxc/2053", "UPID:pve1:destroy", "OK")
	return d
}

func (v *env) startFails() {
	v.pve.Task("POST /nodes/pve1/lxc/2053/status/start", "UPID:pve1:start", "startup for container failed")
}

func (v *env) change(d *store.Deployment, f store.Fields) *store.Deployment {
	v.t.Helper()
	if err := v.Store.SetDeployment(ctx, d.ID, f); err != nil {
		v.t.Fatal(err)
	}
	return v.reload(d)
}

func (v *env) deploy(d *store.Deployment) *store.Deployment {
	v.t.Helper()
	if err := v.deployJob(ctx, jobs.Job{Args: doc.Doc{"deploymentId": d.ID}}); err != nil {
		v.t.Fatal(err)
	}
	return v.reload(d)
}

func (v *env) lines(d *store.Deployment) []store.Line {
	v.t.Helper()
	lines, err := v.Store.LastLines(ctx, d.ID, 1000)
	if err != nil {
		v.t.Fatal(err)
	}
	return lines
}

func (v *env) messages(d *store.Deployment) []string {
	var out []string
	for _, l := range v.lines(d) {
		out = append(out, l.Message)
	}
	return out
}

func (v *env) wantLines(d *store.Deployment, want ...string) {
	v.t.Helper()
	got := v.messages(d)
	for _, w := range want {
		if !slices.Contains(got, w) {
			v.t.Errorf("es fehlt %q in\n%s", w, strings.Join(got, "\n"))
		}
	}
}

func (v *env) wantState(d *store.Deployment, status, step, problem string) {
	v.t.Helper()
	if d.Status != status || d.Step != step || d.Error != problem || d.FinishedAt.IsZero() {
		v.t.Errorf("%s/%s/%q\n%s", d.Status, d.Step, d.Error, strings.Join(v.messages(d), "\n"))
	}
}

// ---- deployment ------------------------------------------------------------------------------

func TestDeployment(t *testing.T) {
	v := setup(t)
	d := v.ready(nil)
	m := v.containers(&machine{print: func(_ int, s remote.Script) { s.Line("using password " + pvetest.AppPassword) }})
	d = v.deploy(d)
	v.wantState(d, store.Success, "done", "")

	want := map[string]string{"url": "http://192.0.2.53:80/", "user": "admin", "password_param": "ADMIN_PASS", "proxy_url": "http://192.0.2.53:80",
		"container_created": "1", "notes": "Trage 192.0.2.53 als DNS-Server in deinem Router bzw. DHCP-Server ein, damit alle\n" +
			"Geräte über AdGuard Home auflösen. Updates spielt ProxApps zentral ein (Seite „Updates“)."}
	for k, w := range want {
		if d.Result.Str(k) != w {
			t.Errorf("%s: %q", k, d.Result.Str(k))
		}
	}
	if !slices.Equal(d.Result.Strings("host_keys"), []string{keyEd25519, keyRSA}) || len(d.Result) != len(want)+1 {
		t.Error(d.Result)
	}
	v.wantLines(d, "── Prüfungen", "VMID 2053 ist frei.", "IP 192.0.2.53 ist frei.", "── Debian-Vorlage", "Verwende vorhandene Vorlage "+template,
		"── Container anlegen", "Lege CT 2053 'adguard' auf pve1 an (1 vCPU, 512 MB RAM, 4 GB auf local-lvm) …", "Container läuft.", "── Netzwerk & SSH",
		"Verbinde per SSH mit root@192.0.2.53 …", "SSH-Verbindung steht.", "── Grundsystem", "── App installieren", "── Funktionsprüfung",
		"Prüfe http://192.0.2.53:80/login.html …", "Antwort HTTP 200 – Dienst erreichbar.", "✔ AdGuard Home ist bereit: http://192.0.2.53:80/",
		"using password ••••••", "Tags gesetzt: "+Tag+", "+deploymentTag(d.ID)+", dns, adblock",
		"Erwartete SSH-Hostschlüssel: SHA256:"+keyEd25519+", SHA256:"+keyRSA)
	steps := 0
	for _, l := range v.lines(d) {
		if l.Level == "step" {
			steps++
		}
		if strings.Contains(l.Message, pvetest.AppPassword) || strings.Contains(l.Message, pvetest.RootPassword) {
			t.Error("Passwort im Protokoll:", l.Message)
		}
	}
	if steps != len(DeploySteps) {
		t.Error(steps, "Schritte")
	}

	create := v.pve.Calls("POST /nodes/pve1/lxc")[0].Body
	if create.Has("tags") || create.Get("password") != pvetest.RootPassword || create.Get("ostemplate") != template ||
		!strings.HasPrefix(create.Get("ssh-public-keys"), "ssh-ed25519 ") || !strings.Contains(create.Get("description"), marker(d.ID)) {
		t.Error(create)
	}
	if tags := v.pve.Calls("PUT /nodes/pve1/lxc/2053/config"); len(tags) != 1 || tags[0].Body.Get("tags") != Tag+";"+deploymentTag(d.ID)+";dns;adblock" {
		t.Error(tags)
	}

	to := m.targets[0]
	if len(m.targets) != 1 || m.closed != 1 || to.Address != "192.0.2.53:22" || to.Timeout != 4*time.Minute || !slices.Equal(to.HostKeys, []string{keyEd25519, keyRSA}) {
		t.Errorf("%+v", m.targets)
	}
	base, install := m.scripts[0], m.scripts[1]
	same(t, base.Env, map[string]string{"PK95PROXAPPS_UPGRADE": "1", "PROXAPPS_UPGRADE": "1", "PK95PROXAPPS_TZ": "Europe/Berlin", "PROXAPPS_TZ": "Europe/Berlin"})
	same(t, install.Env, map[string]string{"PK95PROXAPPS_IP": "192.0.2.53", "PROXAPPS_IP": "192.0.2.53", "PK95PROXAPPS_HOSTNAME": "adguard",
		"PROXAPPS_HOSTNAME": "adguard", "PK95PROXAPPS_VMID": "2053", "PROXAPPS_VMID": "2053", "ADMIN_USER": "admin", "WEB_PORT": "80", "ADMIN_PASS": pvetest.AppPassword})
	if base.Text != v.Base || base.Timeout != 30*time.Minute || install.Text != v.app.InstallScript || install.Timeout < 59*time.Minute {
		t.Error("falsches Skript oder Zeitlimit", base.Timeout, install.Timeout)
	}
}

func TestDeploymentTellsCore(t *testing.T) {
	v := setup(t)
	v.core(func(*http.Request) (int, string) { return 200, `{}` })
	v.containers(&machine{})
	d := v.deploy(v.ready(nil))
	if q := v.queued("SendCoreEvent"); len(q) != 1 || q[0].Sub("event").Str("type") != "deployment.succeeded" ||
		q[0].Sub("event").Sub("data").Str("proxyUrl") != "http://192.0.2.53:80" {
		t.Error(d.Status, q)
	}
}

func TestDeploymentWithoutHostKeys(t *testing.T) {
	v := setup(t)
	d := v.ready(nil)
	v.pve.Task("POST /nodes/pve1/lxc", "UPID:pve1:create", "OK")
	m := v.containers(&machine{})
	d = v.deploy(d)
	v.wantState(d, store.Success, "done", "")
	v.wantLines(d, "Warnung: Im Protokoll des Anlegens stehen keine SSH-Hostschlüssel – der Hostschlüssel des Containers kann nicht geprüft werden.")
	if len(m.targets[0].HostKeys) != 0 {
		t.Error(m.targets)
	}
}

func TestStepsGetWhatIsLeftOfTheWhole(t *testing.T) {
	v := setup(t)
	v.Config.DeployBudget = 100 * time.Second
	m := v.containers(&machine{})
	v.wantState(v.deploy(v.ready(nil)), store.Success, "done", "")
	if m.targets[0].Timeout > 100*time.Second || m.scripts[0].Timeout > 100*time.Second || m.scripts[1].Timeout > 100*time.Second {
		t.Error(m.targets[0].Timeout, m.scripts[0].Timeout, m.scripts[1].Timeout)
	}

	v = setup(t)
	v.Config.DeployBudget = time.Nanosecond
	d := v.deploy(v.ready(nil))
	v.wantState(d, store.Failed, "create", "Zeitlimit für das gesamte Ausrollen (0 min) überschritten.")
	if len(v.pve.Calls("POST /nodes/pve1/lxc")) != 0 {
		t.Error("trotzdem angelegt")
	}
}

func TestDeploymentIsCheckedAgain(t *testing.T) {
	v := setup(t)
	d := v.ready(nil)
	v.wantState(v.deploy(v.change(d, store.Fields{"vmid": 250053})), store.Failed, "validate", "Die VMID muss 2053 sein (passend zur IP 192.0.2.53).")

	v = setup(t)
	d = v.ready(nil)
	v.pve.Set("GET /cluster/resources", []pvetest.M{{"vmid": 77, "node": "pve1", "type": "lxc", "name": "old", "status": "running"}})
	v.pve.Set("GET /nodes/pve1/lxc/77/config", pvetest.M{"net0": "name=eth0,ip=192.0.2.53/24"})
	v.wantState(v.deploy(d), store.Failed, "validate", "Die IP 192.0.2.53 ist bereits vergeben (77 old).")

	v = setup(t)
	d = v.ready(nil)
	v.Ping = func(context.Context, string) bool { return true }
	v.wantState(v.deploy(d), store.Failed, "validate", "Die IP 192.0.2.53 antwortet bereits auf Ping – sie ist vermutlich belegt.")

	v = setup(t)
	d = v.ready(nil)
	v.pve.Set("GET /cluster/nextid", pvetest.Answer{Status: 400, Body: `{"data":null,"errors":{"vmid":"VM 2053 already exists"}}`})
	v.wantState(v.deploy(d), store.Failed, "validate", "Die VMID 2053 ist bereits vergeben.")
	if len(v.pve.Calls("POST ")) != 0 {
		t.Error("trotzdem angelegt")
	}

	v = setup(t)
	v.wantState(v.deploy(v.change(v.ready(nil), store.Fields{"app_id": "weg"})), store.Failed, "validate", "App 'weg' ist nicht (mehr) im Katalog.")
	v.wantState(v.deploy(v.deployment(2054, store.Fields{"connection_id": nil})), store.Failed, "validate", "Verbindung nicht gefunden.")
}

func TestDeploymentRunsOnce(t *testing.T) {
	v := setup(t)
	for _, state := range []string{store.Running, store.Failed, store.Success} {
		d := v.change(v.ready(nil), store.Fields{"status": state})
		n := len(v.lines(d))
		if d = v.deploy(d); d.Status != state || len(v.lines(d)) != n {
			t.Error(state, d.Status)
		}
	}
	if err := v.deployJob(ctx, jobs.Job{Args: doc.Doc{"deploymentId": 999}}); err != nil {
		t.Error("gelöschtes Deployment:", err)
	}
}

func TestCancelBeforeTheStart(t *testing.T) {
	v := setup(t)
	d := v.deploy(v.change(v.ready(nil), store.Fields{"cancel_requested": true}))
	v.wantState(d, store.Cancelled, "validate", "Vom Benutzer abgebrochen.")
	v.wantLines(d, "Ausrollen wurde abgebrochen.")
	if len(v.pve.Calls("")) != 0 {
		t.Error("Proxmox gefragt")
	}
}

func TestCancelWhileCreatingWaitsForTheTags(t *testing.T) {
	v := setup(t)
	d := v.ready(nil)
	v.pve.Set("POST /nodes/pve1/lxc", func(pvetest.Request) any {
		v.change(d, store.Fields{"cancel_requested": true})
		return "UPID:pve1:create"
	})
	d = v.deploy(d)
	v.wantState(d, store.Cancelled, "create", "Vom Benutzer abgebrochen.")
	if len(d.Result) != 1 || !d.Result.Bool("container_created") || len(v.pve.Calls("POST /nodes/pve1/lxc/2053")) != 0 || len(v.pve.Calls("DELETE ")) != 0 {
		t.Error(d.Result)
	}
	v.wantLines(d, "Tags gesetzt: "+Tag+", "+deploymentTag(d.ID)+", dns, adblock", "Container 2053 bleibt zur Fehlersuche bestehen.")
}

func TestCancelStopsASilentScript(t *testing.T) {
	v := setup(t)
	d := v.ready(nil)
	m := v.containers(&machine{block: true, print: func(int, remote.Script) { v.change(d, store.Fields{"cancel_requested": true}) }})
	d = v.deploy(d)
	v.wantState(d, store.Cancelled, "base", "Vom Benutzer abgebrochen.")
	if m.closed != 1 {
		t.Error("Verbindung nicht geschlossen")
	}
}

func TestTheEndOfTheProgramChangesNothing(t *testing.T) {
	v := setup(t)
	d := v.ready(nil)
	run, stop := context.WithCancel(ctx)
	v.containers(&machine{block: true, print: func(int, remote.Script) { stop() }})
	if err := v.deployJob(run, jobs.Job{Args: doc.Doc{"deploymentId": d.ID}}); !errors.Is(err, context.Canceled) {
		t.Error(err)
	}
	if d = v.reload(d); d.Status != store.Running || d.Step != "base" {
		t.Error("Recover braucht den Zustand:", d.Status, d.Step)
	}
}

func TestTagsAreTriedAgainBeforeRemoving(t *testing.T) {
	v := setup(t)
	d := v.ready(doc.Doc{"destroy_on_failure": true})
	n := 0
	v.pve.Set("PUT /nodes/pve1/lxc/2053/config", func(pvetest.Request) any {
		if n++; n == 1 {
			return pvetest.Answer{Status: 500, Body: `{"data":null,"message":"CT is locked (create)"}`}
		}
		return nil
	})
	d = v.deploy(d)
	if d.Status != store.Failed || d.Step != "create" || !d.Result.Bool("container_removed") || len(v.pve.Calls("DELETE /nodes/pve1/lxc/2053")) != 1 {
		t.Error(d.Status, d.Step, d.Result)
	}
	v.wantLines(d, "Tags nachträglich gesetzt: "+Tag+", "+deploymentTag(d.ID)+", dns, adblock", "Container entfernt.")
}

func TestContainerWithoutTagsIsReported(t *testing.T) {
	v := setup(t)
	d := v.ready(doc.Doc{"destroy_on_failure": true})
	v.pve.Set("PUT /nodes/pve1/lxc/2053/config", pvetest.Answer{Status: 403, Body: `{"message":"Permission check failed"}`})
	v.pve.Set("GET /nodes/pve1/lxc/2053/config", pvetest.M{"hostname": "adguard", "tags": ""})
	d = v.deploy(d)
	if d.Status != store.Failed || d.Result.Bool("container_removed") || len(v.pve.Calls("DELETE ")) != 0 {
		t.Error(d.Status, d.Result)
	}
	if !slices.ContainsFunc(v.messages(d), func(l string) bool {
		return strings.HasPrefix(l, "Achtung: CT 2053 konnte nicht") && strings.Contains(l, "von Hand entfernen")
	}) {
		t.Error(v.messages(d))
	}
	v.wantLines(d, "Container 2053 wird nicht entfernt: er stammt nicht erkennbar von diesem Deployment.")
}

func TestFailureKeepsTheContainer(t *testing.T) {
	v := setup(t)
	d := v.ready(nil)
	v.startFails()
	d = v.deploy(d)
	v.wantState(d, store.Failed, "start", "Start fehlgeschlagen: startup for container failed")
	v.wantLines(d, "✖ Start fehlgeschlagen: startup for container failed", "Container 2053 bleibt zur Fehlersuche bestehen.")
	if len(v.pve.Calls("DELETE ")) != 0 {
		t.Error("gelöscht")
	}
}

func TestFailureRemovesOnlyTheOwnContainer(t *testing.T) {
	v := setup(t)
	d := v.ready(doc.Doc{"destroy_on_failure": true})
	v.startFails()
	d = v.deploy(d)
	v.wantState(d, store.Failed, "start", "Start fehlgeschlagen: startup for container failed")
	v.wantLines(d, "Container entfernt.")
	if !d.Result.Bool("container_removed") || len(v.pve.Calls("DELETE /nodes/pve1/lxc/2053")) != 1 {
		t.Error(d.Result)
	}

	// somebody else's, or the one of an older deployment with the same number
	for _, tags := range []string{"dns;production", Tag + ";" + Tag + "-d999"} {
		v := setup(t)
		d := v.ready(doc.Doc{"destroy_on_failure": true})
		v.startFails()
		v.pve.Set("GET /nodes/pve1/lxc/2053/config", pvetest.M{"hostname": "adguard", "tags": tags, "description": "Deployment #999"})
		d = v.deploy(d)
		v.wantLines(d, "Container 2053 wird nicht entfernt: er stammt nicht erkennbar von diesem Deployment.")
		if len(v.pve.Calls("DELETE ")) != 0 {
			t.Error("fremden Container gelöscht")
		}
	}

	v = setup(t)
	d = v.ready(doc.Doc{"destroy_on_failure": true})
	v.startFails()
	v.pve.Task("DELETE /nodes/pve1/lxc/2053", "UPID:pve1:destroy", "can't lock file")
	d = v.deploy(d)
	v.wantLines(d, "Container 2053 konnte nicht entfernt werden: can't lock file")
	if d.Result.Bool("container_removed") || slices.Contains(v.messages(d), "Container entfernt.") {
		t.Error(d.Result)
	}
}

func TestScriptThatFails(t *testing.T) {
	v := setup(t)
	m := v.containers(&machine{exits: []int{0, 3}})
	v.wantState(v.deploy(v.ready(nil)), store.Failed, "install", "Installation von AdGuard Home fehlgeschlagen (Exit-Code 3).")
	if m.closed != 1 {
		t.Error("Verbindung nicht geschlossen")
	}
	v = setup(t)
	v.containers(&machine{exits: []int{100}})
	v.wantState(v.deploy(v.ready(nil)), store.Failed, "base", "Grundinstallation fehlgeschlagen (Exit-Code 100).")

	// an error text must not give away a password either
	v = setup(t)
	v.containers(&machine{})
	v.SSH = func(context.Context, remote.Target) (remote.Machine, error) {
		return nil, &remote.Error{Message: "falsch: " + pvetest.AppPassword}
	}
	v.wantState(v.deploy(v.ready(nil)), store.Failed, "network", "falsch: ••••••")
}

func TestInstallationHandsBackValues(t *testing.T) {
	v := setup(t)
	const made = "im-Container-erzeugt"
	v.containers(&machine{print: func(n int, s remote.Script) {
		if n != 2 {
			return
		}
		for _, l := range []string{"PK95PROXAPPS_SECRET:AIO_PASS= " + made + " ", "PROXAPPS_VAR:WEB_PORT=8080", "PK95PROXAPPS_VAR:LONG=" + strings.Repeat("ä", 600),
			"PK95PROXAPPS_VAR:EMPTY=", "fertig mit " + made, "PK95PROXAPPS_SECRET:klein=x", "XPROXAPPS_VAR:FREMD=1", "echo PK95PROXAPPS_VAR:FREMD=2"} {
			s.Line(l)
		}
	}})
	d := v.deploy(v.ready(nil))
	v.wantState(d, store.Success, "done", "")
	secrets, err := v.Store.Secrets(d)
	if err != nil || secrets.RootPassword != pvetest.RootPassword {
		t.Error("das Root-Passwort ging verloren", err)
	}
	same(t, secrets.Params, map[string]string{"ADMIN_PASS": pvetest.AppPassword, "AIO_PASS": made})
	if p := d.Params(); p.Str("ADMIN_USER") != "admin" || p.Str("WEB_PORT") != "8080" || len([]rune(p.Str("LONG"))) != 500 || !p.Has("EMPTY") || p.Has("FREMD") {
		t.Error(p)
	}
	if d.Result.Str("url") != "http://192.0.2.53:8080/" {
		t.Error(d.Result)
	}
	v.wantLines(d, "Geheimer Wert AIO_PASS übernommen (verschlüsselt gespeichert).", "WEB_PORT = 8080", "EMPTY = ", "fertig mit ••••••", "PK95PROXAPPS_SECRET:klein=x")
	if all := strings.Join(v.messages(d), "\n") + v.log.String(); strings.Contains(all, made) {
		t.Error("Geheimnis im Protokoll")
	}
}

func TestDeploymentWithDHCP(t *testing.T) {
	v := setup(t)
	d := v.ready(nil)
	d = v.change(d, store.Fields{"ip": nil, "spec": d.Spec.With(doc.Doc{"net": doc.Doc{"mode": "dhcp", "bridge": "vmbr0"}})})
	n := 0
	v.pve.Set("GET /nodes/pve1/lxc/2053/interfaces", func(pvetest.Request) any {
		switch n++; n {
		case 1:
			return pvetest.Answer{Status: 500, Body: `{"message":"not running"}`}
		case 2:
			return []pvetest.M{{"name": "lo", "inet": "127.0.0.1/8"}, {"name": "eth0"}}
		}
		return []pvetest.M{{"name": "lo", "inet": "127.0.0.1/8"}, {"name": "eth0", "inet": "192.0.2.77/24"}}
	})
	m := v.containers(&machine{})
	d = v.deploy(d)
	v.wantState(d, store.Success, "done", "")
	v.wantLines(d, "Warte auf IP-Adresse per DHCP …", "DHCP-Adresse erhalten: 192.0.2.77")
	if d.IP != "192.0.2.77" || m.targets[0].Address != "192.0.2.77:22" || m.scripts[1].Env["PK95PROXAPPS_IP"] != "192.0.2.77" ||
		v.pve.Calls("POST /nodes/pve1/lxc")[0].Body.Get("net0") != "name=eth0,bridge=vmbr0,type=veth,ip=dhcp" {
		t.Error(d.IP, m.targets)
	}
}

func TestTemplateIsDownloaded(t *testing.T) {
	const name = "debian-13-standard_13.1-2_amd64.tar.zst"
	offer := []pvetest.M{{"package": "debian-13-standard", "section": "system", "template": name, "version": "13.1-2"}}
	v := setup(t)
	d := v.ready(nil)
	v.pve.Set("GET /nodes/pve1/storage/local/content", []pvetest.M{})
	v.pve.Set("GET /nodes/pve1/aplinfo", offer)
	v.pve.Task("POST /nodes/pve1/aplinfo", "UPID:pve1:download", "OK", "start", "1 K 1% 1M", "2 K 5% 1M", "3 K 12.5% 1M", "4 K 100% 1M", "fertig")
	v.containers(&machine{})
	d = v.deploy(d)
	v.wantState(d, store.Success, "done", "")
	v.wantLines(d, "Lade Vorlage "+name+" auf local herunter …", "start", "1 K 1% 1M", "3 K 12.5% 1M", "4 K 100% 1M", "fertig")
	if slices.Contains(v.messages(d), "2 K 5% 1M") {
		t.Error("jede Zeile des Fortschritts im Protokoll")
	}
	if v.pve.Calls("POST /nodes/pve1/lxc")[0].Body.Get("ostemplate") != template {
		t.Error("andere Vorlage")
	}

	for choice, want := range map[string]string{
		"local:vztmpl/weg.tar.zst": "Die Vorlage local:vztmpl/weg.tar.zst ist auf local nicht vorhanden.",
		"download:weg.tar.zst":     "Die Vorlage weg.tar.zst ist im Proxmox-Katalog nicht verfügbar.",
		"":                         "Keine Vorlage 'debian-13-standard' gefunden (pveam update auf dem Node ausführen?).",
	} {
		v := setup(t)
		d := v.ready(doc.Doc{"template": choice})
		v.pve.Set("GET /nodes/pve1/storage/local/content", []pvetest.M{})
		v.wantState(v.deploy(d), store.Failed, "template", want)
	}

	v = setup(t)
	d = v.ready(doc.Doc{"template": "download:" + name}) // it is there already
	v.containers(&machine{})
	v.wantState(v.deploy(d), store.Success, "done", "")
	if len(v.pve.Calls("POST /nodes/pve1/aplinfo")) != 0 {
		t.Error("noch einmal geladen")
	}
}

func TestDeploymentThatTookTooLong(t *testing.T) {
	v := setup(t)
	d := v.deployment(2053, store.Fields{"status": store.Running, "step": "install"})
	v.deployGivenUp(ctx, jobs.Job{Args: doc.Doc{"deploymentId": d.ID}}, jobs.ErrTimeout)
	const late = "Abgebrochen: Das Zeitlimit des Hintergrundprozesses (120 min) wurde überschritten."
	v.wantState(v.reload(d), store.Failed, "install", late)
	v.wantLines(d, late)

	d = v.deployment(2054, store.Fields{"status": store.Running})
	v.deployGivenUp(ctx, jobs.Job{Args: doc.Doc{"deploymentId": d.ID}}, errors.New("Programmfehler"))
	v.wantState(v.reload(d), store.Failed, "validate", "Abgebrochen: Der Hintergrundprozess wurde beendet (Programmfehler).")

	d = v.deployment(2055, pvetest.Finished())
	v.deployGivenUp(ctx, jobs.Job{Args: doc.Doc{"deploymentId": d.ID}}, jobs.ErrTimeout)
	if d = v.reload(d); d.Status != store.Success {
		t.Error("fertiges Deployment geändert")
	}
}

func TestCreateParams(t *testing.T) {
	v := setup(t)
	d := v.deployment(250053, nil)
	const key = "ssh-ed25519 AAAADeployer deployer"
	now := time.Date(2026, 12, 19, 23, 30, 0, 0, time.FixedZone("", 3600))
	d.Spec = d.Spec.With(doc.Doc{"tags": "DNS, home;proxapps bad!tag proxapps-d7", "ssh_keys": "# comment\nssh-ed25519 AAAAUser user@host\r\n\n" + key, "disk": 8, "pool": "apps",
		"net": doc.Doc{"mode": "static", "ip": "192.0.2.53", "prefix": 24, "gateway": "192.0.2.1", "bridge": "vmbr0", "vlan": 250, "firewall": true,
			"dns": "192.0.2.1 192.0.2.2", "searchdomain": "lan.test"}})
	p := createParams(d, store.Secrets{}, template, v.app, key+"\n", now)
	for k, want := range map[string]any{
		"net0":   "name=eth0,bridge=vmbr0,type=veth,tag=250,ip=192.0.2.53/24,gw=192.0.2.1,firewall=1",
		"rootfs": "local-lvm:8", "ostemplate": template, "vmid": 250053, "nameserver": "192.0.2.1 192.0.2.2", "searchdomain": "lan.test",
		"ssh-public-keys": key + "\nssh-ed25519 AAAAUser user@host", "features": "nesting=1", "unprivileged": true, "start": false, "password": "", "pool": "apps",
		"description": "**AdGuard Home**\n\nAusgerollt mit PK95 ProxApps (" + marker(d.ID) + ") am 19.12.2026 22:30 UTC.\n",
	} {
		if p[k] != want {
			t.Errorf("%s: %v statt %v", k, p[k], want)
		}
	}
	if got := ownTags(d, v.app); got != "dns;home;"+Tag+";"+deploymentTag(d.ID)+";adblock" {
		t.Error(got)
	}

	d.Spec = d.Spec.With(doc.Doc{"nesting": false, "tags": "", "ssh_keys": "", "net": doc.Doc{"mode": "dhcp", "bridge": "vmbr0"}})
	p = createParams(d, store.Secrets{RootPassword: "Root1234"}, template, v.app, key, now)
	if p["net0"] != "name=eth0,bridge=vmbr0,type=veth,ip=dhcp" || p["features"] != nil || p["password"] != "Root1234" || p["ssh-public-keys"] != key {
		t.Error(p)
	}
	if got := ownTags(d, v.app); got != Tag+";"+deploymentTag(d.ID)+";dns;adblock" {
		t.Error(got)
	}
}

// ---- whether the app answers -----------------------------------------------------------------

func TestParsePort(t *testing.T) {
	for in, want := range map[string]string{
		"192.0.2.53:21116": "192.0.2.53:21116", " rustdesk.example.com:21116 ": "rustdesk.example.com:21116", "[2001:db8::5]:21116": "[2001:db8::5]:21116",
		"192.0.2.53": "", "192.0.2.53:0": "", "192.0.2.53:70000": "", "http://192.0.2.53:80": "", "{ip}:21116": "",
	} {
		if got := parsePort(in); got != want {
			t.Errorf("%s: %q", in, got)
		}
	}
}

func TestVerify(t *testing.T) {
	v := setup(t)
	var said []string
	check := func(h doc.Doc, timeout time.Duration) error {
		said = nil
		return v.verify(ctx, &catalog.App{Healthcheck: h}, map[string]string{"ip": "127.0.0.1", "PORT": "80"}, timeout, " nach dem Update",
			func(l string) { said = append(said, l) })
	}
	// other answers than 5xx mean that it runs, also a redirect or a login page
	for _, status := range []int{200, 302, 401, 404} {
		v.answers("", status, nil)
		if err := check(doc.Doc{"url": "http://{ip}:{PORT}/x"}, time.Second); err != nil || said[0] != "Prüfe http://127.0.0.1:80/x …" {
			t.Error(status, err, said)
		}
	}
	v.answers("", 503, nil)
	if err := check(doc.Doc{"url": "http://{ip}/"}, 10*time.Millisecond); message(err) != "Dienst unter http://127.0.0.1/ nach dem Update nicht erreichbar (HTTP 503)." {
		t.Error(err)
	}

	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := l.Addr().String()
	if err := check(doc.Doc{"tcp": address}, time.Second); err != nil || !slices.Equal(said, []string{"Prüfe TCP-Port " + address + " …", "Port " + address + " erreichbar – Dienst läuft."}) {
		t.Error(err, said)
	}
	l.Close()
	if err := check(doc.Doc{"tcp": address}, 10*time.Millisecond); message(err) != "Port "+address+" nimmt nach dem Update keine Verbindungen an." {
		t.Error(err)
	}
	v.Probe = probe()
	if err := check(doc.Doc{"url": "http://" + address + "/"}, 10*time.Millisecond); message(err) != "Dienst unter http://"+address+"/ nach dem Update nicht erreichbar (Verbindung abgelehnt)." {
		t.Error(err)
	}
	if err := check(doc.Doc{"tcp": "{ip}"}, time.Second); message(err) != "Ungültige Funktionsprüfung '127.0.0.1' im Katalog." {
		t.Error(err)
	}
	if err := check(nil, time.Second); err != nil || !slices.Equal(said, []string{"Keine Funktionsprüfung definiert."}) {
		t.Error(err, said)
	}
}

// ---- updates ---------------------------------------------------------------------------------

// managed is a container that runs and can be updated: 4 packages, version v0.107.80 and then .81.
func (v *env) managed() (*store.Deployment, *machine) {
	v.t.Helper()
	d := v.deployment(2053, pvetest.Finished())
	d = v.change(d, store.Fields{"app_version": "v0.107.80", "latest_version": "0.107.81", "result": d.Result.With(doc.Doc{"host_keys": []string{"FP1"}})})
	v.pve.Set("GET /nodes/pve1/lxc/2053/config", pvetest.M{"hostname": "adguard", "tags": Tag + ";" + deploymentTag(d.ID) + ";dns"})
	v.pve.Set("GET /nodes/pve1/lxc/2053/status/current", pvetest.M{"status": "running"})
	v.pve.Task("POST /nodes/pve1/lxc/2053/snapshot", "UPID:pve1:snap", "OK", "snapshotting")
	v.pve.Set("GET /nodes/pve1/lxc/2053/snapshot", []pvetest.M{{"name": "current"}})
	v.versions(200, `{"version": "v0.107.81"}`)
	m := v.containers(&machine{print: func(_ int, s remote.Script) {
		switch {
		case strings.Contains(s.Text, "PK95PROXAPPS_OS_COUNT"):
			s.Line("PK95PROXAPPS_OS_COUNT=4")
			s.Line("Setting up libc6 ...")
		case strings.Contains(s.Text, "PK95PROXAPPS_OS_UPDATES"):
			s.Line("PK95PROXAPPS_OS_UPDATES=0")
			s.Line("PK95PROXAPPS_APP_VERSION=v0.107.81")
		default:
			s.Line("Passwort " + pvetest.AppPassword)
		}
	}})
	return d, m
}

func (v *env) versions(status int, body string) {
	v.HTTP = &http.Client{Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: status, Header: http.Header{}, Body: readCloser(body), Request: r}, nil
	})}
}

func (v *env) runUpdate(d *store.Deployment) *store.Run {
	v.t.Helper()
	r := pvetest.Run(v.t, v.Store, d.ID, nil)
	if err := v.updateJob(ctx, jobs.Job{Args: doc.Doc{"updateRunId": r.ID}}); err != nil {
		v.t.Fatal(err)
	}
	return v.reloadRun(r)
}

func (v *env) reloadRun(r *store.Run) *store.Run {
	v.t.Helper()
	r, err := v.Store.Run(ctx, r.ID)
	if err != nil {
		v.t.Fatal(err)
	}
	return r
}

func TestUpdate(t *testing.T) {
	v := setup(t)
	d, m := v.managed()
	old := pvetest.Run(t, v.Store, d.ID, store.Fields{"status": store.Success, "snapshot": "proxapps_upd_20260101_000000", "snapshot_exists": true})
	v.pve.Set("GET /nodes/pve1/lxc/2053/snapshot", []pvetest.M{{"name": "current"}, {"name": "manual-backup"}, {"name": "pk95proxapps_upd_20260401_000000"},
		{"name": "proxapps_upd_20260201_000000"}, {"name": "pk95proxapps_upd_20260301_000000"}, {"name": "proxapps_upd_20260101_000000"}})
	v.pve.Task("DELETE /nodes/pve1/lxc/2053/snapshot/proxapps_upd_20260101_000000", "UPID:pve1:del", "OK")
	v.Store.SetClock(func() time.Time { return time.Date(2026, 12, 19, 2, 0, 0, 0, time.UTC) })
	r := v.runUpdate(d)
	if r.Status != store.Success || r.Step != "done" || r.OSPackages == nil || *r.OSPackages != 4 || r.FromVersion != "v0.107.80" || r.ToVersion != "v0.107.81" ||
		r.Snapshot != "pk95proxapps_upd_20261219_030000" || !r.SnapshotExists || r.Error != "" || r.StartedAt.IsZero() || r.FinishedAt.IsZero() {
		t.Errorf("%+v\n%s", r, strings.Join(v.messages(d), "\n"))
	}
	snap := v.pve.Calls("POST /nodes/pve1/lxc/2053/snapshot")[0].Body
	if snap.Get("snapname") != r.Snapshot || !strings.HasPrefix(snap.Get("description"), "PK95 ProxApps: vor Update #") {
		t.Error(snap)
	}
	// three stay: only the oldest of ours goes, by date whatever the prefix, and never somebody else's
	if del := v.pve.Calls("DELETE "); len(del) != 1 || !strings.HasSuffix(del[0].Path, "/proxapps_upd_20260101_000000") || v.reloadRun(old).SnapshotExists {
		t.Error(del)
	}
	if len(m.scripts) != 3 || m.scripts[0].Text != osScript || m.scripts[1].Text != v.app.UpdateScript || m.scripts[1].Env["ADMIN_PASS"] != pvetest.AppPassword ||
		m.scripts[1].Env["PROXAPPS_IP"] != "192.0.2.53" || m.closed != 2 || m.targets[0].HostKeys[0] != "FP1" || m.targets[0].Timeout != time.Minute {
		t.Error(len(m.scripts), m.closed, m.targets)
	}
	v.wantLines(d, "CT 2053 (adguard) läuft und gehört zu diesem Deployment.", "Snapshot angelegt.", "4 Debian-Paket(e) aktualisiert.", "Passwort ••••••",
		"3 ProxApps-Snapshot(s) behalten (maximal 3).", "✔ Update abgeschlossen – AdGuard Home v0.107.81.", "── Funktionsprüfung")
	for _, l := range v.lines(d)[1:] {
		if l.RunID != r.ID || strings.Contains(l.Message, pvetest.AppPassword) {
			t.Error(l)
		}
	}
	if d = v.reload(d); d.AppVersion != "v0.107.81" || *d.OSUpdates != 0 || HasUpdates(d) {
		t.Error(d.AppVersion)
	}
}

func TestUpdateThatFailsGoesBack(t *testing.T) {
	v := setup(t)
	d, m := v.managed()
	m.exits = []int{0, 1}
	v.pve.Set("POST /nodes/pve1/lxc/2053/snapshot", func(r pvetest.Request) any {
		v.pve.Task("POST /nodes/pve1/lxc/2053/snapshot/"+r.Body.Get("snapname")+"/rollback", "UPID:pve1:back", "OK", "rolling back")
		return "UPID:pve1:snap"
	})
	r := v.runUpdate(d)
	if r.Status != store.RolledBack || r.Error != "App-Update fehlgeschlagen (Exit-Code 1)." || r.FinishedAt.IsZero() {
		t.Error(r.Status, r.Error)
	}
	if back := v.pve.Calls("POST /nodes/pve1/lxc/2053/snapshot/" + r.Snapshot); len(back) != 1 || back[0].Body.Get("start") != "1" {
		t.Error(back)
	}
	v.wantLines(d, "✖ App-Update fehlgeschlagen (Exit-Code 1).", "── Rollback auf "+r.Snapshot, "Auf den Stand vor dem Update zurückgerollt ("+r.Snapshot+").")

	// the rollback fails as well
	v = setup(t)
	d, m = v.managed()
	m.exits = []int{100}
	v.pve.Set("POST /nodes/pve1/lxc/2053/snapshot", func(r pvetest.Request) any {
		v.pve.Task("POST /nodes/pve1/lxc/2053/snapshot/"+r.Body.Get("snapname")+"/rollback", "UPID:pve1:back", "can't lock file")
		return "UPID:pve1:snap"
	})
	r = v.runUpdate(d)
	if r.Status != store.Failed || r.Error != "Aktualisieren der Debian-Pakete fehlgeschlagen (Exit-Code 100). Rollback fehlgeschlagen: can't lock file" {
		t.Error(r.Status, r.Error)
	}
}

// Old snapshots are only tidied up after the update worked: when that fails, the update stays.
func TestUpdateKeepsWorkingWhenTidyingUpFails(t *testing.T) {
	for name, prepare := range map[string]func(*env){
		"list": func(v *env) {
			v.pve.Set("GET /nodes/pve1/lxc/2053/snapshot", pvetest.Answer{Status: 500, Body: `{"data":null}`})
		},
		"delete": func(v *env) {
			v.pve.Set("DELETE /nodes/pve1/lxc/2053/snapshot/proxapps_upd_20260101_000000", pvetest.Answer{Status: 500, Body: `{"data":null}`})
		},
	} {
		t.Run(name, func(t *testing.T) {
			v := setup(t)
			d, _ := v.managed()
			v.pve.Set("GET /nodes/pve1/lxc/2053/snapshot", []pvetest.M{{"name": "current"}, {"name": "proxapps_upd_20260101_000000"},
				{"name": "proxapps_upd_20260201_000000"}, {"name": "proxapps_upd_20260301_000000"}, {"name": "proxapps_upd_20260401_000000"}})
			v.pve.Set("POST /nodes/pve1/lxc/2053/snapshot", func(r pvetest.Request) any {
				v.pve.Task("POST /nodes/pve1/lxc/2053/snapshot/"+r.Body.Get("snapname")+"/rollback", "UPID:pve1:back", "OK")
				return "UPID:pve1:snap"
			})
			prepare(v)
			r := v.runUpdate(d)
			if r.Status != store.Success || r.Error != "" || !r.SnapshotExists || r.ToVersion != "v0.107.81" {
				t.Errorf("%+v\n%s", r, strings.Join(v.messages(d), "\n"))
			}
			if back := v.pve.Calls("POST /nodes/pve1/lxc/2053/snapshot/" + r.Snapshot); len(back) != 0 {
				t.Error("zurückgerollt:", back)
			}
			v.wantLines(d, "✔ Update abgeschlossen – AdGuard Home v0.107.81.")
			if !slices.ContainsFunc(v.messages(d), func(l string) bool { return strings.HasPrefix(l, "Alte Snapshots konnten nicht aufgeräumt werden: ") }) {
				t.Error(v.messages(d))
			}
		})
	}
}

// An update whose time is up halfway goes back to its snapshot, when the settings say so.
func TestAnUpdateThatEndsHalfwayGoesBack(t *testing.T) {
	v := setup(t)
	d, _ := v.managed()
	given := func(step string) *store.Run {
		t.Helper()
		r := pvetest.Run(t, v.Store, d.ID, store.Fields{"status": store.Running, "step": step, "snapshot": "pk95proxapps_upd_" + step, "snapshot_exists": true})
		v.updateGivenUp(ctx, jobs.Job{Args: doc.Doc{"updateRunId": r.ID}}, errors.New("Zeitüberschreitung"))
		return v.reloadRun(r)
	}
	r := given("u_app")
	q := v.queued("RollbackUpdate")
	if r.Status != store.Failed || r.Error != "Update abgebrochen: Zeitüberschreitung." || len(q) != 1 || q[0].Int("updateRunId") != int(r.ID) {
		t.Fatal(r.Status, r.Error, q)
	}
	v.wantLines(d, "Automatischer Rollback auf pk95proxapps_upd_u_app eingeplant.")
	v.pve.Task("POST /nodes/pve1/lxc/2053/snapshot/pk95proxapps_upd_u_app/rollback", "UPID:pve1:back", "OK")
	if err := v.rollbackJob(ctx, jobs.Job{Args: q[0]}); err != nil {
		t.Fatal(err)
	}
	if r = v.reloadRun(r); r.Status != store.RolledBack {
		t.Error(r.Status)
	}
	v.wantLines(d, "Auf den Stand vor Update #"+fmt.Sprint(r.ID)+" zurückgerollt (pk95proxapps_upd_u_app).")
	if _, err := v.Store.DB.Exec(`DELETE FROM jobs`); err != nil {
		t.Fatal(err)
	}

	// the update had worked already, or had not touched anything yet: it stays
	for _, step := range []string{"u_cleanup", "u_check"} {
		if r := given(step); r.Status != store.Failed || len(v.queued("RollbackUpdate")) != 0 {
			t.Error(step, r.Status, v.queued("RollbackUpdate"))
		}
	}
	// the settings do not want it
	v.set(func(s *store.Settings) { s.AutoRollback = false }, "auto_rollback")
	if given("u_os"); len(v.queued("RollbackUpdate")) != 0 {
		t.Error(v.queued("RollbackUpdate"))
	}
}

// Proxmox cannot take a snapshot of a container with a folder of the host in it: the update says so and
// does not begin.
func TestUpdateOfAContainerWithAHostFolder(t *testing.T) {
	v := setup(t)
	d, m := v.managed()
	v.pve.Set("GET /nodes/pve1/lxc/2053/config", pvetest.M{"hostname": "adguard", "tags": Tag + ";" + deploymentTag(d.ID),
		"rootfs": "local-lvm:vm-2053-disk-0,size=4G", "mp1": "/dev/sdb1,mp=/backup", "mp0": "/mnt/media,mp=/srv/media",
		"mp2": "local-lvm:vm-2053-disk-1,mp=/data,size=8G"})
	r := v.runUpdate(d)
	if r.Status != store.Failed || len(v.pve.Calls("POST ")) != 0 || len(m.scripts) != 0 ||
		r.Error != "Proxmox kann von Container 2053 keinen Snapshot anlegen, weil Ordner direkt vom Proxmox-Host eingehängt sind "+
			"(mp0: /mnt/media, mp1: /dev/sdb1). Das Update wurde deshalb nicht begonnen, der Container ist unverändert. Ohne Snapshot "+
			"aktualisiert PK95 ProxApps, wenn „Snapshot vor Updates“ in den Einstellungen abgeschaltet ist – bei einem Fehler gibt es dann aber kein Zurückrollen." {
		t.Error(r.Status, r.Error, m.scripts)
	}
	// without the snapshot it runs
	v.set(func(s *store.Settings) { s.SnapshotBeforeUpdate = false }, "snapshot_before_update")
	if r = v.runUpdate(d); r.Status != store.Success {
		t.Error(r.Status, r.Error)
	}

	// a storage without snapshots: said in German as well
	v = setup(t)
	d, _ = v.managed()
	v.pve.Task("POST /nodes/pve1/lxc/2053/snapshot", "UPID:pve1:snap", "snapshot feature is not available")
	if r = v.runUpdate(d); r.Status != store.Failed ||
		r.Error != "Snapshot fehlgeschlagen: Ein Speicher von Container 2053 kann keine Snapshots (snapshot feature is not available). Das Update wurde nicht begonnen." {
		t.Error(r.Error)
	}
}

func TestUpdateWithoutSnapshot(t *testing.T) {
	v := setup(t)
	d, m := v.managed()
	m.exits = []int{0, 2}
	v.set(func(s *store.Settings) { s.SnapshotBeforeUpdate = false }, "snapshot_before_update")
	r := v.runUpdate(d)
	if r.Status != store.Failed || r.Snapshot != "" || len(v.pve.Calls("POST ")) != 0 {
		t.Error(r.Status, r.Snapshot)
	}
	v.wantLines(d, "Snapshot vor Updates ist in den Einstellungen abgeschaltet.")

	// the snapshot itself fails: nothing is touched
	v = setup(t)
	d, m = v.managed()
	v.pve.Task("POST /nodes/pve1/lxc/2053/snapshot", "UPID:pve1:snap", "no space left")
	if r = v.runUpdate(d); r.Status != store.Failed || r.Error != "Snapshot fehlgeschlagen: no space left" || len(m.targets) != 0 {
		t.Error(r.Status, r.Error, m.targets)
	}
}

func TestUpdateOnlyOfOurRunningContainer(t *testing.T) {
	for want, prepare := range map[string]func(*env, *store.Deployment) *store.Deployment{
		"gehört nicht (mehr) erkennbar zu diesem Deployment": func(v *env, d *store.Deployment) *store.Deployment {
			v.pve.Set("GET /nodes/pve1/lxc/2053/config", pvetest.M{"hostname": "adguard", "tags": Tag + ";dns"})
			return d
		},
		"Container 2053 läuft nicht – bitte zuerst starten.": func(v *env, d *store.Deployment) *store.Deployment {
			v.pve.Set("GET /nodes/pve1/lxc/2053/status/current", pvetest.M{"status": "stopped"})
			return d
		},
		"Dieses Deployment hat keinen verwalteten Container (mehr).": func(v *env, d *store.Deployment) *store.Deployment {
			return v.change(d, store.Fields{"status": store.Removed})
		},
		noAddress: func(v *env, d *store.Deployment) *store.Deployment { return v.change(d, store.Fields{"ip": nil}) },
	} {
		v := setup(t)
		d, m := v.managed()
		r := v.runUpdate(prepare(v, d))
		if r.Status != store.Failed || r.Step != "u_check" || !strings.Contains(r.Error, want) || len(v.pve.Calls("POST ")) != 0 || len(m.targets) != 0 {
			t.Errorf("%s: %s %q", want, r.Status, r.Error)
		}
	}
}

func TestUpdateRunsOnce(t *testing.T) {
	v := setup(t)
	d, m := v.managed()
	r := pvetest.Run(t, v.Store, d.ID, store.Fields{"status": store.Running})
	if err := v.updateJob(ctx, jobs.Job{Args: doc.Doc{"updateRunId": r.ID}}); err != nil || v.reloadRun(r).Status != store.Running || len(m.targets) != 0 {
		t.Error(err)
	}
	v.updateGivenUp(ctx, jobs.Job{Args: doc.Doc{"updateRunId": r.ID}}, jobs.ErrTimeout)
	const late = "Update abgebrochen: Zeitüberschreitung des Hintergrundprozesses."
	if r = v.reloadRun(r); r.Status != store.Failed || r.Error != late || r.FinishedAt.IsZero() {
		t.Error(r.Status, r.Error)
	}
	v.wantLines(d, late)
	if err := v.updateJob(ctx, jobs.Job{Args: doc.Doc{"updateRunId": 999}}); err != nil {
		t.Error("gelöschter Lauf:", err)
	}
}

func TestRollbackJob(t *testing.T) {
	v := setup(t)
	d, _ := v.managed()
	const name = "pk95proxapps_upd_20261108_030000"
	r := pvetest.Run(t, v.Store, d.ID, store.Fields{"status": store.Success, "snapshot": name, "snapshot_exists": true, "finished_at": "2026-11-08 03:05:00"})
	job := jobs.Job{Args: doc.Doc{"updateRunId": r.ID}}
	v.pve.Task("POST /nodes/pve1/lxc/2053/snapshot/"+name+"/rollback", "UPID:pve1:back", "can't lock file")
	if err := v.rollbackJob(ctx, job); err != nil || v.reloadRun(r).Status != store.Success {
		t.Error("nach einem Fehler bleibt der Zustand:", err)
	}
	v.wantLines(d, "✖ Rollback fehlgeschlagen: can't lock file")

	v.pve.Task("POST /nodes/pve1/lxc/2053/snapshot/"+name+"/rollback", "UPID:pve1:back", "OK")
	if err := v.rollbackJob(ctx, job); err != nil {
		t.Fatal(err)
	}
	now := v.reloadRun(r)
	if now.Status != store.RolledBack || !now.FinishedAt.Equal(r.FinishedAt.Time) || v.reload(d).CheckedAt.IsZero() {
		t.Error(now.Status, now.FinishedAt)
	}
	v.wantLines(d, "Auf den Stand vor Update #1 zurückgerollt ("+name+").")

	// never a container of somebody else
	v.pve.Set("GET /nodes/pve1/lxc/2053/config", pvetest.M{"hostname": "other"})
	n := len(v.pve.Calls("POST "))
	if err := v.rollbackJob(ctx, job); err != nil || len(v.pve.Calls("POST ")) != n {
		t.Error("fremden Container zurückgerollt", err)
	}
}

// ---- versions --------------------------------------------------------------------------------

// A container with DHCP may have another address than when it was rolled out: ProxApps follows it.
func TestTheAddressFollowsDHCP(t *testing.T) {
	v := setup(t)
	d, m := v.managed()
	v.pve.Set("GET /nodes/pve1/lxc/2053/interfaces", []pvetest.M{{"name": "lo", "inet": "127.0.0.1/8"}, {"name": "eth0", "inet": "192.0.2.77/24"}})
	if err := v.lookForUpdates(ctx, d); err != nil {
		t.Fatal(err)
	}
	if d = v.reload(d); d.IP != "192.0.2.53" || len(v.pve.Calls("GET /nodes/pve1/lxc/2053/interfaces")) != 0 {
		t.Error("feste Adresse geändert:", d.IP)
	}

	d = v.change(d, store.Fields{"spec": d.Spec.With(doc.Doc{"net": doc.Doc{"mode": "dhcp"}})})
	if err := v.lookForUpdates(ctx, d); err != nil {
		t.Fatal(err)
	}
	if d = v.reload(d); d.IP != "192.0.2.77" || d.Result.Str("url") != "http://192.0.2.77:80/" || m.targets[len(m.targets)-1].Address != "192.0.2.77:22" {
		t.Error(d.IP, d.Result.Str("url"), m.targets)
	}
	v.wantLines(d, "Neue DHCP-Adresse von Container 2053: 192.0.2.77 (vorher 192.0.2.53).")

	// only the container's own network card counts: Docker's bridges have addresses as well
	v.pve.Set("GET /nodes/pve1/lxc/2053/interfaces", []pvetest.M{{"name": "lo", "inet": "127.0.0.1/8"}, {"name": "docker0", "inet": "198.51.100.1/24"},
		{"name": "br-1a2b3c", "inet": "198.51.100.129/25"}, {"name": "eth0"}})
	if err := v.lookForUpdates(ctx, d); err != nil || v.reload(d).IP != "192.0.2.77" {
		t.Error("Adresse einer Docker-Bridge übernommen:", v.reload(d).IP, err)
	}

	// no answer: the known address stays
	v.pve.Set("GET /nodes/pve1/lxc/2053/interfaces", pvetest.Answer{Status: 500, Body: `{"data":null}`})
	if err := v.lookForUpdates(ctx, d); err != nil || v.reload(d).IP != "192.0.2.77" {
		t.Error(err)
	}
}

// After a new deployer key, ProxApps still signs in with the old one and gives every container the new one.
// When all have it, the old one goes.
func TestANewKeyReachesTheContainers(t *testing.T) {
	v := setup(t)
	d, m := v.managed()
	first, err := v.Key.Signer()
	if err != nil {
		t.Fatal(err)
	}
	other := v.deployment(2054, pvetest.Finished()) // a container not reached yet
	if err := v.Key.Regenerate(); err != nil {
		t.Fatal(err)
	}
	now, _ := v.Key.Signer()
	if err := v.lookForUpdates(ctx, d); err != nil {
		t.Fatal(err)
	}
	last := m.targets[len(m.targets)-1]
	if last.Signer == nil || public(last.Signer) != public(now) || len(last.Older) != 1 || public(last.Older[0]) != public(first) {
		t.Fatal(last)
	}
	s := m.scripts[0]
	if s.Text != keySwitch || s.Env["PK95PROXAPPS_NEW_KEY"] != public(now) ||
		s.Env["PK95PROXAPPS_OLD_KEYS"] != base64.StdEncoding.EncodeToString(first.PublicKey().Marshal()) {
		t.Fatal(s.Text, s.Env)
	}
	if d = v.reload(d); d.Result.Str("deployer_key") != ssh.FingerprintSHA256(now.PublicKey()) {
		t.Error(d.Result)
	}
	v.wantLines(d, "Der Container hat jetzt den neuen Deployer-Schlüssel.")
	if old, _ := v.Key.Retired(); len(old) != 1 {
		t.Error("alter Schlüssel zu früh gelöscht:", old)
	}

	// the other container is removed: nobody needs the old key any more
	v.change(other, store.Fields{"result": other.Result.With(doc.Doc{"container_removed": true})})
	if err := v.lookForUpdates(ctx, d); err != nil {
		t.Fatal(err)
	}
	if old, _ := v.Key.Retired(); len(old) != 0 {
		t.Error("alter Schlüssel noch da")
	}
	n := len(m.scripts)
	if err := v.lookForUpdates(ctx, d); err != nil || len(m.scripts) != n+1 || m.scripts[n].Text == keySwitch {
		t.Error("ohne alten Schlüssel kein Wechsel mehr", err)
	}
}

// The snapshot of an update is taken before the container gets the new key: going back to it brings the old
// key back. ProxApps notes that, and keeps the old pair while such a snapshot exists.
func TestARollbackBringsTheOldKeyBack(t *testing.T) {
	v := setup(t)
	d, m := v.managed()
	if _, err := v.Key.Signer(); err != nil { // the pair the container was rolled out with
		t.Fatal(err)
	}
	if err := v.Key.Regenerate(); err != nil {
		t.Fatal(err)
	}
	m.exits = []int{0, 0, 1} // the key, the Debian packages, the app update fails
	v.pve.Set("POST /nodes/pve1/lxc/2053/snapshot", func(r pvetest.Request) any {
		v.pve.Task("POST /nodes/pve1/lxc/2053/snapshot/"+r.Body.Get("snapname")+"/rollback", "UPID:pve1:back", "OK")
		return "UPID:pve1:snap"
	})
	r := v.runUpdate(d)
	if r.Status != store.RolledBack || m.scripts[0].Text != keySwitch {
		t.Fatal(r.Status, r.Error)
	}
	if d = v.reload(d); d.Result.Str("deployer_key") != "" {
		t.Error("nach dem Rollback gilt der neue Schlüssel noch als übertragen")
	}
	if old, _ := v.Key.Retired(); len(old) != 1 {
		t.Fatal("alter Schlüssel gelöscht, obwohl der Container ihn wieder hat")
	}

	// moved again, the snapshot from before still keeps the old pair; without it the pair goes
	m.exits, m.scripts = nil, nil
	if err := v.lookForUpdates(ctx, d); err != nil || v.reload(d).Result.Str("deployer_key") == "" {
		t.Fatal(err)
	}
	if old, _ := v.Key.Retired(); len(old) != 1 {
		t.Error("alter Schlüssel gelöscht, obwohl ein Snapshot von vorher da ist")
	}
	if err := v.Store.SnapshotGone(ctx, d.ID, r.Snapshot); err != nil {
		t.Fatal(err)
	}
	if err := v.lookForUpdates(ctx, d); err != nil {
		t.Fatal(err)
	}
	if old, _ := v.Key.Retired(); len(old) != 0 {
		t.Error("alter Schlüssel bleibt ohne Grund")
	}
}

// The switch in authorized_keys, run with bash and awk on a copy.
func TestKeySwitchScript(t *testing.T) {
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("ohne bash")
	}
	home := t.TempDir()
	file := filepath.Join(home, ".ssh", "authorized_keys")
	run := func(before, newKey, old string) string {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, []byte(before), 0o644); err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command("bash", "-euo", "pipefail", "-c", strings.ReplaceAll(keySwitch, "/root", home))
		cmd.Env = append(os.Environ(), "PK95PROXAPPS_NEW_KEY="+newKey, "PK95PROXAPPS_OLD_KEYS="+old)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatal(string(out), err)
		}
		if info, err := os.Stat(file); err != nil || info.Mode().Perm() != 0o600 {
			t.Error(info.Mode(), err)
		}
		raw, _ := os.ReadFile(file)
		return string(raw)
	}
	const mine, oldest, old, newKey = "ssh-rsa MINE me@laptop", "ssh-ed25519 OLDEST pk95proxapps-deployer",
		"ssh-ed25519 OLD pk95proxapps-deployer", "ssh-ed25519 NEW pk95proxapps-deployer"
	if got := run(mine+"\n"+old+"\n"+oldest, newKey, "OLD OLDEST"); got != mine+"\n"+newKey+"\n" {
		t.Errorf("%q", got)
	}
	// twice is like once, and a key with options before it goes as well
	if got := run(mine+"\n"+newKey+"\nfrom=\"192.0.2.1\" "+old+"\n", newKey, "OLD"); got != mine+"\n"+newKey+"\n" {
		t.Errorf("%q", got)
	}
	if err := os.RemoveAll(filepath.Join(home, ".ssh")); err != nil {
		t.Fatal(err)
	}
	if got := run("", newKey, "OLD"); got != newKey+"\n" {
		t.Errorf("%q", got)
	}
}

func TestLookForUpdates(t *testing.T) {
	v := setup(t)
	d, m := v.managed()
	v.versions(200, `{"version": "v0.107.82"}`)
	m.print = func(_ int, s remote.Script) {
		if !strings.Contains(s.Text, "AdGuardHome --version") {
			t.Error(s.Text)
		}
		s.Line("PK95PROXAPPS_OS_UPDATES=7")
		s.Line("PK95PROXAPPS_APP_VERSION=v0.107.79")
	}
	if err := v.lookForUpdates(ctx, d); err != nil {
		t.Fatal(err)
	}
	if d.AppVersion != "v0.107.79" || d.Latest != "0.107.82" || *d.OSUpdates != 7 || d.CheckError != "" || d.CheckedAt.IsZero() || !AppUpdate(d) {
		t.Errorf("%+v", d)
	}
	if m.targets[0].Timeout != 30*time.Second || m.targets[0].HostKeys[0] != "FP1" || m.scripts[0].Timeout != 5*time.Minute {
		t.Error(m.targets)
	}

	m.print = func(_ int, s remote.Script) { s.Line("PK95PROXAPPS_APT_ERROR=1"); s.Line("PK95PROXAPPS_APP_VERSION=") }
	if err := v.lookForUpdates(ctx, d); err != nil || d.CheckError != "apt-get update meldete Fehler – die Paketanzahl kann veraltet sein." || d.AppVersion != "v0.107.79" {
		t.Error(err, d.CheckError, d.AppVersion)
	}
}

func TestProblemsWhileLookingAreKept(t *testing.T) {
	v := setup(t)
	d, _ := v.managed()
	v.versions(503, "down")
	v.pve.Set("GET /nodes/pve1/lxc/2053/status/current", pvetest.M{"status": "stopped"})
	if err := v.lookForUpdates(ctx, d); err != nil ||
		d.CheckError != "Neueste Version nicht ermittelbar: HTTP 503 Container 2053 läuft nicht – Prüfung übersprungen." || d.Latest != "0.107.81" {
		t.Error(err, d.CheckError)
	}
	d = v.change(d, store.Fields{"app_id": "weg"})
	if err := v.lookForUpdates(ctx, d); err != nil || !strings.HasPrefix(d.CheckError, "App 'weg' ist nicht (mehr) im Katalog. ") {
		t.Error(err, d.CheckError)
	}
}

func TestLatestVersion(t *testing.T) {
	v := setup(t)
	for _, c := range []struct{ key, body, want string }{
		{"tag_name", `{"tag_name": "v17.0.2"}`, "17.0.2"},
		{"tag_name", `{"tag_name": "version/2026.8.6"}`, "2026.8.6"},
		{"0.name", `[{"name": "Forgejo 12.4"}]`, "12.4"},
		{"a.b", `{"a": {"b": 26.09}}`, "26.09"},
		{"", `" v26.09.3 "`, "26.09.3"},
		{"x", `{"x": "latest"}`, "latest"}, // without digits it stays as it is
		{"x", `{"x": {"y": 1}}`, ""},
		{"x.y.z", `{"x": 1}`, ""},
		{"5", `[1]`, ""},
		{"x", `{"x": "` + strings.Repeat("1", 80) + `"}`, strings.Repeat("1", 64)},
	} {
		v.versions(200, c.body)
		if got, err := v.latestVersion(ctx, &catalog.App{LatestURL: "https://versions.example.com/", LatestKey: c.key}); got != c.want || err != nil {
			t.Errorf("%s: %q %v", c.body, got, err)
		}
	}
	v.versions(200, "<html>")
	if _, err := v.latestVersion(ctx, &catalog.App{LatestURL: "https://versions.example.com/"}); message(err) != "die Antwort ist kein JSON" {
		t.Error(err)
	}
}

func TestCancelWaitsForTheTaskThatCreates(t *testing.T) {
	v := setup(t)
	d := v.ready(nil)
	const status = "GET /nodes/pve1/tasks/UPID:pve1:create/status"
	asked := 0
	v.pve.Set(status, func(pvetest.Request) any {
		if asked++; asked == 1 {
			v.change(d, store.Fields{"cancel_requested": true})
			return pvetest.M{"status": "running"}
		}
		return pvetest.M{"status": "stopped", "exitstatus": "OK"}
	})
	d = v.deploy(d)
	v.wantState(d, store.Cancelled, "create", "Vom Benutzer abgebrochen.")
	if asked < 2 || !d.Result.Bool("container_created") || len(v.pve.Calls("PUT /nodes/pve1/lxc/2053/config")) != 1 {
		t.Error(asked, d.Result, v.pve.Calls("PUT "))
	}
}

func TestAutomaticUpdates(t *testing.T) {
	v := setup(t)
	d, _ := v.managed()
	v.versions(200, `{"version": "v0.107.82"}`)
	berlin, err := time.LoadLocation("Europe/Berlin")
	if err != nil {
		t.Fatal(err)
	}
	runs := func(day, hour, minute int) int {
		t.Helper()
		v.Store.SetClock(func() time.Time { return time.Date(2026, 7, day, hour, minute, 30, 0, berlin) })
		if err := v.AutoUpdate(ctx); err != nil {
			t.Fatal(err)
		}
		return len(v.queued("RunUpdate"))
	}
	set := func(on bool) {
		v.set(func(s *store.Settings) { s.AutoUpdateEnabled, s.AutoUpdateTime = on, "03:00" }, "auto_update_enabled", "auto_update_time")
	}
	set(false)
	if n := runs(1, 3, 0); n != 0 {
		t.Error("ausgeschaltet:", n)
	}
	set(true)
	if n := runs(1, 2, 59) + runs(1, 3, 1); n != 0 {
		t.Error("andere Minute:", n)
	}
	if n := runs(1, 3, 0); n != 1 {
		t.Error("in der Minute:", n)
	}
	runs1, err := v.Store.Runs(ctx, d.ID, 5)
	if err != nil || len(runs1) != 1 || runs1[0].Trigger != "schedule" || runs1[0].Status != store.Queued {
		t.Fatalf("%+v %v", runs1, err)
	}
	// nothing is under way any more, but today had its turn
	if err := v.Store.SetRun(ctx, runs1[0].ID, store.Fields{"status": store.Success}); err != nil {
		t.Fatal(err)
	}
	if n := runs(1, 3, 0); n != 1 {
		t.Error("zweimal am selben Tag:", n)
	}
	if n := runs(2, 3, 0); n != 2 {
		t.Error("am nächsten Tag:", n)
	}
}

func TestVersionIsAskedWhereTheCatalogSays(t *testing.T) {
	v := setup(t)
	var asked []string
	v.HTTP = &http.Client{Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
		asked = append(asked, r.URL.Host)
		return &http.Response{StatusCode: 200, Header: http.Header{}, Body: readCloser(`{"version":"v1"}`), Request: r}, nil
	})}
	if _, err := v.latestVersion(ctx, v.app); err != nil || !slices.Equal(asked, []string{"static.adtidy.org"}) {
		t.Error(asked, err)
	}
}
