package engine

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"maps"
	"net/http"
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
	"pk95proxapps/internal/jobs"
	"pk95proxapps/internal/proxmox"
	"pk95proxapps/internal/pvetest"
	"pk95proxapps/internal/store"
)

var ctx = context.Background()

const coreToken = "core-token-0123456789-abcdefghijklmnopqrstuvwxyz"

type env struct {
	*Engine
	t    *testing.T
	pve  *pvetest.Cluster
	conn *store.Connection
	log  *syncBuffer
	app  *catalog.App
}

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

// setup is an engine with the cluster of pvetest; nobody answers a ping.
func setup(t *testing.T) *env {
	t.Helper()
	s, buf := pvetest.Store(t), &syncBuffer{}
	log := slog.New(slog.NewTextHandler(buf, nil))
	e := New(s, jobs.New(s, log), catalog.New(os.DirFS("../../catalog"), false),
		&config.Config{SSHKey: filepath.Join(t.TempDir(), "ssh", "id_ed25519"), DeployBudget: time.Hour}, log)
	v := &env{Engine: e, t: t, pve: pvetest.New(), log: buf}
	e.Transport = v.pve
	e.Ping = func(context.Context, string) bool { return false }
	e.Inspect = func(_ context.Context, url string) (proxmox.Certificate, error) {
		address, err := proxmox.NormalizeURL(url)
		return proxmox.Certificate{URL: address, Fingerprint: pvetest.Fingerprint, Pin: v.conn.Pin}, err
	}
	v.conn, v.app = pvetest.Connection(t, s), e.Catalog.Get("adguard-home")
	t.Cleanup(func() {
		e.Wait()
		for _, secret := range []string{pvetest.TokenSecret, pvetest.RootPassword, pvetest.AppPassword, coreToken} {
			if strings.Contains(buf.String(), secret) {
				t.Errorf("Geheimnis im Log: %s", buf.String())
			}
		}
	})
	return v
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

// queued are the waiting jobs of a kind.
func (v *env) queued(kind string) []doc.Doc {
	v.t.Helper()
	waiting, _, err := v.Jobs.All(ctx)
	if err != nil {
		v.t.Fatal(err)
	}
	var out []doc.Doc
	for _, j := range waiting {
		if j.Kind == kind {
			out = append(out, j.Args)
		}
	}
	return out
}

func (v *env) set(change func(*store.Settings), keys ...string) {
	v.t.Helper()
	s, err := v.Store.Settings(ctx)
	if err != nil {
		v.t.Fatal(err)
	}
	change(&s)
	if err := v.Store.SaveSettings(ctx, s, keys...); err != nil {
		v.t.Fatal(err)
	}
}

// core makes the engine run under a PK95 Core that answers with handler.
func (v *env) core(answer func(*http.Request) (int, string)) {
	v.Config.Core, v.Config.CoreURL, v.Config.CoreToken = true, "http://core.test", coreToken
	v.HTTP = &http.Client{Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
		status, body := answer(r)
		if status == 0 {
			return nil, errors.New("keine Antwort")
		}
		return &http.Response{StatusCode: status, Header: http.Header{}, Body: readCloser(body), Request: r}, nil
	})}
}

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

type body struct{ *strings.Reader }

func (body) Close() error      { return nil }
func readCloser(v string) body { return body{strings.NewReader(v)} }
func message(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

func conflict(t *testing.T, err error, want string) {
	t.Helper()
	var c *Conflict
	if !errors.As(err, &c) || c.Message != want {
		t.Errorf("%v statt %q", err, want)
	}
}

func fieldErrors(t *testing.T, err error) map[string]string {
	t.Helper()
	var i *Invalid
	if err != nil && !errors.As(err, &i) {
		t.Fatal(err)
	}
	if i == nil {
		return map[string]string{}
	}
	return i.Fields
}

func same(t *testing.T, got, want map[string]string) {
	t.Helper()
	if !maps.Equal(got, want) {
		t.Errorf("%v\nstatt %v", got, want)
	}
}

// ---- addresses -------------------------------------------------------------------------------

func TestUsedIPs(t *testing.T) {
	v := setup(t)
	v.deployment(555, store.Fields{"status": store.Running, "hostname": "neu", "ip": "192.0.2.30"})
	v.deployment(556, store.Fields{"status": store.Failed, "ip": "192.0.2.31"})
	c, err := v.client(v.conn, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	used, err := v.usedIPs(ctx, c, v.conn.ID, true)
	if err != nil {
		t.Fatal(err)
	}
	same(t, used, map[string]string{"192.0.2.20": "101 dns", "192.0.2.21": "102 vm", "192.0.2.30": "555 neu (in Arbeit)"})

	// asked again soon: from memory, unless somebody needs it fresh
	n := len(v.pve.Calls("GET "))
	if _, err := v.usedIPs(ctx, c, v.conn.ID, false); err != nil || len(v.pve.Calls("GET ")) != n {
		t.Error("nicht aus dem Speicher", err)
	}
	if _, err := v.usedIPs(ctx, c, v.conn.ID, true); err != nil || len(v.pve.Calls("GET ")) == n {
		t.Error("nicht neu gelesen", err)
	}
}

func TestSuggestIP(t *testing.T) {
	v := setup(t)
	p := pvetest.Profile(t, v.Store, func(p *store.Profile) {
		p.Gateway, p.PoolStart, p.PoolEnd, p.VMIDPattern = "192.0.2.19", "192.0.2.19", "192.0.2.40", "1{o4}"
	})
	c, err := v.client(v.conn, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	// .19 is the gateway, .20 has CT 101, .21 has VM 102
	if ip, err := v.suggestIP(ctx, c, v.conn.ID, p, store.Defaults()); ip != "192.0.2.22" || err != nil {
		t.Error(ip, err)
	}
	// an address whose VMID is taken is no use
	p.VMIDPattern, p.PoolStart = "{o4:03}", "192.0.2.99"
	p.PoolEnd = "192.0.2.110"
	if ip, err := v.suggestIP(ctx, c, v.conn.ID, p, store.Defaults()); ip != "192.0.2.99" || err != nil {
		t.Error(ip, err)
	}
	p.PoolStart = "192.0.2.101"
	if ip, err := v.suggestIP(ctx, c, v.conn.ID, p, store.Defaults()); ip != "192.0.2.103" || err != nil {
		t.Error(ip, err)
	}
	// hosts Proxmox does not know answer a ping
	v.Ping = func(_ context.Context, ip string) bool { return ip < "192.0.2.107" }
	if ip, err := v.suggestIP(ctx, c, v.conn.ID, p, store.Defaults()); ip != "192.0.2.107" || err != nil {
		t.Error(ip, err)
	}
	v.Ping = func(context.Context, string) bool { return true }
	if ip, err := v.suggestIP(ctx, c, v.conn.ID, p, store.Defaults()); ip != "" || err != nil {
		t.Error(ip, err)
	}
}

func TestSuggestVMID(t *testing.T) {
	v := setup(t)
	c, err := v.client(v.conn, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	p := &store.Profile{VLAN: 250, VMIDPattern: "{vlan}{o4:03}"}
	if id, err := v.suggestVMID(ctx, c, p, store.Defaults(), "198.51.100.89", 0); id != 250089 || err != nil {
		t.Error(id, err)
	}
	s := store.Defaults()
	s.VMIDMin = 101
	v.deployment(103, nil)
	// 101 and 102 exist in Proxmox, 103 is being deployed
	if id, err := v.suggestVMID(ctx, c, nil, s, "", 0); id != 104 || err != nil {
		t.Error(id, err)
	}
	s.VMIDMax = 102 // nothing left: the one Proxmox suggests
	if id, err := v.suggestVMID(ctx, c, nil, s, "", 0); id != 103 || err != nil {
		t.Error(id, err)
	}
}

// ---- deploy form -----------------------------------------------------------------------------

func (v *env) input(change doc.Doc) *Form {
	params := doc.Doc{"ADMIN_USER": "admin", "ADMIN_PASS": "", "WEB_PORT": "80"}
	for k, x := range change {
		if key, ok := strings.CutPrefix(k, "param_"); ok {
			params[key] = x
		}
	}
	return ReadForm(v.app, doc.Doc{
		"connection_id": v.conn.ID, "node": "pve1", "hostname": "AdGuard", "vmid": "2053", "cores": "1", "memory": "512", "swap": "512",
		"disk": "4", "rootfs_storage": "local-lvm", "template_storage": "local", "template": "", "profile_id": nil, "net_mode": "static",
		"ip": "192.0.2.53", "prefix": "24", "gateway": "192.0.2.1", "bridge": "vmbr0", "vlan": "", "dns": "192.0.2.1, 2001:db8::1",
		"searchdomain": "lan.test", "firewall": "1", "unprivileged": "1", "nesting": "on", "onboot": true, "tags": "pk95proxapps",
		"root_password": "", "ssh_keys": "", "apt_upgrade": "1", "destroy_on_failure": "", "params": params}.With(change))
}

func (v *env) wrong(change doc.Doc) map[string]string {
	v.t.Helper()
	_, wrong, err := v.check(ctx, v.app, v.input(change))
	if err != nil {
		v.t.Fatal(err)
	}
	return wrong
}

func TestCheckBuildsTheSpec(t *testing.T) {
	v := setup(t)
	p, wrong, err := v.check(ctx, v.app, v.input(nil))
	if err != nil || len(wrong) > 0 {
		t.Fatal(wrong, err)
	}
	want := doc.Doc{"app_id": "adguard-home", "node": "pve1", "vmid": 2053, "hostname": "adguard", "cores": 1, "memory": 512, "swap": 512, "disk": 4,
		"rootfs_storage": "local-lvm", "template_storage": "local", "template": "", "profile_id": nil,
		"net": doc.Doc{"mode": "static", "ip": "192.0.2.53", "prefix": 24, "gateway": "192.0.2.1", "bridge": "vmbr0", "vlan": nil,
			"dns": "192.0.2.1 2001:db8::1", "searchdomain": "lan.test", "firewall": true},
		"unprivileged": true, "nesting": true, "onboot": true, "tags": "pk95proxapps", "ssh_keys": "", "apt_upgrade": true,
		"destroy_on_failure": false, "timezone": "Europe/Berlin", "pool": nil, "params": doc.Doc{"ADMIN_USER": "admin", "WEB_PORT": "80"},
		"subdomain": "adguard", "proxy": true, "domain": ""}
	delete(want, "subdomain") // depends on the form
	got := p.spec.With(nil)
	for _, k := range []string{"subdomain", "proxy", "domain"} {
		delete(got, k)
		delete(want, k)
	}
	a, _ := got.JSON()
	b, _ := want.JSON()
	if a != b {
		t.Errorf("%s\nstatt %s", a, b)
	}
	pw := p.secrets.Params["ADMIN_PASS"]
	if len(pw) != 20 || !strings.ContainsAny(pw, "abcdefghijklmnopqrstuvwxyz") || !strings.ContainsAny(pw, "0123456789") || !strings.ContainsAny(pw, "ABCDEFGHIJKLMNOPQRSTUVWXYZ") || p.secrets.RootPassword != "" {
		t.Error("erzeugtes Passwort:", len(pw))
	}
}

func TestCheckWithDHCP(t *testing.T) {
	v := setup(t)
	p, wrong, err := v.check(ctx, v.app, v.input(doc.Doc{"net_mode": "dhcp", "ip": "garbage", "prefix": "", "gateway": "x",
		"root_password": "Root12345", "vmid": "250053", "param_ADMIN_USER": "chef", "param_ADMIN_PASS": "LongEnough1", "param_WEB_PORT": 8080}))
	if err != nil || len(wrong) > 0 {
		t.Fatal(wrong, err)
	}
	net := p.spec.Sub("net")
	if net["ip"] != nil || net["gateway"] != nil || net["prefix"] != 24 || p.spec.Sub("params").Str("WEB_PORT") != "8080" || p.spec.Sub("params").Str("ADMIN_USER") != "chef" ||
		p.secrets.RootPassword != "Root12345" || p.secrets.Params["ADMIN_PASS"] != "LongEnough1" {
		t.Error(p.spec)
	}
}

func TestCheckOfTheFields(t *testing.T) {
	v := setup(t)
	same(t, v.wrong(doc.Doc{"hostname": "-bad", "vmid": "42", "cores": "0", "memory": "x", "disk": "70000", "root_password": "abc",
		"ssh_keys": "ssh-ed25519 AAAA ok\nnot a key", "bridge": "vmbr 0", "vlan": "5000", "gateway": "198.51.100.1", "dns": "192.0.2.1 nope",
		"searchdomain": "bad_domain", "param_ADMIN_USER": "bad user", "param_ADMIN_PASS": "short", "param_WEB_PORT": "70000"}), map[string]string{
		"hostname":         "Gültiger Hostname: Buchstaben, Ziffern und Bindestriche.",
		"vmid":             "VMID zwischen 100 und 999999999.",
		"cores":            "Wert zwischen 1 und 512.",
		"memory":           "Wert zwischen 64 und 4194304.",
		"disk":             "Wert zwischen 1 und 65536.",
		"root_password":    "Mindestens 5 Zeichen (oder leer lassen: nur SSH-Schlüssel).",
		"ssh_keys":         "Mindestens eine Zeile ist kein gültiger öffentlicher SSH-Schlüssel.",
		"bridge":           "Bitte eine Bridge wählen.",
		"vlan":             "VLAN-ID 1–4094 oder leer.",
		"gateway":          "Das Gateway liegt nicht im Netz 192.0.2.0/24.",
		"dns":              "DNS-Server als IP-Adressen, durch Leerzeichen getrennt.",
		"searchdomain":     "Keine gültige Domain.",
		"param_ADMIN_USER": "Ungültiges Format.",
		"param_ADMIN_PASS": "Mindestens 8 Zeichen.",
		"param_WEB_PORT":   "Zahl zwischen 1 und 65535.",
	})
	same(t, v.wrong(doc.Doc{"ip": "192.0.2.1", "vmid": "2001", "param_ADMIN_USER": ""}), map[string]string{
		"ip": "IP und Gateway sind identisch.", "param_ADMIN_USER": "Pflichtfeld."})
	same(t, v.wrong(doc.Doc{"ip": "192.0.2.300", "prefix": "33"}), map[string]string{
		"ip": "Bitte eine gültige IPv4-Adresse angeben.", "prefix": "Präfix 1–32."})
}

func TestCheckAgainstProxmox(t *testing.T) {
	v := setup(t)
	v.deployment(250054, store.Fields{"status": store.Running, "ip": "192.0.2.54"})
	same(t, v.wrong(doc.Doc{"rootfs_storage": "local", "template_storage": "local-lvm", "bridge": "vmbr9", "vmid": "101", "ip": "192.0.2.20"}),
		map[string]string{
			"rootfs_storage":   "Speicher unterstützt keine Container-Disks.",
			"template_storage": "Speicher unterstützt keine Vorlagen.",
			"bridge":           "Bridge vmbr9 gibt es auf pve1 nicht.",
			"vmid":             "Die VMID 101 ist bereits vergeben.",
			"ip":               "Bereits vergeben an 101 dns.",
		})
	same(t, v.wrong(doc.Doc{"vmid": "250054", "node": "pve2"}), map[string]string{
		"vmid": "Die VMID 250054 ist bereits vergeben.", "node": "Der Node ist nicht online."})
	same(t, v.wrong(doc.Doc{"node": "nope"}), map[string]string{"node": "Bitte einen Node wählen."})
	same(t, v.wrong(doc.Doc{"connection_id": 999}), map[string]string{"connection_id": "Bitte eine Proxmox-Verbindung wählen."})
}

func TestVMIDHasToFitTheAddress(t *testing.T) {
	v := setup(t)
	same(t, v.wrong(doc.Doc{"vmid": "250053"}), map[string]string{"vmid": "Die VMID muss 2053 sein (passend zur IP 192.0.2.53)."})

	// the pattern of the profile wins; one that yields nothing is an error
	own := pvetest.Profile(t, v.Store, func(p *store.Profile) { p.VMIDPattern, p.VLAN = "{vlan}{o4:03}", 7 })
	same(t, v.wrong(doc.Doc{"profile_id": own.ID}), map[string]string{"vmid": "Die VMID muss 7053 sein (passend zur IP 192.0.2.53)."})
	same(t, v.wrong(doc.Doc{"profile_id": own.ID, "vmid": "7053"}), map[string]string{})
	noVLAN := pvetest.Profile(t, v.Store, func(p *store.Profile) { p.VMIDPattern = "{vlan}{o4:03}" })
	same(t, v.wrong(doc.Doc{"profile_id": noVLAN.ID}), map[string]string{
		"vmid": "Aus der IP 192.0.2.53 ergibt das Muster {vlan}{o4:03} keine gültige VMID."})
	if got := vmidError(&store.Profile{VMIDPattern: "{o4}"}, store.Defaults(), "192.0.2.55", 55, 0); got !=
		"Aus der IP 192.0.2.55 ergibt das Muster {o4} keine gültige VMID." {
		t.Error(got)
	}

	// DHCP is never checked, and without a pattern any free number will do
	same(t, v.wrong(doc.Doc{"vmid": "250053", "net_mode": "dhcp"}), map[string]string{})
	v.set(func(s *store.Settings) { s.VMIDPattern = "" }, "vmid_pattern")
	same(t, v.wrong(doc.Doc{"vmid": "250053"}), map[string]string{})
}

func TestAddressHasToFitTheProfile(t *testing.T) {
	v := setup(t)
	p := pvetest.Profile(t, v.Store, func(p *store.Profile) { p.Gateway = "192.0.2.254" })
	for _, c := range [][3]string{
		{"192.0.2.255", "2255", "Netz- und Broadcast-Adresse sind nicht erlaubt."},
		{"192.0.2.0", "2000", "Netz- und Broadcast-Adresse sind nicht erlaubt."},
		{"192.0.2.254", "2254", "Das ist die Gateway-Adresse."},
		{"198.51.100.5", "100005", "Die Adresse liegt nicht im Netz 192.0.2.0/24."},
		{"192.0.2.53", "2053", ""},
	} {
		want := map[string]string{}
		if c[2] != "" {
			want["ip"] = c[2]
		}
		same(t, v.wrong(doc.Doc{"profile_id": p.ID, "ip": c[0], "vmid": c[1], "gateway": ""}), want)
	}
}

func TestDeployWhileProxmoxRefuses(t *testing.T) {
	v := setup(t)
	v.pve.Set("GET /nodes", pvetest.Answer{Status: 401})
	_, err := v.Deploy(ctx, v.app, v.input(doc.Doc{"hostname": "-bad"}))
	var up *Upstream
	if !errors.As(err, &up) || up.Message != "Anmeldung fehlgeschlagen: Token-ID oder Secret ist falsch." {
		t.Fatal(err)
	}
	same(t, up.Fields, map[string]string{"hostname": "Gültiger Hostname: Buchstaben, Ziffern und Bindestriche."})
	if n, err := v.Store.CountByState(ctx); n[store.Queued] != 0 || err != nil {
		t.Error("trotzdem angelegt", err)
	}
}

func TestDeployQueuesTheJob(t *testing.T) {
	v := setup(t)
	id, err := v.Deploy(ctx, v.app, v.input(doc.Doc{"param_ADMIN_PASS": pvetest.AppPassword}))
	if err != nil {
		t.Fatal(err)
	}
	d, err := v.Store.Deployment(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	secrets, err := v.Store.Secrets(d)
	if err != nil || secrets.Params["ADMIN_PASS"] != pvetest.AppPassword {
		t.Error(err)
	}
	if spec, _ := d.Spec.JSON(); strings.Contains(spec, pvetest.AppPassword) || strings.Contains(spec, "ADMIN_PASS") {
		t.Error("Passwort im offenen Teil")
	}
	lines, err := v.Store.LastLines(ctx, id, 10)
	if err != nil || len(lines) != 1 || lines[0].Message != "Deployment von AdGuard Home als CT 2053 auf pve1 eingeplant." {
		t.Error(lines, err)
	}
	if d.Status != store.Queued || d.IP != "192.0.2.53" || d.VMID != 2053 {
		t.Errorf("%+v", d)
	}
	if jobs := v.queued("RunDeployment"); len(jobs) != 1 || jobs[0].Int("deploymentId") != int(id) {
		t.Error(jobs)
	}
	// the same again: the number is taken
	_, err = v.Deploy(ctx, v.app, v.input(nil))
	same(t, fieldErrors(t, err), map[string]string{"vmid": "Die VMID 2053 ist bereits vergeben.", "ip": "Bereits vergeben an 2053 adguard (in Arbeit)."})
}

func TestTwoAtOnceGetOneNumber(t *testing.T) {
	v := setup(t)
	var wg sync.WaitGroup
	errs := make([]error, 6)
	for i := range errs {
		wg.Go(func() { _, errs[i] = v.Deploy(ctx, v.app, v.input(nil)) })
	}
	wg.Wait()
	worked := 0
	for _, err := range errs {
		if err == nil {
			worked++
		} else if wrong := fieldErrors(t, err); wrong["vmid"] == "" && wrong["ip"] == "" { // whichever was looked at later
			t.Error(err)
		}
	}
	if n, err := v.Store.CountByState(ctx); worked != 1 || n[store.Queued] != 1 || err != nil {
		t.Error(worked, n, err)
	}
}

func TestNewForm(t *testing.T) {
	v := setup(t)
	a, err := v.NewForm(ctx, v.app, 0)
	if err != nil {
		t.Fatal(err)
	}
	f := a.Form
	if f.NetMode != "dhcp" || f.Prefix != "24" || f.ProfileID != 0 || f.Node != "pve1" || f.RootFSStorage != "local-lvm" ||
		f.TemplateStorage != "local" || f.Bridge != "vmbr0" || f.VMID != "100" || a.Problem != "" || !a.VMID.OK || a.IP != nil || a.Pattern != "" {
		t.Errorf("%+v %+v", a, f)
	}
	if len(a.Nodes) != 2 || len(a.Options.RootDir) != 1 || len(a.Options.Bridges) != 2 {
		t.Error(a.Nodes, a.Options)
	}

	// a profile brings its network and the next free address
	v.set(func(s *store.Settings) { s.AuthorizedKeys = "ssh-ed25519 AAAA me" }, "authorized_keys")
	p := pvetest.Profile(t, v.Store, func(p *store.Profile) {
		p.CIDR, p.VLAN, p.PoolStart, p.PoolEnd, p.Default = "192.0.2.0/25", 250, "192.0.2.20", "192.0.2.30", true
	})
	if a, err = v.NewForm(ctx, v.app, 0); err != nil {
		t.Fatal(err)
	}
	f = a.Form
	if f.ConnectionID != v.conn.ID || f.ProfileID != p.ID || f.NetMode != "static" || f.Prefix != "25" || f.VLAN != "250" || f.Hostname != "adguard" ||
		f.Memory != "512" || f.Tags != "pk95proxapps" || f.SSHKeys != "ssh-ed25519 AAAA me" || !f.AptUpgrade || f.IP != "192.0.2.22" || f.VMID != "2022" ||
		!a.IP.OK || !a.VMID.OK || a.Pattern != "{o3}{o4:03}" {
		t.Errorf("%+v %+v", a, f)
	}
	if !maps.Equal(f.Params, map[string]string{"ADMIN_USER": "admin", "ADMIN_PASS": "", "WEB_PORT": "80"}) {
		t.Error(f.Params)
	}

	// a copy keeps its values; the password has to be given again
	old := v.deployment(9001, pvetest.Finished())
	if a, err = v.NewForm(ctx, v.app, old.ID); err != nil {
		t.Fatal(err)
	}
	f = a.Form
	if a.ClonedFrom != old.ID || f.VMID != "9001" || f.IP != "192.0.2.53" || f.VLAN != "" || f.ProfileID != 0 || f.Params["ADMIN_PASS"] != "" ||
		f.Params["WEB_PORT"] != "80" || f.Prefix != "24" {
		t.Errorf("%+v", f)
	}
	// one of another app or an unknown one is ignored
	for _, from := range []int64{old.ID, 4711} {
		if a, err = v.NewForm(ctx, v.Catalog.Get("jellyfin"), from); err != nil || a.ClonedFrom != 0 {
			t.Error(a, err)
		}
	}
}

func (v *env) changed(f *Form, field string) *Assistant {
	v.t.Helper()
	a, err := v.Changed(ctx, v.app, f, field)
	if err != nil {
		v.t.Fatal(err)
	}
	return a
}

func TestBadges(t *testing.T) {
	v := setup(t)
	f := v.input(doc.Doc{"vmid": "101", "ip": "192.0.2.20"})
	if a := v.changed(f, "vmid"); *a.VMID != (Check{false, "bereits vergeben"}) || *a.IP != (Check{false, "vergeben an 101 dns"}) || a.Nodes != nil {
		t.Error(a.VMID, a.IP)
	}
	f.IP = "kaputt"
	if a := v.changed(f, "ip"); *a.IP != (Check{false, "keine gültige IPv4-Adresse"}) || f.VMID != "101" {
		t.Error(a.IP, f.VMID)
	}
	f.VMID = "12"
	if a := v.changed(f, "vmid"); *a.VMID != (Check{false, "VMID zwischen 100 und 999999999."}) {
		t.Error(a.VMID)
	}
	f.IP = "192.0.2.40"
	v.Ping = func(context.Context, string) bool { return true }
	if a := v.changed(f, "ip"); *a.IP != (Check{false, "antwortet auf Ping – vermutlich belegt"}) || f.VMID != "2040" || !a.VMID.OK {
		t.Error(a.IP, a.VMID, f.VMID)
	}
}

func TestVMIDFollowsTheAddressWithoutProxmox(t *testing.T) {
	v := setup(t)
	for _, broken := range []bool{false, true} {
		f := v.input(nil)
		if broken {
			v.pve.Set("*", pvetest.Answer{Err: errors.New("unreachable")})
		} else {
			f.ConnectionID = 0
		}
		for ip, want := range map[string]string{"198.51.100.55": "100055", "203.0.113.40": "113040"} {
			f.IP = ip
			if a := v.changed(f, "ip"); f.VMID != want || a.IP != nil || a.VMID != nil {
				t.Error(f.VMID, a.IP, a.VMID)
			}
		}
	}
}

func TestChangedNetwork(t *testing.T) {
	v := setup(t)
	p := pvetest.Profile(t, v.Store, func(p *store.Profile) { p.Bridge, p.VLAN, p.DNS = "vmbr1", 30, "192.0.2.5" })
	f := v.input(doc.Doc{"profile_id": p.ID})
	a := v.changed(f, "profile_id")
	if f.Bridge != "vmbr1" || f.VLAN != "30" || f.DNS != "192.0.2.5" || f.IP != "192.0.2.50" || f.VMID != "2050" || !a.IP.OK {
		t.Errorf("%+v", f)
	}
	f.NetMode = "dhcp"
	if a = v.changed(f, "net_mode"); a.Pattern != "" || a.IP != nil {
		t.Error(a)
	}
	f.NetMode, f.IP = "static", ""
	if a = v.changed(f, "net_mode"); f.IP != "192.0.2.50" {
		t.Error(f.IP)
	}
	f.ProfileID = 0 // by hand: the values stay
	if a = v.changed(f, "profile_id"); f.IP != "192.0.2.50" || f.Bridge != "vmbr1" {
		t.Errorf("%+v", f)
	}
}

func TestFormActions(t *testing.T) {
	v := setup(t)
	f := v.input(nil)
	a, err := v.FormAction(ctx, v.app, f, SuggestIP)
	if err != nil {
		t.Fatal(err)
	}
	same(t, a.Fields, map[string]string{"ip": "Für einen IP-Vorschlag bitte ein Netzwerkprofil wählen."})

	p := pvetest.Profile(t, v.Store, func(p *store.Profile) { p.PoolStart, p.PoolEnd = "192.0.2.20", "192.0.2.21" })
	f.ProfileID = p.ID
	if a, err = v.FormAction(ctx, v.app, f, SuggestIP); err != nil {
		t.Fatal(err)
	}
	same(t, a.Fields, map[string]string{"ip": "Im Pool des Profils ist keine Adresse mehr frei."})

	f.VMID = "7"
	if a, err = v.FormAction(ctx, v.app, f, SuggestVMID); err != nil || f.VMID != "2053" || !a.VMID.OK {
		t.Error(f.VMID, a, err)
	}
	f.RootFSStorage = "weg"
	if a, err = v.FormAction(ctx, v.app, f, Reload); err != nil || f.RootFSStorage != "local-lvm" || f.VMID != "2053" || f.IP != "192.0.2.53" || a.Nodes == nil {
		t.Errorf("%+v %v", f, err)
	}
	v.pve.Set("GET /nodes", pvetest.Answer{Status: 401})
	if a, err = v.FormAction(ctx, v.app, f, Reload); err != nil || a.Problem != "Anmeldung fehlgeschlagen: Token-ID oder Secret ist falsch." ||
		a.Nodes == nil || len(a.Nodes) != 0 || a.Options == nil {
		t.Error(a, err)
	}
	if _, err = v.FormAction(ctx, v.app, f, "save"); err == nil {
		t.Error("unbekannte Aktion angenommen")
	}
}

func TestTemplates(t *testing.T) {
	v := setup(t)
	c, err := v.client(v.conn, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	const pkg = "debian-13-standard"
	if got := templates(ctx, c, "pve1", "local", pkg, appliances(ctx, c, "pve1", pkg)); len(got.Local) != 0 || got.Local == nil || got.Downloadable == nil {
		t.Error("ein Fehler der API ist eine leere Liste:", got)
	}
	v.pve.Set("GET /nodes/pve1/storage/local/content", []pvetest.M{
		{"volid": "local:vztmpl/debian-13-standard_13.1-2_amd64.tar.zst", "size": 1}, {"volid": "local:vztmpl/debian-13-standard_13.10-1_amd64.tar.zst"},
		{"volid": "local:vztmpl/debian-12-standard_12.7-1_amd64.tar.zst"}, {"volid": "local:vztmpl/debian-13-standard_13.2-1_arm64.tar.zst"}})
	item := func(pkg, section, arch, name string) pvetest.M {
		return pvetest.M{"package": pkg, "section": section, "architecture": arch, "template": name, "version": "13"}
	}
	v.pve.Set("GET /nodes/pve1/aplinfo", []pvetest.M{
		item(pkg, "system", "amd64", "debian-13-standard_13.3-1_amd64.tar.zst"), item(pkg, "system", "amd64", "debian-13-standard_13.11-1_amd64.tar.zst"),
		item(pkg, "system", "amd64", "debian-13-standard_13.1-2_amd64.tar.zst"), item("ubuntu", "system", "amd64", "ubuntu_24_amd64.tar.zst"),
		item(pkg, "mail", "amd64", "debian-13-standard_99_amd64.tar.zst"), item(pkg, "system", "arm64", "debian-13-standard_13.12-1_arm64.tar.zst")})
	got := templates(ctx, c, "pve1", "local", pkg, appliances(ctx, c, "pve1", pkg))
	var local, rest []string
	for _, x := range got.Local {
		local = append(local, x.VolID)
	}
	for _, x := range got.Downloadable {
		rest = append(rest, x.Name)
	}
	if !slices.Equal(local, []string{"local:vztmpl/debian-13-standard_13.10-1_amd64.tar.zst", "local:vztmpl/debian-13-standard_13.1-2_amd64.tar.zst"}) ||
		!slices.Equal(rest, []string{"debian-13-standard_13.11-1_amd64.tar.zst", "debian-13-standard_13.3-1_amd64.tar.zst"}) {
		t.Error(local, rest)
	}
	if !got.has("") || !got.has(local[0]) || !got.has("download:"+rest[0]) || got.has(rest[0]) || got.has("download:x") {
		t.Error("Auswahl")
	}
}
