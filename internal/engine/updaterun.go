package engine

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"pk95proxapps/internal/catalog"
	"pk95proxapps/internal/doc"
	"pk95proxapps/internal/jobs"
	"pk95proxapps/internal/proxmox"
	"pk95proxapps/internal/remote"
	"pk95proxapps/internal/store"
)

// Snapshots of PK95 ProxApps start like this, those from before 1.3 have the old prefix. Others are
// never deleted.
const (
	snapshotPrefix       = "pk95proxapps_upd_"
	legacySnapshotPrefix = "proxapps_upd_"
)

const (
	noConnection  = "Die Proxmox-Verbindung dieses Deployments gibt es nicht mehr."
	noAddress     = "Für diesen Container ist keine IP-Adresse bekannt."
	snapshotLimit = 10 * time.Minute
	scriptLimit   = 30 * time.Minute
)

// updateRun is an update that is running, or the way back from one.
type updateRun struct {
	*Engine
	r      *store.Run
	d      *store.Deployment
	client *proxmox.Client
	hide   []string // passwords that must not show up in the log
	step   string
}

func (u *updateRun) log(ctx context.Context, level, message string) {
	u.line(ctx, u.d.ID, u.r.ID, level, u.step, message)
}

func (u *updateRun) begin(ctx context.Context, step string) error {
	u.step = step
	err := u.changeRun(ctx, u.r, store.Fields{"step": step})
	u.log(ctx, "step", "── "+StepLabel(step))
	return err
}

// run and deployment of a job, nil when they are gone.
func (e *Engine) updateOf(ctx context.Context, j jobs.Job) (*store.Run, *store.Deployment, error) {
	r, err := e.Store.Run(ctx, int64(j.Args.Int("updateRunId")))
	if err == nil {
		var d *store.Deployment
		if d, err = e.Store.Deployment(ctx, r.DeploymentID); err == nil {
			return r, d, nil
		}
	}
	if errors.Is(err, store.ErrNotFound) {
		err = nil
	}
	return nil, nil, err
}

// updateJob updates a container: snapshot, Debian packages, app, health check, old snapshots. When it
// fails, the container goes back to the snapshot, if the settings say so.
func (e *Engine) updateJob(ctx context.Context, j jobs.Job) error {
	r, d, err := e.updateOf(ctx, j)
	if r == nil || err != nil {
		return err
	}
	if mine, err := e.Store.ClaimRun(ctx, r.ID); !mine || err != nil {
		return err
	}
	if r, err = e.Store.Run(ctx, r.ID); err != nil {
		return err
	}
	u := &updateRun{Engine: e, r: r, d: d, step: "u_check"}
	err = u.update(ctx)
	if err == nil {
		return nil
	}
	if ctx.Err() != nil {
		return context.Cause(ctx) // the time is up or the program ends: updateGivenUp or Recover
	}
	why := remote.Mask(upstream(err).Error(), u.hide)
	if !expected(err) {
		e.Log.Error("Update", "run", r.ID, "error", why)
	}
	u.log(ctx, "error", "✖ "+why)

	v, settingsErr := e.Store.Settings(ctx)
	if settingsErr != nil {
		return settingsErr
	}
	if u.client != nil && r.Snapshot != "" && r.SnapshotExists && v.AutoRollback {
		if err = u.rollback(ctx); err == nil {
			err = u.endRun(ctx, r, store.Fields{"status": store.RolledBack, "error": cut(why, 2000)})
			u.log(ctx, "success", fmt.Sprintf("Auf den Stand vor dem Update zurückgerollt (%s).", r.Snapshot))
			return err
		}
		if ctx.Err() != nil {
			return context.Cause(ctx)
		}
		problem := "Rollback fehlgeschlagen: " + upstream(err).Error()
		why += " " + problem
		u.log(ctx, "error", "✖ "+problem)
	}
	return u.endRun(ctx, r, store.Fields{"status": store.Failed, "error": cut(why, 2000)})
}

// updateGivenUp ends an update that took too long or broke: it must not stay "running" for ever.
func (e *Engine) updateGivenUp(ctx context.Context, j jobs.Job, cause error) {
	r, d, err := e.updateOf(ctx, j)
	if r != nil && r.Active() {
		why := "Update abgebrochen: " + strings.TrimRight(cause.Error(), ".") + "."
		step := r.Step
		err = e.endRun(ctx, r, store.Fields{"status": store.Failed, "error": cut(why, 2000)})
		e.line(ctx, d.ID, r.ID, "error", step, why)
		if err == nil {
			e.rollBackHalfway(ctx, r, step, time.Time{})
		}
	}
	if err != nil {
		e.Log.Error("Ende eines Updates", "error", err)
	}
}

// halfway are the steps in which an update changes the container: ended there, it may be half updated.
var halfway = []string{"u_os", "u_app", "u_verify"}

// rollbackWindow is how long after the last sign of an interrupted update the way back is still automatic:
// later the app may have been used since, and what was entered would be lost.
const rollbackWindow = 30 * time.Minute

// rollBackHalfway queues the way back to the snapshot for an update that ended halfway, because its time
// was up or the program ended, when the settings want failed updates rolled back. seen is the last sign of
// an update the program ended in; zero when it gave up the update itself.
func (e *Engine) rollBackHalfway(ctx context.Context, r *store.Run, step string, seen time.Time) {
	if r.Snapshot == "" || !r.SnapshotExists || !slices.Contains(halfway, step) {
		return
	}
	if !seen.IsZero() && e.Store.Now().Sub(seen) > rollbackWindow {
		e.line(ctx, r.DeploymentID, r.ID, "info", step, fmt.Sprintf("Kein automatischer Rollback: Das Update wurde vor mehr als %d Minuten "+
			"unterbrochen, die App kann seitdem benutzt worden sein. Snapshot %s steht für einen Rollback von Hand bereit.",
			int(rollbackWindow.Minutes()), r.Snapshot))
		return
	}
	v, err := e.Store.Settings(ctx)
	if err == nil && !v.AutoRollback {
		return
	}
	if err == nil {
		_, err = e.queueRollback(ctx, r.DeploymentID, r.ID)
	}
	if err != nil {
		e.Log.Error("Automatischer Rollback", "run", r.ID, "error", err)
		e.line(ctx, r.DeploymentID, r.ID, "error", step, "Automatischer Rollback nicht möglich: "+upstream(err).Error())
		return
	}
	e.line(ctx, r.DeploymentID, r.ID, "info", step, fmt.Sprintf("Automatischer Rollback auf %s eingeplant.", r.Snapshot))
}

// reachable checks that the container is ours and runs.
func (e *Engine) reachable(ctx context.Context, d *store.Deployment, timeout time.Duration, stopped string) (*proxmox.Client, error) {
	c, err := e.clientFor(ctx, d, timeout, noConnection)
	if err != nil {
		return nil, err
	}
	if err := mustOwn(ctx, c, d); err != nil {
		return nil, err
	}
	status, err := c.LXCStatus(ctx, d.Node, d.VMID)
	switch {
	case err != nil:
		return nil, err
	case status.Str("status") != "running":
		return nil, fail("Container %d läuft nicht – %s.", d.VMID, stopped)
	}
	if err := e.followDHCP(ctx, c, d); err != nil {
		return nil, err
	}
	if d.IP == "" {
		return nil, fail(noAddress)
	}
	return c, nil
}

// ownAddress is the IPv4 address of the container's own network card, the one of net0 (eth0 unless it says
// otherwise); "" while it has none. Bridges of Docker in the container have addresses as well.
func ownAddress(ctx context.Context, c *proxmox.Client, node string, vmid int) (string, error) {
	config, err := c.LXCConfig(ctx, node, vmid)
	if err != nil {
		return "", err
	}
	name := cmp.Or(proxmox.ParseKV(config.Str("net0"))["name"], "eth0")
	list, err := c.LXCInterfaces(ctx, node, vmid)
	for _, i := range list {
		if i.Name == name {
			ip, _, _ := strings.Cut(i.Inet, "/")
			return ip, nil
		}
	}
	return "", err
}

// followDHCP takes the address a container with DHCP has now: it may have got another one since it was
// rolled out. Without an answer the known address stays.
func (e *Engine) followDHCP(ctx context.Context, c *proxmox.Client, d *store.Deployment) error {
	if net := d.Spec.Sub("net"); net.Str("mode") == "static" && net.Str("ip") != "" {
		return nil
	}
	ip, err := ownAddress(ctx, c, d.Node, d.VMID)
	if err != nil || ip == "" || ip == d.IP {
		return nil
	}
	old := d.IP
	f := store.Fields{"ip": ip}
	if app := e.Catalog.Get(d.AppID); app != nil && d.Result.Str("url") != "" {
		values := placeholders(d)
		values["ip"] = ip
		f["result"] = d.Result.With(doc.Doc{"url": catalog.Render(app.Access.Str("url"), values),
			"notes": catalog.Render(app.Notes, values), "proxy_url": catalog.Render(app.Proxy.Str("url"), values)})
	}
	if _, err := e.update(ctx, d, "", f, false); err != nil {
		return err
	}
	e.line(ctx, d.ID, 0, "info", "", fmt.Sprintf("Neue DHCP-Adresse von Container %d: %s (vorher %s).", d.VMID, ip, cmp.Or(old, "keine")))
	return nil
}

func (u *updateRun) update(ctx context.Context) error {
	d := u.d
	if err := u.begin(ctx, "u_check"); err != nil {
		return err
	}
	if !d.Managed() {
		return fail("Dieses Deployment hat keinen verwalteten Container (mehr).")
	}
	secrets, err := u.Store.Secrets(d)
	if err != nil {
		return fail("Die gespeicherten Passwörter sind mit dem Anwendungsschlüssel dieser Installation nicht lesbar.")
	}
	u.hide = secrets.List()
	v, err := u.Store.Settings(ctx)
	if err != nil {
		return err
	}
	app := u.Catalog.Get(d.AppID)
	if u.client, err = u.reachable(ctx, d, time.Minute, "bitte zuerst starten"); err != nil {
		return err
	}
	if err := u.changeRun(ctx, u.r, store.Fields{"from_version": orNull(d.AppVersion)}); err != nil {
		return err
	}
	u.log(ctx, "info", fmt.Sprintf("CT %d (%s) läuft und gehört zu diesem Deployment.", d.VMID, d.Hostname))

	if v.SnapshotBeforeUpdate {
		if err := u.snapshot(ctx, v); err != nil {
			return err
		}
	} else {
		u.log(ctx, "info", "Snapshot vor Updates ist in den Einstellungen abgeschaltet.")
	}
	if err := u.scripts(ctx, app, secrets); err != nil {
		return err
	}

	if err := u.begin(ctx, "u_verify"); err != nil {
		return err
	}
	if err := u.verify(ctx, app, placeholders(d), max(5*time.Second, checkTime(app)), " nach dem Update",
		func(l string) { u.log(ctx, "info", l) }); err != nil {
		return err
	}

	if err := u.begin(ctx, "u_cleanup"); err != nil {
		return err
	}
	// The update worked: old snapshots that cannot go now are no reason to undo it.
	if err := u.prune(ctx, max(1, v.KeepSnapshots)); err != nil {
		if ctx.Err() != nil {
			return err
		}
		u.log(ctx, "error", "Alte Snapshots konnten nicht aufgeräumt werden: "+remote.Mask(upstream(err).Error(), u.hide))
	}
	if err := u.lookForUpdates(ctx, d); err != nil {
		if ctx.Err() != nil {
			return err
		}
		u.log(ctx, "error", "Versionsprüfung nach dem Update fehlgeschlagen: "+err.Error())
	}
	if err := u.endRun(ctx, u.r, store.Fields{"status": store.Success, "step": "done", "to_version": orNull(d.AppVersion)}); err != nil {
		return err
	}
	u.step = "done"
	what := ""
	if d.AppVersion != "" {
		what = " – " + d.AppName + " " + d.AppVersion
	}
	u.log(ctx, "success", "✔ Update abgeschlossen"+what+".")
	return nil
}

func orNull(v string) any {
	if v == "" {
		return nil
	}
	return v
}

func (u *updateRun) snapshot(ctx context.Context, v store.Settings) error {
	if err := u.begin(ctx, "u_snapshot"); err != nil {
		return err
	}
	config, err := u.client.LXCConfig(ctx, u.d.Node, u.d.VMID)
	if err != nil {
		return err
	}
	if mounts := hostMounts(config); len(mounts) > 0 {
		return fail("Proxmox kann von Container %d keinen Snapshot anlegen, weil Ordner direkt vom Proxmox-Host eingehängt sind (%s). "+
			"Das Update wurde deshalb nicht begonnen, der Container ist unverändert. Ohne Snapshot aktualisiert PK95 ProxApps, wenn "+
			"„Snapshot vor Updates“ in den Einstellungen abgeschaltet ist – bei einem Fehler gibt es dann aber kein Zurückrollen.",
			u.d.VMID, strings.Join(mounts, ", "))
	}
	name := snapshotPrefix + u.Store.Now().In(v.Location()).Format("20060102_150405")
	u.log(ctx, "info", "Lege Snapshot "+name+" an …")
	upid, err := u.client.Snapshot(ctx, u.d.Node, u.d.VMID, name, fmt.Sprintf("PK95 ProxApps: vor Update #%d (%s)", u.r.ID, u.d.AppName))
	if err != nil {
		return err
	}
	res, err := u.client.Wait(ctx, upid, snapshotLimit, func(l string) { u.log(ctx, "task", l) })
	if err != nil {
		return err
	}
	if !res.OK {
		if strings.Contains(res.Exit, "snapshot feature is not available") {
			return fail("Snapshot fehlgeschlagen: Ein Speicher von Container %d kann keine Snapshots (%s). Das Update wurde nicht begonnen.", u.d.VMID, res.Exit)
		}
		return fail("Snapshot fehlgeschlagen: %s", res.Exit)
	}
	if err := u.changeRun(ctx, u.r, store.Fields{"snapshot": name, "snapshot_exists": true}); err != nil {
		return err
	}
	u.log(ctx, "info", "Snapshot angelegt.")
	return nil
}

var mountPoint = regexp.MustCompile(`^mp\d+$`)

// hostMounts are the mount points of a container that come straight from the Proxmox host (bind and device
// mounts): they are no volume of a storage, so Proxmox cannot take a snapshot of the container.
func hostMounts(config doc.Doc) []string {
	var out []string
	for key := range config {
		volume, _, _ := strings.Cut(config.Str(key), ",")
		if mountPoint.MatchString(key) && strings.HasPrefix(volume, "/") {
			out = append(out, key+": "+volume)
		}
	}
	slices.Sort(out)
	return out
}

var osCount = regexp.MustCompile(`^PK95PROXAPPS_OS_COUNT=(\d+)`)

const osScript = `echo "==> Paketquellen aktualisieren"
apt-get update -q
echo "PK95PROXAPPS_OS_COUNT=$(apt-get -s -o Debug::NoLocking=1 dist-upgrade 2>/dev/null | grep -c '^Inst ' || true)"
echo "==> Pakete aktualisieren"
apt-get -y -q -o Dpkg::Options::=--force-confdef -o Dpkg::Options::=--force-confold dist-upgrade
apt-get -y -q autoremove
apt-get clean
if [ -f /var/run/reboot-required ]; then echo "==> Hinweis: Das System empfiehlt einen Neustart."; fi`

// scripts updates the Debian packages and then the app.
func (u *updateRun) scripts(ctx context.Context, app *catalog.App, secrets store.Secrets) error {
	m, err := u.signIn(ctx, u.d, u.d.IP, u.d.Result.Strings("host_keys"), time.Minute, func(l string) { u.log(ctx, "info", l) })
	if err != nil {
		return err
	}
	defer m.Close()
	say := func(l string) { u.log(ctx, "out", remote.Mask(l, u.hide)) }
	warn := func(l string) { u.log(ctx, "error", l) }

	if err := u.begin(ctx, "u_os"); err != nil {
		return err
	}
	var count *int
	code, err := m.Run(ctx, remote.Script{Text: osScript, Timeout: scriptLimit, Warn: warn, Line: func(l string) {
		if f := osCount.FindStringSubmatch(l); f != nil {
			if n, err := strconv.Atoi(f[1]); err == nil {
				count = &n
			}
			return
		}
		say(l)
	}})
	if err != nil {
		return err
	}
	if code != 0 {
		return fail("Aktualisieren der Debian-Pakete fehlgeschlagen (Exit-Code %d).", code)
	}
	if err := u.changeRun(ctx, u.r, store.Fields{"os_packages": count}); err != nil {
		return err
	}
	if count != nil && *count > 0 {
		u.log(ctx, "info", fmt.Sprintf("%d Debian-Paket(e) aktualisiert.", *count))
	} else {
		u.log(ctx, "info", "Debian-Pakete waren bereits aktuell.")
	}

	if err := u.begin(ctx, "u_app"); err != nil {
		return err
	}
	if app == nil || app.UpdateScript == "" {
		u.log(ctx, "info", "Für diese App gibt es kein App-Update-Skript – nur die Debian-Pakete wurden aktualisiert.")
		return nil
	}
	if code, err = m.Run(ctx, remote.Script{Text: app.UpdateScript, Env: appEnv(u.d, secrets), Timeout: scriptLimit, Line: say, Warn: warn}); err != nil {
		return err
	}
	if code != 0 {
		return fail("App-Update fehlgeschlagen (Exit-Code %d).", code)
	}
	return nil
}

// prune keeps the newest snapshots of PK95 ProxApps and deletes the older ones.
func (u *updateRun) prune(ctx context.Context, keep int) error {
	all, err := u.client.Snapshots(ctx, u.d.Node, u.d.VMID)
	if err != nil {
		return err
	}
	at := func(name string) string { // the time, whatever the prefix
		if t, ok := strings.CutPrefix(name, snapshotPrefix); ok {
			return t
		}
		t, _ := strings.CutPrefix(name, legacySnapshotPrefix)
		return t
	}
	own := slices.DeleteFunc(slices.Clone(all), func(name string) bool { return at(name) == name })
	slices.SortStableFunc(own, func(a, b string) int { return strings.Compare(at(b), at(a)) })
	obsolete := own[min(keep, len(own)):]
	for _, name := range obsolete {
		u.log(ctx, "info", "Lösche alten Snapshot "+name+" …")
		upid, err := u.client.DeleteSnapshot(ctx, u.d.Node, u.d.VMID, name)
		if err != nil {
			return err
		}
		res, err := u.client.Wait(ctx, upid, snapshotLimit, nil)
		if err != nil {
			return err
		}
		if !res.OK {
			u.log(ctx, "error", fmt.Sprintf("Snapshot %s konnte nicht gelöscht werden: %s", name, res.Exit))
		} else if err := u.Store.SnapshotGone(ctx, u.d.ID, name); err != nil {
			return err
		}
	}
	u.log(ctx, "info", fmt.Sprintf("%d ProxApps-Snapshot(s) behalten (maximal %d).", len(own)-len(obsolete), keep))
	return nil
}

// ---- back to the snapshot --------------------------------------------------------------------

func (u *updateRun) rollback(ctx context.Context) error {
	u.step = "u_rollback"
	u.log(ctx, "step", "── Rollback auf "+u.r.Snapshot)
	upid, err := u.client.Rollback(ctx, u.d.Node, u.d.VMID, u.r.Snapshot)
	if err != nil {
		return err
	}
	res, err := u.client.Wait(ctx, upid, snapshotLimit, func(l string) { u.log(ctx, "task", l) })
	if err == nil && !res.OK {
		err = fail("%s", res.Exit)
	}
	if err == nil && u.d.Result.Has("deployer_key") {
		// authorized_keys is that of the snapshot again: the next sign-in moves the container to the key once more
		_, err = u.Engine.update(ctx, u.d, "", store.Fields{"result": u.d.Result.With(doc.Doc{"deployer_key": nil, "deployer_key_at": nil})}, false)
	}
	return err
}

// rollbackJob is the rollback the user asked for, or that an update which ended halfway left. The update keeps
// its state when it fails.
func (e *Engine) rollbackJob(ctx context.Context, j jobs.Job) error {
	r, d, err := e.updateOf(ctx, j)
	if r == nil || err != nil {
		return err
	}
	u := &updateRun{Engine: e, r: r, d: d, step: "u_rollback"}
	if u.client, err = e.clientFor(ctx, d, time.Minute, noConnection); err == nil {
		if err = mustOwn(ctx, u.client, d); err == nil {
			err = u.rollback(ctx)
		}
	}
	if err != nil {
		if ctx.Err() != nil {
			return context.Cause(ctx)
		}
		e.rollbackGivenUp(ctx, j, upstream(err))
		return nil
	}
	if err := u.changeRun(ctx, r, store.Fields{"status": store.RolledBack}); err != nil {
		return err
	}
	u.log(ctx, "success", fmt.Sprintf("Auf den Stand vor Update #%d zurückgerollt (%s).", r.ID, r.Snapshot))
	if err := e.lookForUpdates(ctx, d); err != nil && ctx.Err() == nil {
		e.Log.Warn("Versionsprüfung nach dem Rollback", "host", d.Hostname, "error", err) // the next check shows it
	}
	return nil
}

func (e *Engine) rollbackGivenUp(ctx context.Context, j jobs.Job, cause error) {
	r, d, err := e.updateOf(ctx, j)
	if err != nil {
		e.Log.Error("Ende eines Rollbacks", "error", err)
	}
	if r != nil {
		e.line(ctx, d.ID, r.ID, "error", "u_rollback", "✖ Rollback fehlgeschlagen: "+cause.Error())
	}
}

// ---- what there is to update -----------------------------------------------------------------

// lookForUpdates finds out the installed and the newest version of the app and how many Debian packages
// are old, and writes it to the deployment. What goes wrong with that is part of the result; an error is
// only returned when nothing could be written.
func (e *Engine) lookForUpdates(ctx context.Context, d *store.Deployment) error {
	f := store.Fields{"updates_checked_at": store.DBTime(e.Store.Now())}
	var problems []string
	app := e.Catalog.Get(d.AppID)
	if app == nil {
		problems = append(problems, fmt.Sprintf("App '%s' ist nicht (mehr) im Katalog.", d.AppID))
	} else if app.LatestURL != "" {
		latest, err := e.latestVersion(ctx, app)
		if err != nil {
			problems = append(problems, "Neueste Version nicht ermittelbar: "+cut(reason(err), 300))
		} else if latest != "" {
			f["latest_version"] = latest
		}
	}
	found, err := e.inspect(ctx, d, app)
	if ctx.Err() != nil {
		return context.Cause(ctx)
	}
	if err != nil {
		problems = append(problems, cut(upstream(err).Error(), 300))
	} else {
		f["os_updates"] = found.packages
		if found.version != "" {
			f["app_version"] = found.version
		}
		if found.aptError {
			problems = append(problems, "apt-get update meldete Fehler – die Paketanzahl kann veraltet sein.")
		}
	}
	f["update_check_error"] = orNull(strings.Join(problems, " "))
	_, err = e.update(ctx, d, "", f, false)
	return err
}

// latestVersion asks for the newest version of an app, "" when the answer has none.
func (e *Engine) latestVersion(ctx context.Context, app *catalog.App) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, app.LatestURL, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "PK95-ProxApps")
	resp, err := e.HTTP.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		return "", fail("HTTP %d", resp.StatusCode)
	}
	var v any
	dec := json.NewDecoder(io.LimitReader(resp.Body, 8<<20))
	dec.UseNumber()
	if err := dec.Decode(&v); err != nil {
		return "", fail("die Antwort ist kein JSON")
	}
	if app.LatestKey != "" {
		for key := range strings.SplitSeq(app.LatestKey, ".") {
			switch x := v.(type) {
			case map[string]any:
				v = x[key]
			case []any:
				v = nil
				if i, err := strconv.Atoi(key); err == nil && i >= 0 && i < len(x) {
					v = x[i]
				}
			default:
				v = nil
			}
		}
	}
	// tags come as "v17.0.2" or "version/2026.8.5": only the number counts
	return cut(bareVersion(doc.Text(v)), 64), nil
}

type installed struct {
	version  string
	packages int
	aptError bool
}

// inspect asks the container itself.
func (e *Engine) inspect(ctx context.Context, d *store.Deployment, app *catalog.App) (installed, error) {
	var out installed
	if _, err := e.reachable(ctx, d, 15*time.Second, "Prüfung übersprungen"); err != nil {
		return out, err
	}
	script := `if ! apt-get update -qq >/dev/null 2>&1; then echo PK95PROXAPPS_APT_ERROR=1; fi
echo "PK95PROXAPPS_OS_UPDATES=$(apt-get -s -o Debug::NoLocking=1 dist-upgrade 2>/dev/null | grep -c '^Inst ' || true)"
`
	if app != nil && app.InstalledVersion != "" {
		script += "v=\"$( ( " + app.InstalledVersion + " ) 2>/dev/null | head -n1 || true)\"\necho \"PK95PROXAPPS_APP_VERSION=$v\"\n"
	}
	m, err := e.signIn(ctx, d, d.IP, d.Result.Strings("host_keys"), 30*time.Second, nil)
	if err != nil {
		return out, err
	}
	defer m.Close()
	code, err := m.Run(ctx, remote.Script{Text: script, Timeout: 5 * time.Minute, Line: func(l string) {
		key, value, _ := strings.Cut(l, "=")
		switch value = strings.TrimSpace(value); key {
		case "PK95PROXAPPS_OS_UPDATES":
			out.packages, _ = strconv.Atoi(value)
		case "PK95PROXAPPS_APP_VERSION":
			out.version = cut(value, 64)
		case "PK95PROXAPPS_APT_ERROR":
			out.aptError = true
		}
	}})
	if err == nil && code != 0 {
		err = fail("Prüfskript im Container endete mit Exit-Code %d.", code)
	}
	return out, err
}
