package demo

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"strings"
	"time"

	"pk95proxapps/internal/catalog"
	"pk95proxapps/internal/doc"
	"pk95proxapps/internal/engine"
	"pk95proxapps/internal/store"
)

// sample is an app Muster GmbH has rolled out, with the last part of its address in 192.168.10.0/24.
type sample struct {
	app, host         string
	vmid              int
	node              string
	octet             int
	status, step      string
	ago, took         time.Duration
	sub               string
	installed, latest string // "" = never checked
	packages          int
	password          string // made up, the same as in PK95 Core's demo
}

var samples = []sample{
	{"nextcloud-aio", "nextcloud", 201, "pve1", 51, "success", "done", 45*day + 19260*time.Second, 734 * time.Second, "nextcloud", "11.6.0", "11.7.0", 12, "MSuXE-RAr4r-dxHYh-xT8zu"},
	{"vaultwarden", "vault", 202, "pve1", 52, "success", "done", 44*day + 7620*time.Second, 188 * time.Second, "vault", "1.35.2", "1.35.2", 0, "MizyC-Ady9Y-eZc2z-Z2gwb"},
	{"forgejo", "git", 203, "pve2", 53, "success", "done", 38*day + 23640*time.Second, 241 * time.Second, "git", "13.0.2", "13.0.3", 3, "9jZu4-88SDL-FVRwu-My3PE"},
	{"bookstack", "wiki", 204, "pve2", 54, "success", "done", 31*day + 11700*time.Second, 392 * time.Second, "wiki", "v26.10.2", "v26.10.2", 0, "LVrEp-jbYZo-4rmfX-y9EVe"},
	{"paperless-ngx", "paperless", 205, "pve2", 55, "success", "done", 26*hour + 540*time.Second, 506 * time.Second, "paperless", "2.21.4", "2.21.4", 0, "GCnZF-Srzg4-ziyPL-r2zRx"},
	{"stirling-pdf", "pdf", 206, "pve1", 56, "removed", "removed", 22*hour + 30*minute, 297 * time.Second, "pdf", "", "", 0, "mCbdY-QYUnA-c9cCz-H7Xe6"},
	{"immich", "fotos", 207, "pve1", 57, "failed", "verify", 18*hour + 12*minute, 1023 * time.Second, "fotos", "", "", 0, "q4H5h-f9sZ9-8uUNz-XqtMo"},
}

// updates are the runs so far; those on a schedule ran at 03:30, the others at 17:12.
var updates = []struct {
	id, deployment  int64
	status, trigger string
	days            int
	from, to        string
	packages        int
	problem         string
	kept            bool // the snapshot
}{
	{2, 1, "success", "schedule", 30, "11.4.1", "11.5.0", 18, "", false},
	{3, 4, "success", "schedule", 19, "v26.10.1", "v26.10.2", 6, "", false},
	{4, 2, "success", "schedule", 19, "1.35.0", "1.35.1", 11, "", false},
	{5, 1, "rolled_back", "schedule", 16, "11.5.0", "11.5.1", 14,
		"Funktionsprüfung fehlgeschlagen: https://192.168.10.51/ antwortet mit HTTP 503 (Wartungsmodus). Snapshot wiederhergestellt.", false},
	{6, 3, "success", "manual", 23, "13.0.1", "13.0.2", 9, "", true},
	{7, 1, "success", "manual", 9, "11.5.1", "11.6.0", 21, "", true},
	{8, 4, "success", "schedule", 2, "v26.10.2", "v26.10.2", 4, "", true},
	{9, 2, "success", "schedule", 2, "1.35.1", "1.35.2", 7, "", true},
}

// address of the sample cluster, and its made-up certificate.
const (
	clusterURL  = "https://192.168.10.2:8006"
	fingerprint = "ccb35b1577ec536fdc1a63c3ddcfbb9c686a1b2aa26f7484722cc338eb624fc7"
	template    = "debian-13-standard_13.1-2_amd64.tar.zst"
)

// seed fills the empty database. All times count back from now: the demo looks current whenever it starts.
func seed(ctx context.Context, e *engine.Engine) error {
	s, now := e.Store, e.Store.Now()
	if _, err := s.CreateFirstUser(ctx, User, Password); err != nil {
		return err
	}
	raw, err := hex.DecodeString(fingerprint)
	if err != nil {
		return err
	}
	var pairs []string
	for _, b := range raw {
		pairs = append(pairs, fmt.Sprintf("%02X", b))
	}
	c := &store.Connection{Name: "Proxmox-Cluster Musterstadt", URL: clusterURL, TokenID: "pk95proxapps@pve!pk95", TLSMode: "pin", Pool: "pk95-apps",
		Fingerprint: strings.Join(pairs, ":"), Pin: "sha256//" + base64.StdEncoding.EncodeToString(raw)}
	if err := s.SaveConnection(ctx, c, "00000000-0000-4000-8000-000000000000"); err != nil {
		return err
	}
	for _, p := range []*store.Profile{
		{Name: "Server-LAN", Bridge: "vmbr0", CIDR: "192.168.10.0/24", Gateway: "192.168.10.1", DNS: "192.168.10.5", SearchDomain: "muster.example",
			PoolStart: "192.168.10.50", PoolEnd: "192.168.10.99", Default: true},
		{Name: "DMZ (VLAN 20)", Bridge: "vmbr0", VLAN: 20, CIDR: "192.168.20.0/24", Gateway: "192.168.20.1", DNS: "192.168.10.5", SearchDomain: "muster.example",
			PoolStart: "192.168.20.10", PoolEnd: "192.168.20.49", VMIDPattern: "{o3}{o4:03}", Firewall: true},
	} {
		if err := s.SaveProfile(ctx, p); err != nil {
			return err
		}
	}
	for i, x := range samples {
		app := e.Catalog.Get(x.app)
		if app == nil {
			return fmt.Errorf("im Katalog fehlt %s", x.app)
		}
		if err := x.save(ctx, s, app, c.ID, i+1, now); err != nil {
			return fmt.Errorf("%s: %w", x.app, err)
		}
	}
	berlin := store.Defaults().Location()
	for _, u := range updates {
		at := now.In(berlin).AddDate(0, 0, -u.days)
		started := time.Date(at.Year(), at.Month(), at.Day(), 17, 12, int(4+u.id), 0, berlin)
		if u.trigger == "schedule" {
			started = time.Date(at.Year(), at.Month(), at.Day(), 3, 30, int(4+u.id), 0, berlin)
		}
		started = started.UTC()
		finished, step := store.DBTime(started.Add(time.Duration(180+u.packages*9)*time.Second)), "done"
		if u.status != "success" {
			step = "u_rollback"
		}
		if _, err := s.DB.ExecContext(ctx, `INSERT INTO update_runs (id, deployment_id, status, "trigger", step, snapshot, snapshot_exists, from_version, to_version, os_packages,
			error, started_at, finished_at, created_at, updated_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, nullif(?, ''), ?, ?, ?, ?)`,
			u.id, u.deployment, u.status, u.trigger, step, "pk95proxapps_upd_"+started.Format("20060102_150405"), u.kept, u.from, u.to, u.packages,
			u.problem, store.DBTime(started), finished, store.DBTime(started), finished); err != nil {
			return err
		}
	}
	return nil
}

// save stores a deployment as the form and its run would have left it.
func (x *sample) save(ctx context.Context, s *store.Store, app *catalog.App, connection int64, id int, now time.Time) error {
	ip, domain := fmt.Sprint("192.168.10.", x.octet), x.sub+".muster.example"
	params, secrets := doc.Doc{}, map[string]string{}
	values := map[string]string{"ip": ip, "hostname": x.host, "vmid": fmt.Sprint(x.vmid)}
	for _, p := range app.Params {
		switch {
		case p.Secret():
			secrets[p.Key] = x.password
			continue
		case p.Key == "ROOT_URL", p.Key == "APP_URL", p.Key == "DOMAIN", p.Key == "PUBLIC_URL":
			params[p.Key] = "https://" + domain
		case p.Key == "TRUSTED_DOMAINS":
			params[p.Key] = domain
		case p.Default != nil:
			params[p.Key] = p.Default
		default:
			params[p.Key] = ""
		}
		values[p.Key] = params.Str(p.Key)
	}
	// what the installation itself reports
	values["ACCESS_URL"] = "https://" + domain + "/"
	values["UPSTREAM_URL"] = fmt.Sprintf("http://%s:%s", ip, values["WEB_PORT"])
	values["LOGIN_HINT"] = "Anmeldung mit deinem AD-Konto."
	if key := app.Access.Str("password_param"); key != "" { // also one that only the installation knows
		secrets[key] = x.password
	}
	r := app.Resources
	started := now.Add(-x.ago)
	finished := started.Add(x.took)
	if x.status == store.Removed {
		finished = now.Add(-5*hour - 610*time.Second)
	}
	url := catalog.Render(app.Access.Str("url"), values)
	if strings.Contains(url, "{") {
		url = "https://" + domain + "/"
	}
	problem, result := "", doc.Doc{"container_removed": true}
	switch x.status {
	case store.Success:
		result = doc.Doc{"url": url, "user": catalog.Render(app.Access.Str("user"), values), "password_param": nil, "notes": catalog.Render(app.Notes, values), "proxy_url": "", "host_keys": []string{}}
		if key := app.Access.Str("password_param"); key != "" {
			result["password_param"] = key
		}
	case store.Removed:
		result["url"] = url
	case store.Failed:
		problem = "Funktionsprüfung fehlgeschlagen: http://" + ip + ":2283/ antwortet nach 600 s nicht (Verbindung abgelehnt). " +
			"Immich braucht für die Gesichtserkennung mindestens 6144 MB RAM – der Container hatte 4096 MB."
	}
	d := &store.Deployment{AppID: app.ID, AppName: app.Name, ConnectionID: connection, Node: x.node, VMID: x.vmid, Hostname: x.host, IP: ip, Spec: doc.Doc{
		"app_id": app.ID, "node": x.node, "vmid": x.vmid, "hostname": x.host, "cores": r.Cores, "memory": r.Memory, "swap": r.Swap, "disk": r.Disk,
		"rootfs_storage": "local-zfs", "template_storage": "local", "template": "local:vztmpl/" + template, "profile_id": 1,
		"net": doc.Doc{"mode": "static", "ip": ip, "prefix": 24, "gateway": "192.168.10.1", "bridge": "vmbr0", "vlan": nil, "dns": "192.168.10.5",
			"searchdomain": "muster.example", "firewall": false},
		"unprivileged": true, "nesting": true, "onboot": true, "tags": "pk95proxapps", "ssh_keys": "", "apt_upgrade": true, "destroy_on_failure": true,
		"timezone": "Europe/Berlin", "pool": "pk95-apps", "params": params, "subdomain": x.sub, "proxy": len(app.Proxy) > 0, "domain": domain,
	}}
	if err := s.CreateDeployment(ctx, d, store.Secrets{Params: secrets}, "", func(*sql.Tx) error { return nil }); err != nil {
		return err
	}
	f := store.Fields{"status": x.status, "step": x.step, "result": result, "created_at": store.DBTime(started), "finished_at": store.DBTime(finished)}
	if problem != "" {
		f["error"] = problem
	}
	if x.installed != "" {
		f["app_version"], f["latest_version"], f["os_updates"] = x.installed, x.latest, x.packages
		f["updates_checked_at"] = store.DBTime(now.Add(-2*hour - 1140*time.Second - time.Duration(id*37)*time.Second))
	}
	if err := s.SetDeployment(ctx, d.ID, f); err != nil {
		return err
	}
	if _, err := s.DB.ExecContext(ctx, `DELETE FROM deployment_logs WHERE deployment_id = ?`, d.ID); err != nil {
		return err
	}
	return x.log(ctx, s, d, started, problem, url)
}

// log is a short version of what a run writes.
func (x *sample) log(ctx context.Context, s *store.Store, d *store.Deployment, started time.Time, problem, url string) error {
	lines := [][3]string{{"info", "validate", fmt.Sprintf("Deployment von %s als CT %d auf %s eingeplant.", d.AppName, d.VMID, d.Node)}}
	for _, step := range engine.DeploySteps {
		lines = append(lines, [3]string{"step", step.Key, "── " + step.Label})
		if step.Key == x.step {
			break
		}
	}
	if problem != "" {
		lines = append(lines, [3]string{"error", "verify", "✖ " + problem})
	} else {
		lines = append(lines, [3]string{"success", "done", "✔ " + d.AppName + " ist bereit: " + url})
	}
	if x.status == store.Removed {
		lines = append(lines, [3]string{"info", "r_destroy", fmt.Sprintf("Container %d gelöscht.", d.VMID)})
	}
	for i, l := range lines {
		at := started.Add(x.took * time.Duration(i) / time.Duration(len(lines))).Truncate(time.Second)
		if _, err := s.DB.ExecContext(ctx, `INSERT INTO deployment_logs (deployment_id, level, step, message, created_at) VALUES (?, ?, ?, ?, ?)`,
			d.ID, l[0], l[1], l[2], store.DBTime(at)); err != nil {
			return err
		}
	}
	return nil
}
