package engine

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"pk95proxapps/internal/catalog"
	"pk95proxapps/internal/config"
	"pk95proxapps/internal/doc"
	"pk95proxapps/internal/jobs"
	"pk95proxapps/internal/proxmox"
	"pk95proxapps/internal/remote"
	"pk95proxapps/internal/store"
)

var errCancelled = errors.New("Ausrollen wurde abgebrochen.")

// cancelEvery is how often a running deployment looks whether the user wants it to stop.
const cancelEvery = 2 * time.Second

// deployment is one that is running.
type deployment struct {
	*Engine
	id       int64 // watch must not read d: the run changes it
	d        *store.Deployment
	client   *proxmox.Client
	secrets  store.Secrets
	hide     []string  // passwords that must not show up in the log
	until    time.Time // end of the whole run; every step gets at most what is left
	step     string
	created  bool
	tags     string
	tagged   bool
	hostKeys []string // fingerprints Proxmox printed when it created the container
}

// deployJob turns a deployment into a running container with the app in it.
func (e *Engine) deployJob(ctx context.Context, j jobs.Job) error {
	d, err := e.Store.Deployment(ctx, int64(j.Args.Int("deploymentId")))
	if errors.Is(err, store.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	if mine, err := e.update(ctx, d, store.Queued, store.Fields{"status": store.Running}, false); !mine || err != nil {
		return err // never twice
	}
	defer e.forgetIPs(d.ConnectionID)
	r := &deployment{Engine: e, id: d.ID, d: d, step: "validate", until: time.Now().Add(e.Config.DeployBudget), hostKeys: []string{}}

	run, stop := context.WithCancelCause(ctx)
	defer stop(nil)
	go r.watch(run, stop)
	err = r.deploy(ctx, run)
	switch {
	case err == nil:
		return nil
	case ctx.Err() != nil:
		return context.Cause(ctx) // the time is up or the program ends: deployGivenUp or Recover
	case errors.Is(context.Cause(run), errCancelled) || errors.Is(err, errCancelled):
		r.log(ctx, "error", errCancelled.Error())
		err = r.end(ctx, store.Cancelled, "Vom Benutzer abgebrochen.")
	default:
		why := remote.Mask(upstream(err).Error(), r.hide)
		if !expected(err) {
			e.Log.Error("Ausrollen", "deployment", d.ID, "error", why)
		}
		r.log(ctx, "error", "✖ "+why)
		err = r.end(ctx, store.Failed, why)
	}
	r.cleanUp(ctx)
	return err
}

// deployGivenUp ends a deployment that took too long or broke: it must not stay "running" for ever.
func (e *Engine) deployGivenUp(ctx context.Context, j jobs.Job, cause error) {
	d, err := e.Store.Deployment(ctx, int64(j.Args.Int("deploymentId")))
	if err != nil || d.Status != store.Queued && d.Status != store.Running {
		return
	}
	why := fmt.Sprintf("Abgebrochen: Der Hintergrundprozess wurde beendet (%s).", strings.TrimRight(cause.Error(), "."))
	if errors.Is(cause, jobs.ErrTimeout) {
		why = fmt.Sprintf("Abgebrochen: Das Zeitlimit des Hintergrundprozesses (%d min) wurde überschritten.", config.DeployTimeout/time.Minute)
	}
	step := d.Step
	if _, err := e.update(ctx, d, d.Status, store.Fields{"status": store.Failed, "error": why, "finished_at": store.DBTime(e.Store.Now())}, true); err != nil {
		e.Log.Error("Ende eines Deployments", "deployment", d.ID, "error", err)
	}
	e.line(ctx, d.ID, 0, "error", step, why)
}

// ---- state -----------------------------------------------------------------------------------

func (r *deployment) log(ctx context.Context, level, message string) {
	r.line(ctx, r.d.ID, 0, level, r.step, message)
}

func (r *deployment) set(ctx context.Context, f store.Fields) error {
	_, err := r.update(ctx, r.d, "", f, false)
	return err
}

func (r *deployment) end(ctx context.Context, state, why string) error {
	_, err := r.update(ctx, r.d, "", store.Fields{"status": state, "error": why, "finished_at": store.DBTime(r.Store.Now())}, true)
	return err
}

func (r *deployment) cancelled(ctx context.Context) error {
	d, err := r.Store.Deployment(ctx, r.id)
	if err == nil && d.CancelRequested {
		err = errCancelled
	}
	return err
}

// watch ends the run when the user cancels it, also while a script prints nothing.
func (r *deployment) watch(ctx context.Context, stop context.CancelCauseFunc) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(cancelEvery):
		}
		if err := r.cancelled(ctx); errors.Is(err, errCancelled) {
			stop(err)
		}
	}
}

func (r *deployment) begin(ctx context.Context, step string) error {
	r.step = step
	if err := r.cancelled(ctx); err != nil {
		return err
	}
	if err := r.set(ctx, store.Fields{"step": step}); err != nil {
		return err
	}
	r.log(ctx, "step", "── "+DeploySteps[index(DeploySteps, step)].Label)
	return nil
}

// limit shortens the time for a step to what is left of the whole.
func (r *deployment) limit(want time.Duration) (time.Duration, error) {
	left := time.Until(r.until)
	if left <= 0 {
		return 0, fail("Zeitlimit für das gesamte Ausrollen (%d min) überschritten.", r.Config.DeployBudget/time.Minute)
	}
	return min(want, left), nil
}

// ---- steps -----------------------------------------------------------------------------------

// deploy runs the steps in run, which ends when the user cancels. ctx is for what must not stop halfway.
func (r *deployment) deploy(ctx, run context.Context) error {
	d := r.d
	if err := r.cancelled(ctx); err != nil {
		return err
	}
	app := r.Catalog.Get(d.AppID)
	if app == nil {
		return fail("App '%s' ist nicht (mehr) im Katalog.", d.AppID)
	}
	var err error
	if r.secrets, err = r.Store.Secrets(d); err != nil {
		return fail("Die gespeicherten Passwörter sind mit dem Anwendungsschlüssel dieser Installation nicht lesbar.")
	}
	r.hide = r.secrets.List()
	if r.client, err = r.clientFor(ctx, d, time.Minute, "Verbindung nicht gefunden."); err != nil {
		return err
	}
	if err := r.validate(run); err != nil {
		return err
	}
	if err := r.begin(run, "template"); err != nil {
		return err
	}
	template, err := r.template(run, app)
	if err != nil {
		return err
	}
	if err := r.create(ctx, app, template); err != nil {
		return err
	}

	if err := r.begin(run, "start"); err != nil {
		return err
	}
	upid, err := r.client.LXCAction(run, d.Node, d.VMID, "start")
	if err != nil {
		return err
	}
	if err := r.wait(run, upid, 5*time.Minute, "Start fehlgeschlagen", r.taskLine(run)); err != nil {
		return err
	}
	r.log(run, "info", "Container läuft.")

	if err := r.provision(run, app); err != nil {
		return err
	}

	if err := r.begin(run, "verify"); err != nil {
		return err
	}
	timeout, err := r.limit(checkTime(app))
	if err != nil {
		return err
	}
	values := placeholders(d) // the installation may have added some
	if err := r.verify(run, app, values, timeout, "", func(l string) { r.log(run, "info", l) }); err != nil {
		return err
	}

	address := catalog.Render(app.Access.Str("url"), values)
	if _, err := r.update(ctx, d, "", store.Fields{"status": store.Success, "step": "done", "finished_at": store.DBTime(r.Store.Now()),
		"result": d.Result.With(doc.Doc{
			"url": address, "user": catalog.Render(app.Access.Str("user"), values), "password_param": orNull(app.Access.Str("password_param")),
			"notes": catalog.Render(app.Notes, values),
			// PK95 Core puts this behind its reverse proxy
			"proxy_url": catalog.Render(app.Proxy.Str("url"), values),
			// updates sign in again and check the same keys
			"host_keys": r.hostKeys,
		})}, true); err != nil {
		return err
	}
	r.step = "done"
	if address == "" {
		address = d.IP
	}
	r.log(ctx, "success", "✔ "+app.Name+" ist bereit: "+address)
	return nil
}

func (r *deployment) validate(ctx context.Context) error {
	if err := r.begin(ctx, "validate"); err != nil {
		return err
	}
	d := r.d
	free, err := r.client.VMIDFree(ctx, d.VMID)
	if err != nil {
		return err
	}
	if !free {
		return fail("Die VMID %d ist bereits vergeben.", d.VMID)
	}
	r.log(ctx, "info", fmt.Sprintf("VMID %d ist frei.", d.VMID))
	net := d.Spec.Sub("net")
	if net.Str("mode") != "static" {
		return nil
	}
	ip := net.Str("ip")
	p, err := r.profile(ctx, int64(d.Spec.Int("profile_id")))
	if err != nil {
		return err
	}
	v, err := r.Store.Settings(ctx)
	if err != nil {
		return err
	}
	if why := vmidError(p, v, ip, d.VMID, net.Int("vlan")); why != "" {
		return fail("%s", why)
	}
	used, err := r.usedIPs(ctx, r.client, d.ConnectionID, true)
	if err != nil {
		return err
	}
	if owner := used[ip]; owner != "" && !strings.HasPrefix(owner, strconv.Itoa(d.VMID)+" ") {
		return fail("Die IP %s ist bereits vergeben (%s).", ip, owner)
	}
	if r.Ping(ctx, ip) {
		return fail("Die IP %s antwortet bereits auf Ping – sie ist vermutlich belegt.", ip)
	}
	r.log(ctx, "info", fmt.Sprintf("IP %s ist frei.", ip))
	return nil
}

// template finds the container template and downloads it when the storage does not have it yet.
func (r *deployment) template(ctx context.Context, app *catalog.App) (string, error) {
	node, storage, choice := r.d.Node, r.d.Spec.Str("template_storage"), r.d.Spec.Str("template")
	found := templates(ctx, r.client, node, storage, app.Template, appliances(ctx, r.client, node, app.Template))
	use := func(volid string) (string, error) {
		r.log(ctx, "info", "Verwende vorhandene Vorlage "+volid)
		return volid, nil
	}
	name, download := strings.CutPrefix(choice, "download:")
	switch {
	case choice != "" && !download:
		if slices.ContainsFunc(found.Local, func(t LocalTemplate) bool { return t.VolID == choice }) {
			return use(choice)
		}
		return "", fail("Die Vorlage %s ist auf %s nicht vorhanden.", choice, storage)
	case choice == "" && len(found.Local) > 0:
		return use(found.Local[0].VolID)
	case choice == "" && len(found.Downloadable) == 0:
		return "", fail("Keine Vorlage '%s' gefunden (pveam update auf dem Node ausführen?).", app.Template)
	case choice == "":
		name = found.Downloadable[0].Name
	}
	for _, t := range found.Local {
		if t.Name == name { // downloaded since
			return use(t.VolID)
		}
	}
	if !slices.ContainsFunc(found.Downloadable, func(t DownloadableTemplate) bool { return t.Name == name }) {
		return "", fail("Die Vorlage %s ist im Proxmox-Katalog nicht verfügbar.", name)
	}
	r.log(ctx, "info", fmt.Sprintf("Lade Vorlage %s auf %s herunter …", name, storage))
	upid, err := r.client.DownloadTemplate(ctx, node, storage, name)
	if err != nil {
		return "", err
	}
	return storage + ":vztmpl/" + name, r.wait(ctx, upid, 30*time.Minute, "Download der Vorlage fehlgeschlagen", everyTenth(r.taskLine(ctx)))
}

// create makes the container. A cancel counts only afterwards: otherwise a container without the tags
// would stay behind that nobody knows.
func (r *deployment) create(ctx context.Context, app *catalog.App, template string) error {
	if err := r.begin(ctx, "create"); err != nil {
		return err
	}
	d, spec := r.d, r.d.Spec
	key, err := r.Key.Public()
	if err != nil {
		return err
	}
	params := createParams(d, r.secrets, template, app, key, r.Store.Now())
	r.log(ctx, "info", fmt.Sprintf("Lege CT %d '%s' auf %s an (%d vCPU, %d MB RAM, %d GB auf %s) …", d.VMID, d.Hostname, d.Node,
		spec.Int("cores"), spec.Int("memory"), spec.Int("disk"), spec.Str("rootfs_storage")))
	// Proxmox checks the right to set tags only for /vms/<vmid>, never for the pool. A token that may
	// write to one pool only cannot set them while creating, but as soon as the container is in the pool.
	r.tags = ownTags(d, app)
	if _, err := r.limit(0); err != nil {
		return err
	}
	upid, err := r.client.CreateLXC(ctx, d.Node, params)
	if err != nil {
		return err
	}
	r.created = true
	say := r.taskLine(ctx)
	if err := r.wait(ctx, upid, 15*time.Minute, "Anlegen fehlgeschlagen", func(l string) {
		if m := hostKeyLine.FindStringSubmatch(l); m != nil {
			if key := remote.Fingerprint(m[1]); !slices.Contains(r.hostKeys, key) {
				r.hostKeys = append(r.hostKeys, key)
			}
		}
		say(l)
	}); err != nil {
		return err
	}
	if err := r.set(ctx, store.Fields{"result": d.Result.With(doc.Doc{"container_created": true})}); err != nil {
		return err
	}
	if err := r.client.SetLXCConfig(ctx, d.Node, d.VMID, proxmox.Params{"tags": r.tags}); err != nil {
		return err
	}
	r.tagged = true
	r.log(ctx, "info", "Tags gesetzt: "+strings.ReplaceAll(r.tags, ";", ", "))
	r.forgetIPs(d.ConnectionID)
	return r.cancelled(ctx)
}

// provision signs in, prepares Debian and installs the app.
func (r *deployment) provision(ctx context.Context, app *catalog.App) error {
	if err := r.begin(ctx, "network"); err != nil {
		return err
	}
	d, net := r.d, r.d.Spec.Sub("net")
	ip := net.Str("ip")
	if net.Str("mode") != "static" || ip == "" {
		var err error
		if ip, err = r.dhcp(ctx); err != nil {
			return err
		}
	}
	if err := r.set(ctx, store.Fields{"ip": ip}); err != nil {
		return err
	}
	if len(r.hostKeys) > 0 {
		r.log(ctx, "info", "Erwartete SSH-Hostschlüssel: SHA256:"+strings.Join(r.hostKeys, ", SHA256:"))
	} else {
		const warning = "Warnung: Im Protokoll des Anlegens stehen keine SSH-Hostschlüssel – der Hostschlüssel des Containers kann nicht geprüft werden."
		r.log(ctx, "info", warning)
		r.Log.Warn(warning, "deployment", d.ID)
	}
	r.log(ctx, "info", "Verbinde per SSH mit root@"+ip+" …")
	timeout, err := r.limit(4 * time.Minute)
	if err != nil {
		return err
	}
	m, err := r.signIn(ctx, d, ip, r.hostKeys, timeout, func(l string) { r.log(ctx, "info", l) })
	if err != nil {
		return err
	}
	defer m.Close()
	r.log(ctx, "info", "SSH-Verbindung steht.")

	if err := r.begin(ctx, "base"); err != nil {
		return err
	}
	base, err := r.baseScript()
	if err != nil {
		return err
	}
	upgrade := "0"
	if d.Spec.BoolOr("apt_upgrade", true) {
		upgrade = "1"
	}
	if err := r.script(ctx, m, "Grundinstallation", 30*time.Minute, base, scriptEnv(map[string]string{"UPGRADE": upgrade, "TZ": d.Spec.Str("timezone")}),
		func(l string) error { r.log(ctx, "out", remote.Mask(l, r.hide)); return nil }); err != nil {
		return err
	}
	if err := r.begin(ctx, "install"); err != nil {
		return err
	}
	return r.script(ctx, m, "Installation von "+app.Name, time.Hour, app.InstallScript, appEnv(d, r.secrets),
		func(l string) error { return r.installLine(ctx, l) })
}

func (r *deployment) script(ctx context.Context, m remote.Machine, what string, want time.Duration, text string, env map[string]string,
	line func(string) error) error {
	timeout, err := r.limit(want)
	if err != nil {
		return err
	}
	var problem error
	code, err := m.Run(ctx, remote.Script{Text: text, Env: env, Timeout: timeout,
		Line: func(l string) {
			if err := line(l); err != nil && problem == nil {
				problem = err
			}
		},
		Warn: func(l string) { r.log(ctx, "error", l) }})
	if err == nil && code != 0 {
		err = fail("%s fehlgeschlagen (Exit-Code %d).", what, code)
	}
	if err == nil {
		err = problem
	}
	return err
}

// Lines with which an installation hands back values: "PK95PROXAPPS_SECRET:KEY=value" is stored
// encrypted and never logged, "PK95PROXAPPS_VAR:KEY=value" can be used as {KEY} in the texts of the app.
// The names without "PK95" are those from before 1.3.
var (
	secretLine = regexp.MustCompile(`^(?:PK95)?PROXAPPS_SECRET:([A-Z][A-Z0-9_]{0,40})=(.+)$`)
	varLine    = regexp.MustCompile(`^(?:PK95)?PROXAPPS_VAR:([A-Z][A-Z0-9_]{0,40})=(.*)$`)

	hostKeyLine = regexp.MustCompile(`done:\s*SHA256:([A-Za-z0-9+/]{16,}={0,2})`)
	percent     = regexp.MustCompile(`(\d{1,3}(?:\.\d+)?)%`)
)

func (r *deployment) installLine(ctx context.Context, l string) error {
	if m := secretLine.FindStringSubmatch(l); m != nil {
		r.secrets.Params[m[1]] = strings.TrimSpace(m[2])
		r.hide = r.secrets.List()
		if err := r.Store.SetSecrets(context.WithoutCancel(ctx), r.d.ID, r.secrets); err != nil {
			return err
		}
		r.log(ctx, "info", fmt.Sprintf("Geheimer Wert %s übernommen (verschlüsselt gespeichert).", m[1]))
		return nil
	}
	l = remote.Mask(l, r.hide)
	if m := varLine.FindStringSubmatch(l); m != nil {
		value := strings.TrimSpace(m[2])
		if err := r.set(ctx, store.Fields{"spec": r.d.Spec.With(doc.Doc{"params": r.d.Params().With(doc.Doc{m[1]: cut(value, 500)})})}); err != nil {
			return err
		}
		r.log(ctx, "info", m[1]+" = "+value)
		return nil
	}
	r.log(ctx, "out", l)
	return nil
}

// dhcp waits for the address of the container.
func (r *deployment) dhcp(ctx context.Context) (string, error) {
	r.log(ctx, "info", "Warte auf IP-Adresse per DHCP …")
	timeout, err := r.limit(2 * time.Minute)
	if err != nil {
		return "", err
	}
	for until := time.Now().Add(timeout); time.Now().Before(until); {
		list, _ := r.client.LXCInterfaces(ctx, r.d.Node, r.d.VMID) // not ready yet
		for _, i := range list {
			if ip, _, _ := strings.Cut(i.Inet, "/"); i.Name != "lo" && ip != "" {
				r.log(ctx, "info", "DHCP-Adresse erhalten: "+ip)
				return ip, nil
			}
		}
		if err := r.pause(ctx); err != nil {
			return "", err
		}
	}
	return "", fail("Der Container hat per DHCP keine IP-Adresse bekommen.")
}

// ---- tasks of Proxmox ------------------------------------------------------------------------

func (r *deployment) taskLine(ctx context.Context) func(string) {
	return func(l string) { r.log(ctx, "task", l) }
}

// everyTenth lets of a download only every tenth percent through.
func everyTenth(line func(string)) func(string) {
	last := -10.0
	return func(l string) {
		if m := percent.FindStringSubmatch(l); m != nil {
			now, _ := strconv.ParseFloat(m[1], 64)
			if now-last < 10 && now < 100 {
				return
			}
			last = now
		}
		line(l)
	}
}

func (r *deployment) wait(ctx context.Context, upid string, want time.Duration, what string, line func(string)) error {
	timeout, err := r.limit(want)
	if err != nil {
		return err
	}
	res, err := r.client.Wait(ctx, upid, timeout, line)
	if err == nil && !res.OK {
		err = fail("%s: %s", what, res.Exit)
	}
	return err
}

// cleanUp follows a deployment that did not work: the container gets its tags, so that it can be managed,
// and is removed when the user wants that and it is certainly the one of this deployment.
func (r *deployment) cleanUp(ctx context.Context) {
	if !r.created {
		return
	}
	d, vmid := r.d, r.d.VMID
	say := func(level, format string, args ...any) { r.log(ctx, level, fmt.Sprintf(format, args...)) }
	if !r.tagged {
		tags := strings.ReplaceAll(r.tags, ";", ", ")
		err := r.client.SetLXCConfig(ctx, d.Node, vmid, proxmox.Params{"tags": r.tags})
		switch {
		case err == nil:
			say("info", "Tags nachträglich gesetzt: %s", tags)
		case strings.Contains(err.Error(), "does not exist"):
			say("info", "Container %d wurde nicht angelegt – nichts zu bereinigen.", vmid)
			return
		default:
			warning := fmt.Sprintf("Achtung: CT %d konnte nicht mit den Tags '%s' versehen werden (%s). ProxApps erkennt ihn so nicht als eigenen "+
				"Container und kann ihn weder verwalten noch entfernen – bitte in Proxmox prüfen und ggf. von Hand entfernen.", vmid, tags, upstream(err))
			say("error", "%s", warning)
			r.Log.Warn(warning, "deployment", d.ID)
		}
	}
	if !d.Spec.Bool("destroy_on_failure") {
		say("info", "Container %d bleibt zur Fehlersuche bestehen.", vmid)
		return
	}
	if mustOwn(ctx, r.client, d) != nil {
		say("info", "Container %d wird nicht entfernt: er stammt nicht erkennbar von diesem Deployment.", vmid)
		return
	}
	say("info", "Entferne Container %d …", vmid)
	upid, err := r.client.DestroyLXC(ctx, d.Node, vmid)
	var res proxmox.Result
	if err == nil {
		res, err = r.client.Wait(ctx, upid, 4*time.Minute, nil)
	}
	switch {
	case err != nil:
		say("error", "Container konnte nicht entfernt werden: %s", upstream(err))
	case !res.OK:
		say("error", "Container %d konnte nicht entfernt werden: %s", vmid, res.Exit)
	default:
		say("info", "Container entfernt.")
		// the step stays the one that failed
		if err := r.set(ctx, store.Fields{"result": d.Result.With(doc.Doc{"container_removed": true})}); err != nil {
			r.Log.Error("Entfernen nach einem Fehler", "deployment", d.ID, "error", err)
		}
	}
}

// ---- what Proxmox gets -----------------------------------------------------------------------

var (
	validTag     = regexp.MustCompile(`^[a-z0-9_][a-z0-9_\-+.]*$`)
	legacyOwnTag = regexp.MustCompile(`^` + legacyTag + `(-d\d+)?$`)
)

// ownTags are those of the form, the two that say whose container it is and those of the app.
func ownTags(d *store.Deployment, app *catalog.App) string {
	var out []string
	for _, t := range slices.Concat(tagSplit.Split(d.Spec.Str("tags"), -1), []string{Tag, deploymentTag(d.ID)}, app.Tags) {
		t = strings.ToLower(strings.TrimSpace(t))
		// forms saved before 1.3 still have the old tags; the container gets the new ones
		if validTag.MatchString(t) && !legacyOwnTag.MatchString(t) && !slices.Contains(out, t) {
			out = append(out, t)
		}
	}
	return strings.Join(out, ";")
}

// createParams are the fields for a new container, all but its tags.
func createParams(d *store.Deployment, secrets store.Secrets, template string, app *catalog.App, deployerKey string, now time.Time) proxmox.Params {
	spec, net := d.Spec, d.Spec.Sub("net")
	card := []string{"name=eth0", "bridge=" + net.Str("bridge"), "type=veth"}
	if vlan := net.Int("vlan"); vlan > 0 {
		card = append(card, fmt.Sprintf("tag=%d", vlan))
	}
	if net.Str("mode") == "dhcp" {
		card = append(card, "ip=dhcp")
	} else {
		card = append(card, fmt.Sprintf("ip=%s/%d", net.Str("ip"), net.Int("prefix")))
		if gw := net.Str("gateway"); gw != "" {
			card = append(card, "gw="+gw)
		}
	}
	if net.Bool("firewall") {
		card = append(card, "firewall=1")
	}
	keys := []string{strings.TrimSpace(deployerKey)}
	for _, l := range strings.FieldsFunc(spec.Str("ssh_keys"), func(c rune) bool { return c == '\n' || c == '\r' }) {
		if l = strings.TrimSpace(l); l != "" && !strings.HasPrefix(l, "#") && !slices.Contains(keys, l) {
			keys = append(keys, l)
		}
	}
	p := proxmox.Params{
		"ostemplate": template, "vmid": d.VMID, "hostname": spec.Str("hostname"),
		"cores": spec.Int("cores"), "memory": spec.Int("memory"), "swap": spec.Int("swap"),
		"rootfs": fmt.Sprintf("%s:%d", spec.Str("rootfs_storage"), spec.Int("disk")),
		"net0":   strings.Join(card, ","), "nameserver": net.Str("dns"), "searchdomain": net.Str("searchdomain"),
		"unprivileged": spec.BoolOr("unprivileged", true), "onboot": spec.BoolOr("onboot", true),
		"ssh-public-keys": strings.Join(keys, "\n"),
		"description": fmt.Sprintf("**%s**\n\nAusgerollt mit PK95 ProxApps (%s) am %s UTC.\n", app.Name, marker(d.ID),
			now.UTC().Format("02.01.2006 15:04")),
		"start": false, "password": secrets.RootPassword, "pool": spec.Str("pool"),
	}
	if spec.BoolOr("nesting", true) {
		p["features"] = "nesting=1"
	}
	return p
}
