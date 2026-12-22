package engine

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"pk95proxapps/internal/doc"
	"pk95proxapps/internal/jobs"
	"pk95proxapps/internal/pvetest"
	"pk95proxapps/internal/store"
)

// ---- connections, profiles, settings ---------------------------------------------------------

func TestConnectionIsCheckedBeforeItIsSaved(t *testing.T) {
	v := setup(t)
	_, err := v.SaveConnection(ctx, 0, ConnectionInput{TokenID: "root", Pool: "a b"})
	same(t, fieldErrors(t, err), map[string]string{
		"name":         "Bitte einen Namen angeben.",
		"url":          "Bitte eine gültige Adresse angeben, z. B. https://pve.example.com:8006",
		"token_id":     "Format: benutzer@realm!tokenname, z. B. pk95proxapps@pve!deploy",
		"token_secret": "Bitte das Token-Secret angeben.",
		"pool":         "Ungültiger Poolname (Buchstaben, Ziffern, . _ -).",
		"fingerprint":  "Bitte den SHA-256-Fingerabdruck abrufen und bestätigen.",
	})
	in := ConnectionInput{Name: "Neu", URL: "pve.test", TokenID: "proxapps@pve!deploy", Secret: "aaaa-bbbb", TLSMode: "verify"}
	v.pve.Set("GET /version", pvetest.Answer{Status: 401})
	if _, err = v.SaveConnection(ctx, 0, in); !strings.Contains(message(err), "Anmeldung fehlgeschlagen") {
		t.Error(err)
	}
	if list, _ := v.Store.Connections(ctx); len(list) != 1 {
		t.Error("trotz Fehler gespeichert")
	}
	v.pve.Set("GET /version", pvetest.M{"version": "9.0.3"})
	info, err := v.SaveConnection(ctx, 0, in)
	if err != nil || info.Version != "9.0.3" || !slices.Equal(info.Nodes, []string{"pve1", "pve2"}) {
		t.Fatal(info, err)
	}
	c, err := v.Store.Connection(ctx, info.ID)
	if err != nil || c.URL != "https://pve.test:8006" {
		t.Error(c, err)
	}
	if secret, err := v.Store.ConnectionSecret(c); secret != "aaaa-bbbb" || err != nil {
		t.Error(err)
	}
	// the pool has to be there
	in.Pool = "pk95proxapps"
	_, err = v.SaveConnection(ctx, info.ID, in)
	same(t, fieldErrors(t, err), map[string]string{"pool": "Den Pool „pk95proxapps“ gibt es nicht oder der Token darf ihn nicht sehen (Pool.Audit)."})
	v.pve.Set("GET /pools/pk95proxapps", pvetest.M{"members": []any{}})
	if _, err = v.SaveConnection(ctx, info.ID, in); err != nil {
		t.Error(err)
	}
}

func TestStoredSecretNeverGoesToAnotherServer(t *testing.T) {
	v := setup(t)
	in := InputOf(v.conn)
	in.URL, in.Name = "pve.test", "Neu" // the same address in other words
	if _, err := v.SaveConnection(ctx, v.conn.ID, in); err != nil {
		t.Fatal(err)
	}
	c, err := v.Store.Connection(ctx, v.conn.ID)
	if err != nil || c.Name != "Neu" {
		t.Fatal(c, err)
	}
	if secret, err := v.Store.ConnectionSecret(c); secret != pvetest.TokenSecret || err != nil {
		t.Error("das Secret blieb nicht", err)
	}
	n := len(v.pve.Calls(""))
	in.URL = "https://other.test:8006"
	_, err = v.SaveConnection(ctx, v.conn.ID, in)
	same(t, fieldErrors(t, err), map[string]string{"token_secret": "Die Adresse hat sich geändert – bitte das Token-Secret erneut eingeben."})
	if len(v.pve.Calls("")) != n {
		t.Error("der andere Server wurde gefragt")
	}
}

func TestChangedCertificateIsNotAccepted(t *testing.T) {
	v := setup(t)
	in := InputOf(v.conn)
	in.Fingerprint = strings.Repeat("CD", 32)
	n := len(v.pve.Calls(""))
	_, err := v.SaveConnection(ctx, v.conn.ID, in)
	var changed *CertificateChanged
	if !errors.As(err, &changed) || changed.Fetched != pvetest.Fingerprint || len(v.pve.Calls("")) != n {
		t.Error(err)
	}
}

func TestDeleteConnection(t *testing.T) {
	v := setup(t)
	d := v.deployment(9001, store.Fields{"status": store.Running})
	conflict(t, v.DeleteConnection(ctx, v.conn.ID), "Die Verbindung wird gerade von einem laufenden Deployment genutzt.")
	if err := v.Store.SetDeployment(ctx, d.ID, pvetest.Finished()); err != nil {
		t.Fatal(err)
	}
	if err := v.DeleteConnection(ctx, v.conn.ID); err != nil {
		t.Error(err)
	}
	if d = v.reload(d); d.ConnectionID != 0 || d.Managed() || d.CanManage() {
		t.Errorf("%+v", d)
	}
}

func TestOverview(t *testing.T) {
	v := setup(t)
	if o := v.Overview(ctx, v.conn); !o.OK || o.Version != "9.0.3" || len(o.Nodes) != 2 || o.Guests != 2 {
		t.Errorf("%+v", o)
	}
	v.pve.Set("GET /cluster/resources", pvetest.Answer{Status: 401})
	if o := v.Overview(ctx, v.conn); o.OK || o.Error != "Anmeldung fehlgeschlagen: Token-ID oder Secret ist falsch." || o.Nodes == nil {
		t.Errorf("%+v", o)
	}
}

func TestProfiles(t *testing.T) {
	v := setup(t)
	_, err := v.SaveProfile(ctx, 0, ProfileInput{Bridge: "vmbr 0", VLAN: "5000", CIDR: "198.51.100.0/24", Gateway: "203.0.113.1",
		PoolStart: "198.51.100.90", PoolEnd: "198.51.100.10", DNS: "1.1.1.1 kein", VMIDPattern: "{foo}", SearchDomain: "a_b"})
	same(t, fieldErrors(t, err), map[string]string{
		"name": "Bitte einen Namen angeben.", "bridge": "Bitte eine Bridge angeben, z. B. vmbr0.", "vlan": "VLAN-ID 1–4094 oder leer.",
		"gateway": "Liegt nicht im Netz 198.51.100.0/24.", "pool_end": "Das Ende muss nach dem Anfang liegen.",
		"dns": "DNS-Server als IP-Adressen, durch Leerzeichen getrennt.", "vmid_pattern": "Ungültiges Muster. Erlaubt: {vlan}, {o1}…{o4}, {o4:03}, Ziffern.",
		"searchdomain": "Keine gültige Domain.",
	})
	p, err := v.SaveProfile(ctx, 0, ProfileInput{Name: "Server", Bridge: "vmbr0", VLAN: "250", CIDR: "198.51.100.7/24", VMIDPattern: "{vlan}{o4:03}"})
	if err != nil {
		t.Fatal(err)
	}
	if p, err = v.Store.Profile(ctx, p.ID); err != nil || p.CIDR != "198.51.100.0/24" || !p.Default || p.VLAN != 250 {
		t.Errorf("%+v %v", p, err)
	}
}

func TestPreviewPattern(t *testing.T) {
	for _, c := range [][5]string{
		{"", "192.0.2.0/24", "", "", ""},
		{"{vlan}{o4:03}", "198.51.100.7/24", "", "250", "198.51.100.1 in VLAN 250 → VMID 250001"},
		{"{o3}{o4:03}", "192.0.2.0/24", "192.0.2.10", "", "192.0.2.10 → VMID 2010"},
		{"{o3}{o4:03}", "", "", "", "198.51.100.89 → VMID 100089"},
		{"{vlan}{o4:03}", "192.0.2.0/24", "", "", "Ergibt mit 192.0.2.1 keine gültige VMID."},
	} {
		if got := PreviewPattern(c[0], c[1], c[2], c[3]); got != c[4] {
			t.Errorf("%v: %q", c, got)
		}
	}
}

func TestSettings(t *testing.T) {
	v := setup(t)
	_, err := v.SaveSettings(ctx, &General{VMIDMin: "50", VMIDMax: "10", VMIDPattern: "x", Timezone: "Mars/Olympus",
		AuthorizedKeys: "ssh-ed25519 AAAAC3Nza user@host\nkein schlüssel"}, &Updating{Time: "25:00", Keep: "0"})
	same(t, fieldErrors(t, err), map[string]string{
		"vmid_min": "Mindestens 100.", "vmid_max": "Muss ≥ Minimum und ≤ 999999999 sein.", "timezone": "Unbekannte Zeitzone.",
		"vmid_pattern":     "Ungültiges Muster. Erlaubt: {vlan}, {o1}…{o4}, {o4:03}, Ziffern.",
		"authorized_keys":  "Mindestens eine Zeile ist kein gültiger öffentlicher SSH-Schlüssel.",
		"auto_update_time": "Uhrzeit im Format HH:MM, z. B. 03:00.", "keep_snapshots": "Zwischen 1 und 20.",
	})
	if _, err = v.SaveSettings(ctx, &General{VMIDMin: "200", VMIDMax: "299", Timezone: "UTC", DefaultTags: "Prod; DNS!",
		AuthorizedKeys: "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5 user@host"}, nil); err != nil {
		t.Fatal(err)
	}
	if _, err = v.SaveSettings(ctx, nil, &Updating{Enabled: true, Time: "04:30", Keep: "5"}); err != nil {
		t.Fatal(err)
	}
	got, err := v.Store.Settings(ctx)
	want := store.Settings{VMIDMin: 200, VMIDMax: 299, Timezone: "UTC", DefaultTags: "prod; dns",
		AuthorizedKeys: "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5 user@host", AutoUpdateEnabled: true, AutoUpdateTime: "04:30", KeepSnapshots: 5}
	if err != nil || got != want {
		t.Errorf("%+v %v", got, err)
	}
}

func TestDeployerKey(t *testing.T) {
	path := filepath.Join(t.TempDir(), "ssh", "id_ed25519")
	k := &DeployerKey{Path: path}
	pub, err := k.Public()
	if err != nil || !strings.HasPrefix(pub, "ssh-ed25519 ") || !strings.HasSuffix(pub, " pk95proxapps-deployer") {
		t.Fatal(pub, err)
	}
	for name, want := range map[string]os.FileMode{path: 0o600, filepath.Dir(path): 0o700} {
		if info, err := os.Stat(name); err != nil || info.Mode().Perm() != want {
			t.Error(name, info.Mode(), err)
		}
	}
	other := &DeployerKey{Path: path} // another process
	if err := other.Regenerate(); err != nil {
		t.Fatal(err)
	}
	now, err := k.Public()
	if theirs, _ := other.Public(); err != nil || now == pub || now != theirs {
		t.Error("das neue Paar gilt nicht", err)
	}
	if raw, err := os.ReadFile(path + ".pub"); err != nil || strings.TrimSpace(string(raw)) != now {
		t.Error(string(raw), err)
	}
	// the old pair stays for the containers that only know it so far, until it is not needed any more
	old, err := k.Retired()
	if err != nil || len(old) != 1 || public(old[0]) != pub {
		t.Fatal(old, err)
	}
	if files, _ := filepath.Glob(path + ".old-*"); len(files) != 1 {
		t.Fatal(files)
	} else if info, err := os.Stat(files[0]); err != nil || info.Mode().Perm() != 0o600 {
		t.Error(info.Mode(), err)
	}
	if err := k.Regenerate(); err != nil {
		t.Fatal(err)
	}
	if older, err := k.Retired(); err != nil || len(older) != 2 || public(older[0]) != now || public(older[1]) != pub {
		t.Error("neuester zuerst:", older, err)
	}
	if err := k.Forget(); err != nil {
		t.Fatal(err)
	}
	if older, err := k.Retired(); err != nil || len(older) != 0 {
		t.Error(older, err)
	}
	// a file that is no key is never replaced
	if err := os.WriteFile(path, []byte("kaputt"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := k.Public(); err == nil {
		t.Error("kaputter Schlüssel angenommen")
	}
	if raw, _ := os.ReadFile(path); string(raw) != "kaputt" {
		t.Error("Datei überschrieben")
	}
}

// ---- containers ------------------------------------------------------------------------------

func TestOwned(t *testing.T) {
	d := &store.Deployment{ID: 7, Hostname: "adguard"}
	for _, c := range []struct {
		name string
		conf doc.Doc
		want bool
	}{
		{"mit Tag", doc.Doc{"hostname": "adguard", "tags": "pk95proxapps;pk95proxapps-d7"}, true},
		{"von vor 1.3", doc.Doc{"hostname": "adguard", "tags": "dns;proxapps;proxapps-d7"}, true},
		{"nur in der Beschreibung", doc.Doc{"hostname": "adguard", "tags": "pk95proxapps", "description": "x (Deployment%20%237) y"}, true},
		{"andere Nummer", doc.Doc{"hostname": "adguard", "tags": "pk95proxapps;pk95proxapps-d70", "description": "Deployment #70"}, false},
		{"anderer Name", doc.Doc{"hostname": "dns", "tags": "pk95proxapps;pk95proxapps-d7"}, false},
		{"ohne unser Tag", doc.Doc{"hostname": "adguard", "tags": "pk95proxapps-d7"}, false},
		{"nur das allgemeine Tag", doc.Doc{"hostname": "adguard", "tags": "pk95proxapps"}, false},
		{"anders geschrieben", doc.Doc{"hostname": "adguard", "tags": "PROXAPPS,pk95proxapps-d7"}, true},
		{"altes Tag, neue Nummer", doc.Doc{"hostname": "adguard", "tags": "proxapps;pk95proxapps-d7"}, true},
		{"altes Tag, Beschreibung", doc.Doc{"hostname": "adguard", "tags": "proxapps", "description": "Deployment #7"}, true},
		{"nur Nummern", doc.Doc{"hostname": "adguard", "tags": "proxapps-d7;pk95proxapps-d7"}, false},
		{"leer", doc.Doc{}, false},
		{"fremd", doc.Doc{"hostname": "adguard"}, false},
	} {
		if owned(c.conf, d) != c.want {
			t.Error(c.name)
		}
	}
}

func TestSteps(t *testing.T) {
	d := &store.Deployment{Status: store.Running, Step: "create"}
	for key, want := range map[string]string{"template": Done, "create": Active, "verify": Pending} {
		if got := DeployState(d, key); got != want {
			t.Error(key, got)
		}
	}
	d.Status, d.Step = store.Failed, "install"
	if DeployState(d, "install") != Broken || DeployState(d, "base") != Done || DeployState(d, "verify") != Pending {
		t.Error("fehlgeschlagen")
	}
	if d.Status, d.Step = store.Success, "done"; DeployState(d, "verify") != Done {
		t.Error("fertig")
	}
	if d.Status, d.Step = store.Cancelled, "base"; DeployState(d, "base") != Broken || DeployState(d, "install") != Pending {
		t.Error("abgebrochen")
	}
	if d.Status, d.Step = store.Queued, "validate"; DeployState(d, "validate") != Pending {
		t.Error("eingeplant")
	}

	d.Status, d.Step = store.Removing, "r_destroy"
	for key, want := range map[string]string{"r_check": Done, "r_stop": Done, "r_destroy": Active, "r_cleanup": Pending} {
		if got := RemoveState(d, key); got != want {
			t.Error(key, got)
		}
	}
	d.Status, d.Result = store.Success, doc.Doc{"removal_error": "kaputt", "removal_step": "r_stop"}
	if RemoveState(d, "r_check") != Done || RemoveState(d, "r_stop") != Broken || RemoveState(d, "r_destroy") != Pending {
		t.Error("nicht entfernt")
	}
	if d.Status, d.Step = store.Removed, "removed"; RemoveState(d, "r_cleanup") != Done || DeployState(d, "verify") != Done {
		t.Error("entfernt")
	}
}

func TestCancel(t *testing.T) {
	v := setup(t)
	d := v.deployment(9001, nil)
	if now, err := v.Cancel(ctx, d.ID); !now || err != nil {
		t.Fatal(now, err)
	}
	if d = v.reload(d); d.Status != store.Cancelled || !d.CancelRequested || d.Error != "Vom Benutzer abgebrochen." || d.FinishedAt.IsZero() {
		t.Errorf("%+v", d)
	}
	_, err := v.Cancel(ctx, d.ID)
	conflict(t, err, "Das Deployment läuft nicht mehr.")

	d = v.deployment(9002, store.Fields{"status": store.Running})
	if now, err := v.Cancel(ctx, d.ID); now || err != nil {
		t.Fatal(now, err)
	}
	if d = v.reload(d); d.Status != store.Running || !d.CancelRequested {
		t.Errorf("%+v", d)
	}
	d = v.deployment(9003, store.Fields{"status": store.Removing})
	_, err = v.Cancel(ctx, d.ID)
	conflict(t, err, "Das Entfernen lässt sich nicht abbrechen.")
}

func TestDeleteEntry(t *testing.T) {
	v := setup(t)
	d := v.deployment(9001, nil)
	conflict(t, v.DeleteEntry(ctx, d.ID), "Laufende Deployments können nicht gelöscht werden.")
	d = v.deployment(9002, pvetest.Finished())
	if err := v.DeleteEntry(ctx, d.ID); err != nil {
		t.Error(err)
	}
	if _, err := v.Store.Deployment(ctx, d.ID); !errors.Is(err, store.ErrNotFound) {
		t.Error(err)
	}
}

// own makes the container of a deployment exist in the cluster.
func (v *env) own(d *store.Deployment, status string) {
	base := "GET " + lxcPath(d)
	v.pve.Set(base+"/config", pvetest.M{"hostname": d.Hostname, "tags": Tag + ";" + deploymentTag(d.ID)})
	v.pve.Set(base+"/status/current", pvetest.M{"status": status, "uptime": 5, "mem": 10, "maxmem": 20, "cpu": 0.5, "cpus": 1})
}

func lxcPath(d *store.Deployment) string { return "/nodes/" + d.Node + "/lxc/" + doc.Text(d.VMID) }

func TestAction(t *testing.T) {
	v := setup(t)
	d := v.deployment(9001, pvetest.Finished())
	foreign := "CT 9001 auf pve1 gehört nicht (mehr) erkennbar zu diesem Deployment: Hostname 'adguard', Tag 'pk95proxapps' und Tag 'pk95proxapps-d1' " +
		"(oder 'Deployment #1' in der Beschreibung) müssen passen. Bei älteren Containern den Tag 'pk95proxapps-d1' in Proxmox ergänzen."
	v.pve.Set("GET "+lxcPath(d)+"/config", pvetest.M{"hostname": "adguard", "tags": "pk95proxapps;pk95proxapps-d2"})
	_, err := v.Action(ctx, d.ID, "stop")
	conflict(t, err, foreign)
	if len(v.pve.Calls("POST ")) != 0 {
		t.Fatal("fremder Container angefasst")
	}

	v.own(d, "running")
	v.pve.Task("POST "+lxcPath(d)+"/status/stop", "UPID:pve1:stop", "OK")
	if running, err := v.Action(ctx, d.ID, "stop"); running || err != nil {
		t.Error(running, err)
	}
	v.pve.Task("POST "+lxcPath(d)+"/status/start", "UPID:pve1:start", "kein Speicher")
	if _, err := v.Action(ctx, d.ID, "start"); message(err) != "Aktion 'start' fehlgeschlagen: kein Speicher" {
		t.Error(err)
	}
	if _, err := v.Action(ctx, d.ID, "destroy"); message(err) != "Aktion nicht möglich." {
		t.Error(err)
	}

	// one that takes longer goes on in the background
	defer func(old time.Duration) { actionWait = old }(actionWait)
	actionWait = 0
	release := make(chan struct{})
	v.pve.Set("GET /nodes/pve1/tasks/UPID:pve1:stop/status", func(pvetest.Request) any {
		<-release
		return pvetest.M{"status": "stopped", "exitstatus": "OK"}
	})
	if running, err := v.Action(ctx, d.ID, "stop"); !running || err != nil {
		t.Error(running, err)
	}
	const busy = "Für diesen Container läuft gerade eine Aktion, ein Update oder ein Rollback."
	if v.Acting(d.ID) != "stop" {
		t.Error(v.Acting(d.ID))
	}
	_, err = v.Action(ctx, d.ID, "start")
	conflict(t, err, busy)
	done := pvetest.Run(t, v.Store, d.ID, store.Fields{"status": store.Success, "snapshot": "s", "snapshot_exists": true})
	_, err = v.Update(ctx, v.reload(d), "manual")
	conflict(t, err, busy)
	_, err = v.Rollback(ctx, d.ID, done.ID)
	conflict(t, err, busy)
	conflict(t, v.Remove(ctx, d.ID), busy)
	if v.Acting(d.ID) != "stop" {
		t.Error("eine Ablehnung beendet die Aktion")
	}
	close(release)
	v.Wait()
	if v.Acting(d.ID) != "" {
		t.Error("läuft immer noch:", v.Acting(d.ID))
	}
	run := pvetest.Run(t, v.Store, d.ID, nil)
	_, err = v.Action(ctx, d.ID, "start")
	conflict(t, err, busy)
	conflict(t, v.Remove(ctx, d.ID), busy)
	if err := v.Store.SetRun(ctx, run.ID, store.Fields{"status": store.Failed}); err != nil {
		t.Fatal(err)
	}
	if v.Acting(d.ID) != "" {
		t.Error("eine abgelehnte Aktion läuft nicht")
	}
	lines, err := v.Store.LastLines(ctx, d.ID, 10)
	var said []string
	for _, l := range lines[1:] {
		said = append(said, l.Level+" "+l.Message)
	}
	if err != nil || !slices.Equal(said, []string{"info Container-Aktion 'stop' ausgeführt.", "error Aktion 'start' fehlgeschlagen: kein Speicher",
		"info Container-Aktion 'stop' ausgeführt."}) {
		t.Error(said, err)
	}
}

func TestWhoMayBeManaged(t *testing.T) {
	v := setup(t)
	for i, c := range []struct {
		f    store.Fields
		want bool
	}{
		{pvetest.Finished(), true},
		{store.Fields{"status": store.Running}, false},
		{store.Fields{"status": store.Failed}, false},
		{store.Fields{"status": store.Failed, "result": doc.Doc{"container_created": true}}, true},
		{store.Fields{"status": store.Cancelled, "result": doc.Doc{"container_created": true, "container_removed": true}}, false},
		{store.Fields{"status": store.Removed, "result": doc.Doc{"container_created": true}}, false},
	} {
		d := v.deployment(9001+i, c.f)
		if d.CanManage() != c.want {
			t.Error(i, c.f)
		}
		if !c.want {
			_, err := v.Action(ctx, d.ID, "start")
			conflict(t, err, "Aktion nicht möglich.")
			conflict(t, v.Remove(ctx, d.ID), "Container kann gerade nicht entfernt werden.")
		}
	}
}

func TestStatus(t *testing.T) {
	v := setup(t)
	d := v.deployment(9001, nil)
	if v.Status(ctx, d) != nil {
		t.Error("es gibt noch keinen Container")
	}
	d = v.deployment(9002, pvetest.Finished())
	v.own(d, "running")
	if s := v.Status(ctx, d); s.Status != "running" || *s.Uptime != 5 || *s.CPU != 0.5 || s.Error != "" {
		t.Errorf("%+v", s)
	}
	v.pve.Set("*", pvetest.Answer{Err: errors.New("weg")})
	if s := v.Status(ctx, d); s.Status != "unbekannt" || s.Error != "Verbindung zu https://pve.test:8006 fehlgeschlagen: weg" {
		t.Errorf("%+v", s)
	}
}

func TestPasswords(t *testing.T) {
	v := setup(t)
	if p, err := v.Passwords(v.deployment(9001, pvetest.Finished())); p != (Passwords{pvetest.RootPassword, pvetest.AppPassword}) || err != nil {
		t.Error("Passwörter", err)
	}
	d := v.deployment(9002, store.Fields{"secrets": "kaputt"})
	_, err := v.Passwords(d)
	conflict(t, err, "Die gespeicherten Passwörter sind mit dem Anwendungsschlüssel dieser Installation nicht lesbar.")
}

func TestRemove(t *testing.T) {
	v := setup(t)
	v.core(func(*http.Request) (int, string) { return 202, "" })
	d := v.deployment(9001, pvetest.Finished())
	v.own(d, "running")
	v.pve.Task("POST "+lxcPath(d)+"/status/stop", "UPID:pve1:stop", "OK")
	v.pve.Task("DELETE "+lxcPath(d), "UPID:pve1:destroy", "OK", "removing disk")
	if err := v.Remove(ctx, d.ID); err != nil {
		t.Fatal(err)
	}
	if d = v.reload(d); d.Status != store.Removing || d.Step != "r_check" || len(v.queued("RemoveContainer")) != 1 {
		t.Fatalf("%+v", d)
	}
	conflict(t, v.Remove(ctx, d.ID), "Container kann gerade nicht entfernt werden.")
	if err := v.Jobs.RunAll(ctx); err != nil {
		t.Fatal(err)
	}
	if d = v.reload(d); d.Status != store.Removed || d.Step != "removed" || !d.Result.Bool("container_removed") || d.Result.Str("url") == "" {
		t.Errorf("%+v", d)
	}
	lines, _ := v.Store.LastLines(ctx, d.ID, 50)
	var said []string
	for _, l := range lines[1:] {
		said = append(said, l.Message)
	}
	if !slices.Equal(said, []string{"Entfernen von Container 9001 eingeplant.", "Prüfe, ob der Container noch zu diesem Deployment gehört …",
		"Stoppe Container 9001 …", "Lösche Container 9001 samt Disks auf pve1 …", "removing disk", "Gebe VMID und IP frei …",
		"Container 9001 wurde entfernt."}) {
		t.Error(said)
	}
	if len(v.pve.Calls("POST "+lxcPath(d)+"/status/stop")) != 1 {
		t.Error("nicht gestoppt")
	}
}

func TestContainerThatDoesNotStopIsKept(t *testing.T) {
	v := setup(t)
	told := 0
	v.core(func(*http.Request) (int, string) { told++; return 202, "" })
	d := v.deployment(9001, pvetest.Finished())
	v.own(d, "running")
	v.pve.Task("POST "+lxcPath(d)+"/status/stop", "UPID:pve1:stop", "timeout")
	if err := v.Remove(ctx, d.ID); err != nil {
		t.Fatal(err)
	}
	if err := v.Jobs.RunAll(ctx); err != nil {
		t.Fatal(err)
	}
	if d = v.reload(d); d.Status != store.Success || d.Step != "done" || d.Result.Str("removal_step") != "r_stop" ||
		d.Result.Str("removal_error") != "Stoppen fehlgeschlagen: timeout" || d.Result.Bool("container_removed") {
		t.Errorf("%+v", d)
	}
	if len(v.pve.Calls("DELETE ")) != 0 || told != 0 {
		t.Error("trotzdem gelöscht oder gemeldet", told)
	}
}

func TestRemoveLeavesForeignContainersAlone(t *testing.T) {
	v := setup(t)
	d := v.deployment(9001, pvetest.Finished())
	v.pve.Set("GET "+lxcPath(d)+"/config", pvetest.M{"hostname": "adguard", "tags": "pk95proxapps;pk95proxapps-d2"})
	if err := v.Remove(ctx, d.ID); err != nil {
		t.Fatal(err)
	}
	if err := v.Jobs.RunAll(ctx); err != nil {
		t.Fatal(err)
	}
	d = v.reload(d)
	if d.Status != store.Success || d.Step != "done" || d.Result.Str("removal_step") != "r_check" ||
		!strings.HasSuffix(d.Result.Str("removal_error"), "in Proxmox ergänzen – aus Sicherheitsgründen nicht entfernt.") {
		t.Errorf("%+v", d)
	}
	if len(v.pve.Calls("DELETE "))+len(v.pve.Calls("POST ")) != 0 {
		t.Error("fremder Container angefasst")
	}
}

// A container deleted in Proxmox is marked as removed; one that only cannot be read is not.
func TestRemoveWhatIsGoneAlready(t *testing.T) {
	v := setup(t)
	v.core(func(*http.Request) (int, string) { return 202, "" })
	d := v.deployment(9001, pvetest.Finished())
	v.pve.Set("GET "+lxcPath(d)+"/config", pvetest.Answer{Status: 500, Body: `{"data":null}`})
	if err := v.Remove(ctx, d.ID); err != nil {
		t.Fatal(err)
	}
	if err := v.Jobs.RunAll(ctx); err != nil {
		t.Fatal(err)
	}
	if d = v.reload(d); d.Status != store.Removed || !d.Result.Bool("container_removed") || d.Result.Str("removal_error") != "" {
		t.Errorf("%+v", d)
	}
	v.wantLines(d, "Container 9001 gibt es auf Proxmox nicht mehr.", "Als entfernt vermerkt.")
	if len(v.pve.Calls("DELETE "))+len(v.pve.Calls("POST ")) != 0 {
		t.Error("etwas angefasst")
	}

	// it stays when the token may not read it (and so sees no guest with the number), when Proxmox has a guest
	// with the number, or when it cannot say
	for name, c := range map[string]struct{ config, nextid any }{
		"refused":   {pvetest.Answer{Status: 403, Body: `{"data":null}`}, "9002"},
		"taken":     {pvetest.Answer{Status: 500, Body: `{"data":null}`}, pvetest.Answer{Status: 400, Body: `{"data":null,"errors":{"vmid":"VM 9002 already exists"}}`}},
		"no answer": {pvetest.Answer{Status: 500, Body: `{"data":null}`}, pvetest.Answer{Status: 500, Body: `{"data":null}`}},
	} {
		d := v.deployment(9002, pvetest.Finished())
		v.pve.Set("GET "+lxcPath(d)+"/config", c.config)
		v.pve.Set("GET /cluster/resources", []pvetest.M{})
		v.pve.Set("GET /cluster/nextid", c.nextid)
		if err := v.Remove(ctx, d.ID); err != nil {
			t.Fatal(err)
		}
		if err := v.Jobs.RunAll(ctx); err != nil {
			t.Fatal(err)
		}
		if d = v.reload(d); d.Status != store.Success || d.Result.Str("removal_error") == "" || d.Result.Bool("container_removed") {
			t.Errorf("%s: %+v", name, d)
		}
		if _, err := v.Store.DB.Exec(`DELETE FROM deployments WHERE id = ?`, d.ID); err != nil {
			t.Fatal(err)
		}
	}
}

func TestRemoveThatFails(t *testing.T) {
	v := setup(t)
	d := v.deployment(9001, store.Fields{"status": store.Failed, "step": "install", "result": doc.Doc{"container_created": true}})
	v.own(d, "stopped")
	v.pve.Task("DELETE "+lxcPath(d), "UPID:pve1:destroy", "disk busy")
	if err := v.Remove(ctx, d.ID); err != nil {
		t.Fatal(err)
	}
	if err := v.Jobs.RunAll(ctx); err != nil {
		t.Fatal(err)
	}
	if d = v.reload(d); d.Status != store.Failed || d.Result.Str("removal_error") != "Löschen fehlgeschlagen: disk busy" || d.Result.Str("removal_step") != "r_destroy" {
		t.Errorf("%+v", d)
	}
}

// ---- updates ---------------------------------------------------------------------------------

func TestHasUpdates(t *testing.T) {
	n, none := 2, 0
	for _, c := range []struct {
		d    store.Deployment
		want bool
	}{
		{store.Deployment{}, false},
		{store.Deployment{OSUpdates: &none}, false},
		{store.Deployment{OSUpdates: &n}, true},
		{store.Deployment{AppVersion: "v1.2.3", Latest: "1.2.3"}, false},
		{store.Deployment{AppVersion: "2026.8.4", Latest: "version/2026.8.5"}, true},
		{store.Deployment{Latest: "1.0"}, false},
	} {
		if HasUpdates(&c.d) != c.want {
			t.Errorf("%+v", c.d)
		}
	}
}

func TestUpdateIsQueuedOnce(t *testing.T) {
	v := setup(t)
	d := v.deployment(9001, pvetest.Finished())
	r, err := v.Update(ctx, d, "manual")
	if err != nil || r.Status != store.Queued || r.Trigger != "manual" {
		t.Fatal(r, err)
	}
	_, err = v.Update(ctx, d, "manual")
	conflict(t, err, noUpdate)
	if q := v.queued("RunUpdate"); len(q) != 1 || q[0].Int("updateRunId") != int(r.ID) {
		t.Error(q)
	}
	_, err = v.Update(ctx, v.deployment(9002, nil), "manual")
	conflict(t, err, noUpdate)
}

func TestUpdateAllTakesOnlyWhatHasUpdates(t *testing.T) {
	v := setup(t)
	f := pvetest.Finished()
	f["os_updates"] = 2
	v.deployment(9001, f)
	f["os_updates"], f["app_version"], f["latest_version"] = 0, "v1", "v1"
	v.deployment(9002, f)
	if n, err := v.UpdateAll(ctx); n != 1 || err != nil || len(v.queued("RunUpdate")) != 1 {
		t.Error(n, err)
	}
	if n, err := v.UpdateAll(ctx); n != 0 || err != nil {
		t.Error(n, err)
	}
}

func TestCheckIsQueuedOnce(t *testing.T) {
	v := setup(t)
	d := v.deployment(9001, pvetest.Finished())
	for range 2 {
		if err := errors.Join(v.Check(ctx, 0), v.Check(ctx, d.ID)); err != nil {
			t.Fatal(err)
		}
	}
	if q := v.queued("CheckUpdates"); len(q) != 2 || q[0]["deploymentId"] != nil || q[1].Int("deploymentId") != int(d.ID) {
		t.Error(q)
	}
	conflict(t, v.Check(ctx, v.deployment(9002, nil).ID), "Dieses Deployment hat keinen verwalteten Container (mehr).")
}

func TestRollback(t *testing.T) {
	v := setup(t)
	d := v.deployment(9001, pvetest.Finished())
	r := pvetest.Run(t, v.Store, d.ID, store.Fields{"status": store.Failed, "snapshot": "pk95proxapps_upd_20261108_030000", "snapshot_exists": true})
	other := v.deployment(9002, pvetest.Finished())
	if _, err := v.Rollback(ctx, other.ID, r.ID); !errors.Is(err, store.ErrNotFound) {
		t.Error("Lauf eines anderen Deployments:", err)
	}
	got, err := v.Rollback(ctx, d.ID, r.ID)
	if err != nil || got.ID != r.ID {
		t.Fatal(got, err)
	}
	if busy, err := v.RollbackActive(ctx, d.ID); !busy || err != nil {
		t.Error(busy, err)
	}
	_, err = v.Rollback(ctx, d.ID, r.ID)
	conflict(t, err, noRollback)
	_, err = v.Update(ctx, d, "manual")
	conflict(t, err, noUpdate)

	gone := pvetest.Run(t, v.Store, other.ID, store.Fields{"status": store.Success, "snapshot": "x", "snapshot_exists": false})
	_, err = v.Rollback(ctx, other.ID, gone.ID)
	conflict(t, err, noRollback)
}

// ---- start -----------------------------------------------------------------------------------

// Back long after an update was interrupted, the app may have been used since: no automatic rollback then.
func TestRecoverLongAfterAnUpdate(t *testing.T) {
	for wait, want := range map[time.Duration]int{20 * time.Minute: 1, 2 * time.Hour: 0} {
		v := setup(t)
		start := time.Date(2026, 12, 19, 3, 0, 0, 0, time.UTC)
		v.Store.SetClock(func() time.Time { return start })
		d := v.deployment(9004, pvetest.Finished())
		run := pvetest.Run(t, v.Store, d.ID, store.Fields{"status": store.Running, "step": "u_app", "snapshot": "pk95proxapps_upd_1", "snapshot_exists": true})
		// the app update still printed a line ten minutes later
		v.Store.SetClock(func() time.Time { return start.Add(10 * time.Minute) })
		v.line(ctx, d.ID, run.ID, "out", "u_app", "noch dabei")
		v.Store.SetClock(func() time.Time { return start.Add(10*time.Minute + wait) })
		if err := v.Recover(ctx); err != nil {
			t.Fatal(err)
		}
		if q := v.queued("RollbackUpdate"); len(q) != want {
			t.Error(wait, q)
		}
		if want == 0 {
			v.wantLines(d, "Kein automatischer Rollback: Das Update wurde vor mehr als 30 Minuten unterbrochen, die App kann seitdem "+
				"benutzt worden sein. Snapshot pk95proxapps_upd_1 steht für einen Rollback von Hand bereit.")
		}
	}
}

func TestRecover(t *testing.T) {
	v := setup(t)
	v.core(func(*http.Request) (int, string) { return 202, "" })
	waiting := v.deployment(9001, nil)
	broken := v.deployment(9002, store.Fields{"status": store.Running, "step": "install"})
	removing := v.deployment(9003, store.Fields{"status": store.Removing, "step": "r_stop", "result": doc.Doc{"container_created": true}})
	updated := v.deployment(9004, pvetest.Finished())
	run := pvetest.Run(t, v.Store, updated.ID, store.Fields{"status": store.Running, "step": "u_app", "snapshot": "pk95proxapps_upd_1", "snapshot_exists": true})
	for kind, args := range map[string]doc.Doc{
		"RunDeployment": {"deploymentId": waiting.ID}, "RemoveContainer": {"deploymentId": removing.ID, "previousStatus": store.Success},
		"CheckUpdates": {"deploymentId": nil}, "SendCoreEvent": {"event": doc.Doc{"type": "x"}}, "RunUpdate": {"updateRunId": run.ID},
	} {
		if err := v.Jobs.Add(ctx, kind, args); err != nil {
			t.Fatal(err)
		}
	}
	if err := v.Jobs.Add(ctx, "RunDeployment", doc.Doc{"deploymentId": broken.ID}); err != nil {
		t.Fatal(err)
	}
	// all of them were running when the program ended
	if _, err := v.Store.DB.Exec(`UPDATE jobs SET reserved_at = 1, attempts = 1`); err != nil {
		t.Fatal(err)
	}
	if err := v.Recover(ctx); err != nil {
		t.Fatal(err)
	}
	if q := v.queued("RunDeployment"); len(q) != 1 || q[0].Int("deploymentId") != int(waiting.ID) {
		t.Error(q)
	}
	if len(v.queued("RemoveContainer"))+len(v.queued("CheckUpdates"))+len(v.queued("RunUpdate")) != 0 {
		t.Error("läuft noch einmal")
	}
	if broken = v.reload(broken); broken.Status != store.Failed || broken.Error != deployInterrupted || broken.FinishedAt.IsZero() {
		t.Errorf("%+v", broken)
	}
	if removing = v.reload(removing); removing.Status != store.Success || removing.Result.Str("removal_error") != interrupted {
		t.Errorf("%+v", removing)
	}
	run, err := v.Store.Run(ctx, run.ID)
	if err != nil || run.Status != store.Failed || run.Error != updateInterrupted+" Snapshot pk95proxapps_upd_1 steht für einen Rollback bereit." {
		t.Errorf("%+v %v", run, err)
	}
	// it ended in the middle of the app update: back to the snapshot
	if q := v.queued("RollbackUpdate"); len(q) != 1 || q[0].Int("updateRunId") != int(run.ID) {
		t.Error(q)
	}
	var kinds []string
	for _, q := range v.queued("SendCoreEvent") {
		kinds = append(kinds, q.Sub("event").Str("type"))
	}
	slices.Sort(kinds)
	if !slices.Equal(kinds, []string{"deployment.failed", "update.failed", "x"}) {
		t.Error(kinds)
	}
}

// ---- PK95 Core -------------------------------------------------------------------------------

func TestEventsOfADeployment(t *testing.T) {
	v := setup(t)
	d := v.deployment(250053, store.Fields{"status": store.Running, "hostname": "dns"})
	if _, err := v.update(ctx, d, "", store.Fields{"step": "base"}, true); err != nil {
		t.Fatal(err)
	}
	if len(v.queued("SendCoreEvent")) != 0 {
		t.Error("ohne Core gibt es keine Ereignisse")
	}
	v.core(func(*http.Request) (int, string) { return 202, "" })
	for _, f := range []store.Fields{
		{"step": "verify"}, // no new state, no event
		{"status": store.Failed, "error": "SSH nicht erreichbar"},
		{"status": store.Success, "result": doc.Doc{"proxy_url": "http://192.0.2.60:8000"}, "spec": doc.Doc{"domain": "vault.example.com"}},
		{"status": store.Removed},
	} {
		if _, err := v.update(ctx, d, "", f, true); err != nil {
			t.Fatal(err)
		}
	}
	q := v.queued("SendCoreEvent")
	if len(q) != 3 {
		t.Fatal(q)
	}
	failed, worked, removed := q[0].Sub("event"), q[1].Sub("event"), q[2].Sub("event")
	if failed.Str("type") != "deployment.failed" || failed.Str("severity") != "critical" || failed.Str("body") != "SSH nicht erreichbar" ||
		failed.Str("title") != "Ausrollen von AdGuard Home auf dns (CT 250053) fehlgeschlagen" {
		t.Error(failed)
	}
	if _, err := time.Parse(time.RFC3339, failed.Str("occurred_at")); err != nil {
		t.Error(err)
	}
	want := `{"appId":"adguard-home","appName":"AdGuard Home","deploymentId":1,"domain":"vault.example.com","hostname":"dns","ip":"192.0.2.53","proxy":true,` +
		`"proxyUrl":"http://192.0.2.60:8000","vmid":250053}`
	if got, _ := worked.Sub("data").JSON(); got != want || worked.Str("body") != "IP 192.0.2.53" {
		t.Error(got)
	}
	if removed.Str("type") != "deployment.removed" || removed["body"] != nil || removed.Sub("data").Str("domain") != "vault.example.com" {
		t.Error(removed)
	}
}

func TestDomainFromCore(t *testing.T) {
	v := setup(t)
	for in, want := range map[string]string{"Cloud": "cloud.example.com", "cloud.example.org": "cloud.example.org", "": ""} {
		if got := DomainFor(in, "example.com"); got != want {
			t.Error(got)
		}
	}
	if DomainFor("cloud", "") != "" {
		t.Error("ohne Basisdomain")
	}
	asked := 0
	v.core(func(r *http.Request) (int, string) {
		if asked++; r.URL.Path != "/api/v1/context" || r.Header.Get("Authorization") != "Bearer "+coreToken {
			t.Error(r.URL, r.Header)
		}
		return 200, `{"base_domain":"example.com","proxy":true,"uptime":true}`
	})
	app := v.Catalog.Get("vaultwarden")
	check := func(change doc.Doc) (*plan, map[string]string) {
		a, err := v.NewForm(ctx, app, 0)
		if err != nil {
			t.Fatal(err)
		}
		if a.Form.Subdomain != "vault" {
			t.Error(a.Form.Subdomain)
		}
		p, wrong, err := v.check(ctx, app, ReadForm(app, a.Form.Values(app).With(change)))
		if err != nil {
			t.Fatal(err)
		}
		return p, wrong
	}
	if p, _ := check(doc.Doc{"subdomain": "tresor"}); p.spec.Str("domain") != "tresor.example.com" || p.spec.Sub("params").Str("DOMAIN") != "https://tresor.example.com" {
		t.Error(p.spec)
	}
	// proxy entry switched off: no domain, the parameter stays empty
	if p, _ := check(doc.Doc{"subdomain": "tresor", "proxy": false}); p.spec.Str("domain") != "" || p.spec.Bool("proxy") || p.spec.Sub("params").Str("DOMAIN") != "" {
		t.Error(p.spec)
	}
	if _, wrong := check(doc.Doc{"subdomain": "kein gültiger name"}); wrong["subdomain"] != "Nur Kleinbuchstaben, Ziffern, Punkte und Bindestriche." {
		t.Error(wrong)
	}
	if asked != 1 {
		t.Error("nicht gemerkt:", asked)
	}
}

func TestSendEvent(t *testing.T) {
	v := setup(t)
	status := 503
	var sent []string
	v.core(func(r *http.Request) (int, string) {
		raw, _ := io.ReadAll(r.Body)
		sent = append(sent, r.Method+" "+r.URL.String()+" "+r.Header.Get("Authorization")+" "+string(raw))
		return status, ""
	})
	var args doc.Doc
	if err := json.Unmarshal([]byte(`{"event":{"type":"deployment.succeeded","body":null,"data":[]}}`), &args); err != nil {
		t.Fatal(err)
	}
	job := jobs.Job{Args: args}
	if err := v.sendEvent(ctx, job); err == nil || !strings.Contains(err.Error(), "503") {
		t.Error(err)
	}
	status = 0
	if err := v.sendEvent(ctx, job); err == nil {
		t.Error("keine Antwort ist kein Erfolg")
	}
	for _, status = range []int{202, 422} { // refused: trying again would not help
		if err := v.sendEvent(ctx, job); err != nil {
			t.Error(err)
		}
	}
	if !strings.Contains(v.log.String(), "abgelehnt") {
		t.Error(v.log)
	}
	if want := "POST http://core.test/api/v1/events Bearer " + coreToken + ` {"body":null,"data":[],"type":"deployment.succeeded"}`; sent[0] != want {
		t.Error(sent[0])
	}
}

// What PK95 does to a container it cannot look at is nothing.
func TestUnreadableContainerIsNotTouched(t *testing.T) {
	v := setup(t)
	d := v.deployment(9001, pvetest.Finished())
	v.pve.Set("GET "+lxcPath(d)+"/config", pvetest.Answer{Status: 500, Body: "{}"})
	if _, err := v.Action(ctx, d.ID, "stop"); err == nil {
		t.Error("trotzdem gestoppt")
	}
	if len(v.pve.Calls("POST ")) != 0 || len(v.pve.Calls("DELETE ")) != 0 {
		t.Error(v.pve.Calls(""))
	}
}
