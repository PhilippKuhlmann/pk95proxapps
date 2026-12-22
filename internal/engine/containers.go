package engine

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"

	"pk95proxapps/internal/config"
	"pk95proxapps/internal/doc"
	"pk95proxapps/internal/jobs"
	"pk95proxapps/internal/proxmox"
	"pk95proxapps/internal/store"
)

// Step is a part of a deployment, a removal or an update.
type Step struct {
	Key   string `json:"key"`
	Label string `json:"label"`
}

var (
	DeploySteps = []Step{{"validate", "Prüfungen"}, {"template", "Debian-Vorlage"}, {"create", "Container anlegen"},
		{"start", "Container starten"}, {"network", "Netzwerk & SSH"}, {"base", "Grundsystem"}, {"install", "App installieren"},
		{"verify", "Funktionsprüfung"}}
	RemoveSteps = []Step{{"r_check", "Prüfungen"}, {"r_stop", "Container stoppen"}, {"r_destroy", "Container löschen"}, {"r_cleanup", "Aufräumen"}}
	UpdateSteps = []Step{{"u_check", "Prüfen"}, {"u_snapshot", "Snapshot"}, {"u_os", "Debian-Pakete"}, {"u_app", "App-Update"},
		{"u_verify", "Funktionsprüfung"}, {"u_cleanup", "Aufräumen"}}
)

// StepLabel names a step of an update; one nobody knows stays as it is.
func StepLabel(key string) string {
	if i := index(UpdateSteps, key); i >= 0 {
		return UpdateSteps[i].Label
	}
	if key == "u_rollback" {
		return "Rollback"
	}
	return key
}

func index(steps []Step, key string) int {
	return slices.IndexFunc(steps, func(s Step) bool { return s.Key == key })
}

// States of a step.
const (
	Done    = "done"
	Active  = "active"
	Broken  = "error"
	Pending = "pending"
)

// DeployState is how far a step of the deployment is.
func DeployState(d *store.Deployment, key string) string {
	if d.Status == store.Success || d.Step == "done" {
		return Done
	}
	at, i := index(DeploySteps, d.Step), index(DeploySteps, key)
	switch {
	case at < 0 && d.Status == store.Removed, at >= 0 && i < at:
		return Done
	case at < 0 || i > at:
		return Pending
	case d.Status == store.Failed || d.Status == store.Cancelled:
		return Broken
	case d.Status == store.Running:
		return Active
	}
	return Pending
}

// RemoveState is how far a step of the removal is.
func RemoveState(d *store.Deployment, key string) string {
	if d.Status == store.Removed {
		return Done
	}
	at, state := -1, Broken
	if d.Status == store.Removing {
		at, state = index(RemoveSteps, d.Step), Active
	} else if d.Result.Bool("removal_error") {
		at = index(RemoveSteps, d.Result.Str("removal_step"))
	}
	switch i := index(RemoveSteps, key); {
	case at < 0 || i > at:
		return Pending
	case i < at:
		return Done
	}
	return state
}

// ---- which containers are ours ---------------------------------------------------------------

// Tag marks every container of PK95 ProxApps; those from before 1.3 have the old one.
const (
	Tag       = "pk95proxapps"
	legacyTag = "proxapps"
)

func deploymentTag(id int64) string { return fmt.Sprintf("%s-d%d", Tag, id) }
func marker(id int64) string        { return fmt.Sprintf("Deployment #%d", id) }

var tagSplit = regexp.MustCompile(`[;,\s]+`)

// owned says whether a container belongs to a deployment. All of this has to be true:
//   - it has the hostname of the deployment,
//   - it has the tag "pk95proxapps" (before 1.3: "proxapps"),
//   - it has the tag "pk95proxapps-dN" (before 1.3: "proxapps-dN"), or "Deployment #N" stands in its
//     description, for a container whose tags could not be completed.
//
// VMIDs follow from the IP and get used again: hostname and tag alone would let an old entry stop or
// remove a newer container.
func owned(config doc.Doc, d *store.Deployment) bool {
	tags := tagSplit.Split(strings.ToLower(config.Str("tags")), -1)
	has := func(tag string) bool { return slices.Contains(tags, tag) }
	if config.Str("hostname") != d.Hostname || d.Hostname == "" || !has(Tag) && !has(legacyTag) {
		return false
	}
	if has(deploymentTag(d.ID)) || has(fmt.Sprintf("%s-d%d", legacyTag, d.ID)) {
		return true
	}
	text := config.Str("description")
	if plain, err := url.PathUnescape(text); err == nil {
		text = plain
	}
	for rest, found := text, true; found; {
		if _, rest, found = strings.Cut(rest, marker(d.ID)); found && (rest == "" || rest[0] < '0' || rest[0] > '9') {
			return true
		}
	}
	return false
}

// mustOwn refuses to touch a container that does not belong to the deployment.
func mustOwn(ctx context.Context, c *proxmox.Client, d *store.Deployment) error {
	config, err := c.LXCConfig(ctx, d.Node, d.VMID)
	if err == nil && owned(config, d) {
		return nil
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return &Conflict{fmt.Sprintf("CT %d auf %s gehört nicht (mehr) erkennbar zu diesem Deployment: Hostname '%s', Tag '%s' und Tag '%s' "+
		"(oder '%s' in der Beschreibung) müssen passen. Bei älteren Containern den Tag '%s' in Proxmox ergänzen.",
		d.VMID, d.Node, d.Hostname, Tag, deploymentTag(d.ID), marker(d.ID), deploymentTag(d.ID))}
}

// clientFor talks to the server of a deployment.
func (e *Engine) clientFor(ctx context.Context, d *store.Deployment, timeout time.Duration, missing string) (*proxmox.Client, error) {
	c, err := e.connection(ctx, d.ConnectionID)
	if err != nil {
		return nil, err
	}
	if c == nil {
		return nil, &Conflict{missing}
	}
	return e.client(c, timeout)
}

// ---- changes of a deployment -----------------------------------------------------------------

// line writes to the log of a deployment. That must work also while its job ends.
func (e *Engine) line(ctx context.Context, deployment, run int64, level, step, message string) {
	if err := e.Store.AddLog(context.WithoutCancel(ctx), deployment, run, level, step, message); err != nil {
		e.Log.Error("Protokollzeile", "deployment", deployment, "error", err)
	}
}

// update changes a deployment and d with it; from "" = whatever state it has. tell = a new state is an
// event for PK95 Core. false = it did not have the state.
func (e *Engine) update(ctx context.Context, d *store.Deployment, from string, f store.Fields, tell bool) (bool, error) {
	ctx = context.WithoutCancel(ctx)
	var now *store.Deployment
	ok, err := e.Store.SetDeploymentFrom(ctx, d.ID, from, f, func(tx *sql.Tx) (err error) {
		if now, err = e.Store.DeploymentTx(ctx, tx, d.ID); err != nil || !tell || now.Status == d.Status {
			return err
		}
		return e.tell(ctx, tx, deploymentEvent(now))
	})
	if ok && now != nil {
		*d = *now
		e.Jobs.Wake()
	}
	return ok, err
}

// Cancel stops a deployment; true = it had not started yet.
func (e *Engine) Cancel(ctx context.Context, id int64) (bool, error) {
	d, err := e.Store.Deployment(ctx, id)
	if err != nil {
		return false, err
	}
	if d.Status == store.Removing {
		return false, &Conflict{"Das Entfernen lässt sich nicht abbrechen."}
	}
	if !d.Active() {
		return false, &Conflict{"Das Deployment läuft nicht mehr."}
	}
	// a worker may start it at the same moment, then it sees cancel_requested
	now, err := e.update(ctx, d, store.Queued, store.Fields{"status": store.Cancelled, "cancel_requested": true,
		"error": "Vom Benutzer abgebrochen.", "finished_at": store.DBTime(e.Store.Now())}, false)
	if now || err != nil {
		return now, err
	}
	return false, e.Store.SetDeployment(ctx, id, store.Fields{"cancel_requested": true})
}

// DeleteEntry deletes the entry of a deployment, its container stays.
func (e *Engine) DeleteEntry(ctx context.Context, id int64) error {
	ok, err := e.Store.DeleteDeployment(ctx, id)
	if err == nil && !ok {
		return &Conflict{"Laufende Deployments können nicht gelöscht werden."}
	}
	return err
}

// ---- actions ---------------------------------------------------------------------------------

// actionWait is how long a request waits for an action; the rest happens in the background.
var actionWait = 20 * time.Second

// Acting is the action Proxmox still works on for a deployment, "" without one.
func (e *Engine) Acting(id int64) string {
	e.acting.Lock()
	defer e.acting.Unlock()
	if name := e.acting.name[id]; name != queueing {
		return name
	}
	return ""
}

// queueing stands in the place of an action while a removal, an update or a rollback is being queued, so
// that no action starts between the look and the entry.
const queueing = "-"

func busy() error {
	return &Conflict{"Für diesen Container läuft gerade eine Aktion, ein Update oder ein Rollback."}
}

// alone runs queue unless an action runs for the deployment, and keeps new ones away meanwhile.
func (e *Engine) alone(id int64, queue func() error) error {
	if !e.startActing(id, queueing) {
		return busy()
	}
	defer e.stopActing(id)
	return queue()
}

func (e *Engine) startActing(id int64, action string) bool {
	e.acting.Lock()
	defer e.acting.Unlock()
	if e.acting.name[id] != "" {
		return false
	}
	e.acting.name[id] = action
	return true
}

func (e *Engine) stopActing(id int64) {
	e.acting.Lock()
	defer e.acting.Unlock()
	delete(e.acting.name, id)
}

// Action starts or stops a container; true = it is still running.
func (e *Engine) Action(ctx context.Context, id int64, action string) (bool, error) {
	if !slices.Contains(proxmox.Actions, action) {
		return false, &Invalid{Message: "Aktion nicht möglich."}
	}
	if !e.startActing(id, action) {
		return false, busy()
	}
	handedOver := false
	defer func() {
		if !handedOver {
			e.stopActing(id)
		}
	}()
	d, err := e.Store.Deployment(ctx, id)
	if err != nil {
		return false, err
	}
	if !d.CanManage() {
		return false, &Conflict{"Aktion nicht möglich."}
	}
	if updating, err := e.updateOrRollback(ctx, id); updating || err != nil {
		if err == nil {
			err = busy()
		}
		return false, err
	}
	c, err := e.clientFor(ctx, d, 30*time.Second, "Verbindung nicht gefunden.")
	if err != nil {
		return false, upstream(err)
	}
	if err := mustOwn(ctx, c, d); err != nil {
		return false, upstream(err)
	}
	upid, err := c.LXCAction(ctx, d.Node, d.VMID, action)
	if err != nil {
		return false, upstream(err)
	}
	background := context.WithoutCancel(ctx)
	ended := make(chan error, 1)
	handedOver = true
	e.background.Go(func() {
		res, err := c.Wait(background, upid, 3*time.Minute, nil)
		if err == nil && !res.OK {
			err = &Upstream{Message: fmt.Sprintf("Aktion '%s' fehlgeschlagen: %s", action, res.Exit)}
		}
		if err == nil {
			e.line(background, id, 0, "info", "manage", fmt.Sprintf("Container-Aktion '%s' ausgeführt.", action))
		} else {
			e.line(background, id, 0, "error", "manage", err.Error())
		}
		e.stopActing(id)
		ended <- upstream(err)
	})
	select {
	case err := <-ended:
		return false, err
	case <-time.After(actionWait):
		return true, nil
	}
}

// Status is what Proxmox says about a container right now.
type Status struct {
	Status                         string
	Uptime, Mem, MaxMem, CPU, CPUs *float64
	Error                          string
}

// Status asks for a container, nil while there is none to ask for.
func (e *Engine) Status(ctx context.Context, d *store.Deployment) *Status {
	switch {
	case d.ConnectionID == 0, d.Status == store.Queued, d.Status == store.Running, d.Status == store.Removed,
		(d.Status == store.Failed || d.Status == store.Cancelled) && !d.CanManage():
		return nil
	}
	c, err := e.clientFor(ctx, d, 8*time.Second, "Verbindung nicht gefunden.")
	if err == nil {
		var s doc.Doc
		if s, err = c.LXCStatus(ctx, d.Node, d.VMID); err == nil {
			return &Status{Status: s.Str("status"), Uptime: s.Float("uptime"), Mem: s.Float("mem"), MaxMem: s.Float("maxmem"),
				CPU: s.Float("cpu"), CPUs: s.Float("cpus")}
		}
	}
	return &Status{Status: "unbekannt", Error: upstream(err).Error()}
}

// Passwords are those of a deployment the user may ask to see.
type Passwords struct{ Root, App string }

func (e *Engine) Passwords(d *store.Deployment) (Passwords, error) {
	s, err := e.Store.Secrets(d)
	if err != nil {
		e.Log.Error("Passwörter eines Deployments", "deployment", d.ID, "error", err)
		return Passwords{}, &Conflict{"Die gespeicherten Passwörter sind mit dem Anwendungsschlüssel dieser Installation nicht lesbar."}
	}
	out := Passwords{Root: s.RootPassword}
	if key := d.Result.Str("password_param"); key != "" {
		out.App = s.Params[key]
	}
	return out, nil
}

// ---- removing --------------------------------------------------------------------------------

// Remove queues the removal of a container, unless something else is done with it.
func (e *Engine) Remove(ctx context.Context, id int64) error {
	return e.alone(id, func() error { return e.queueRemoval(ctx, id) })
}

func (e *Engine) queueRemoval(ctx context.Context, id int64) error {
	d, err := e.Store.Deployment(ctx, id)
	if err != nil {
		return err
	}
	refused := &Conflict{"Container kann gerade nicht entfernt werden."}
	if !d.CanManage() {
		return refused
	}
	if updating, err := e.updateOrRollback(ctx, id); updating || err != nil {
		if err == nil {
			err = busy()
		}
		return err
	}
	// no event: a state on the way to the removal is no new result of the deployment
	ok, err := e.Store.SetDeploymentFrom(ctx, id, d.Status, store.Fields{"status": store.Removing, "step": "r_check",
		"result": d.Result.With(doc.Doc{"removal_error": nil})}, func(tx *sql.Tx) error {
		if err := e.Store.AddLogTx(ctx, tx, id, "info", "r_check", fmt.Sprintf("Entfernen von Container %d eingeplant.", d.VMID)); err != nil {
			return err
		}
		return e.Jobs.AddTx(ctx, tx, "RemoveContainer", doc.Doc{"deploymentId": id, "previousStatus": d.Status})
	})
	if err != nil {
		return err
	}
	if !ok {
		return refused
	}
	e.Jobs.Wake()
	return nil
}

// removing finds the deployment of a removal, nil when it is none any more.
func (e *Engine) removing(ctx context.Context, j jobs.Job) (*store.Deployment, error) {
	d, err := e.Store.Deployment(ctx, int64(j.Args.Int("deploymentId")))
	if errors.Is(err, store.ErrNotFound) || err == nil && d.Status != store.Removing {
		return nil, nil
	}
	return d, err
}

func (e *Engine) removeJob(ctx context.Context, j jobs.Job) error {
	d, err := e.removing(ctx, j)
	if d == nil || err != nil {
		return err
	}
	if err := e.remove(ctx, d); err != nil {
		if ctx.Err() != nil {
			return err
		}
		e.removeFailed(ctx, d, j.Args.Str("previousStatus"), upstream(err).Error())
	}
	return nil
}

func (e *Engine) removeFailed(ctx context.Context, d *store.Deployment, previous, why string) {
	step, at := d.Step, d.Step
	if previous == store.Success {
		step = "done"
	}
	if _, err := e.update(ctx, d, store.Removing, store.Fields{"status": previous, "step": step,
		"result": d.Result.With(doc.Doc{"removal_error": why, "removal_step": at})}, false); err != nil {
		e.Log.Error("Entfernen eines Containers", "deployment", d.ID, "error", err)
	}
	e.line(ctx, d.ID, 0, "error", at, "Entfernen fehlgeschlagen: "+why)
}

func (e *Engine) remove(ctx context.Context, d *store.Deployment) error {
	var dbErr error
	begin := func(step, message string) {
		if _, err := e.update(ctx, d, store.Removing, store.Fields{"step": step}, false); err != nil {
			dbErr = err
		}
		e.line(ctx, d.ID, 0, "step", step, message)
	}
	task := func(step, failed string, timeout time.Duration, start func() (string, error), c *proxmox.Client) error {
		upid, err := start()
		if err != nil {
			return err
		}
		res, err := c.Wait(ctx, upid, timeout, func(l string) { e.line(ctx, d.ID, 0, "task", step, l) })
		if err == nil && !res.OK {
			err = &Upstream{Message: failed + " fehlgeschlagen: " + res.Exit}
		}
		return err
	}

	begin("r_check", "Prüfe, ob der Container noch zu diesem Deployment gehört …")
	c, err := e.clientFor(ctx, d, 30*time.Second, "Verbindung nicht gefunden.")
	if err != nil {
		return err
	}
	if err := mustOwn(ctx, c, d); err != nil {
		if _, unread := c.LXCConfig(ctx, d.Node, d.VMID); unread != nil && gone(ctx, c, d, unread) {
			e.line(ctx, d.ID, 0, "info", "r_check", fmt.Sprintf("Container %d gibt es auf Proxmox nicht mehr.", d.VMID))
			begin("r_cleanup", "Gebe VMID und IP frei …")
			return e.removed(ctx, d, "Als entfernt vermerkt.")
		}
		var foreign *Conflict
		if errors.As(err, &foreign) {
			return &Conflict{strings.TrimRight(foreign.Message, ".") + " – aus Sicherheitsgründen nicht entfernt."}
		}
		return err
	}

	begin("r_stop", fmt.Sprintf("Stoppe Container %d …", d.VMID))
	status, err := c.LXCStatus(ctx, d.Node, d.VMID)
	if err != nil {
		return err
	}
	if status.Str("status") == "running" {
		if err := task("r_stop", "Stoppen", 3*time.Minute, func() (string, error) { return c.LXCAction(ctx, d.Node, d.VMID, "stop") }, c); err != nil {
			return err
		}
	} else {
		e.line(ctx, d.ID, 0, "info", "r_stop", "Container läuft nicht.")
	}

	begin("r_destroy", fmt.Sprintf("Lösche Container %d samt Disks auf %s …", d.VMID, d.Node))
	if dbErr != nil {
		return dbErr
	}
	if err := task("r_destroy", "Löschen", 5*time.Minute, func() (string, error) { return c.DestroyLXC(ctx, d.Node, d.VMID) }, c); err != nil {
		return err
	}

	begin("r_cleanup", "Gebe VMID und IP frei …")
	return e.removed(ctx, d, fmt.Sprintf("Container %d wurde entfernt.", d.VMID))
}

// removed ends a removal.
func (e *Engine) removed(ctx context.Context, d *store.Deployment, message string) error {
	e.forgetIPs(d.ConnectionID)
	if _, err := e.update(ctx, d, store.Removing, store.Fields{"status": store.Removed, "step": "removed",
		"result": d.Result.With(doc.Doc{"container_removed": true})}, true); err != nil {
		return err
	}
	e.line(ctx, d.ID, 0, "success", "r_cleanup", message)
	return nil
}

// gone says whether the container of a deployment, whose config cannot be read, was deleted in Proxmox. A
// refusal says nothing: the token may only have lost its rights, and then the guest is missing from every list
// as well. So Proxmox itself has to call the number free: /cluster/nextid looks at all guests, whatever the
// rights of the token. When it cannot say, the container is not gone.
func gone(ctx context.Context, c *proxmox.Client, d *store.Deployment, unread error) bool {
	var refused *proxmox.Error
	if errors.As(unread, &refused) && (refused.Status == http.StatusUnauthorized || refused.Status == http.StatusForbidden) {
		return false
	}
	free, err := c.VMIDFree(ctx, d.VMID)
	return err == nil && free
}

// ---- jobs ------------------------------------------------------------------------------------

// handlers connects the jobs of 1.x with what runs them.
func (e *Engine) handlers() {
	e.Jobs.Handle("RunDeployment", jobs.Handler{Params: []string{"deploymentId"}, Timeout: config.DeployTimeout, Run: e.deployJob, Failed: e.deployGivenUp})
	e.Jobs.Handle("RunUpdate", jobs.Handler{Params: []string{"updateRunId"}, Timeout: time.Hour, Run: e.updateJob, Failed: e.updateGivenUp})
	e.Jobs.Handle("RollbackUpdate", jobs.Handler{Params: []string{"updateRunId"}, Timeout: 15 * time.Minute, Run: e.rollbackJob,
		Failed: e.rollbackGivenUp})
	e.Jobs.Handle("CheckUpdates", jobs.Handler{Params: []string{"deploymentId"}, Timeout: 30 * time.Minute, Run: e.checkJob})
	e.Jobs.Handle("RemoveContainer", jobs.Handler{Params: []string{"deploymentId", "previousStatus"}, Timeout: 10 * time.Minute, Run: e.removeJob,
		Failed: func(ctx context.Context, j jobs.Job, err error) {
			if d, _ := e.removing(ctx, j); d != nil {
				e.removeFailed(ctx, d, j.Args.Str("previousStatus"), err.Error())
			}
		}})
	e.Jobs.Handle("SendCoreEvent", jobs.Handler{Params: []string{"event"}, Timeout: 30 * time.Second, Tries: 8, Lane: "events", Run: e.sendEvent,
		Backoff: []time.Duration{10 * time.Second, 30 * time.Second, time.Minute, 2 * time.Minute, 5 * time.Minute, 10 * time.Minute, 20 * time.Minute}})
}

const (
	deployInterrupted = "Abgebrochen: ProxApps wurde während des Ausrollens neu gestartet."
	updateInterrupted = "Abgebrochen: ProxApps wurde während des Updates neu gestartet."
	interrupted       = "Abgebrochen: ProxApps wurde währenddessen neu gestartet."
)

// Recover cleans up after the program ended in the middle of something; before Jobs.Start. What only
// waited runs on, a deployment or an update that was running has failed.
func (e *Engine) Recover(ctx context.Context) error {
	err := e.Jobs.Recover(ctx, func(j jobs.Job) (bool, error) {
		switch j.Kind {
		case "RunDeployment":
			d, err := e.Store.Deployment(ctx, int64(j.Args.Int("deploymentId")))
			if errors.Is(err, store.ErrNotFound) {
				return false, nil
			}
			return err == nil && d.Status == store.Queued, err
		case "RunUpdate", "RollbackUpdate":
			r, err := e.Store.Run(ctx, int64(j.Args.Int("updateRunId")))
			if errors.Is(err, store.ErrNotFound) {
				return false, nil
			}
			if err == nil && j.Kind == "RollbackUpdate" {
				e.line(ctx, r.DeploymentID, r.ID, "error", "u_rollback", "✖ Rollback fehlgeschlagen: "+interrupted)
				return false, nil
			}
			return err == nil && r.Status == store.Queued, err
		case "RemoveContainer":
			d, err := e.removing(ctx, j)
			if d != nil {
				e.removeFailed(ctx, d, j.Args.Str("previousStatus"), interrupted)
			}
			return false, err
		}
		return j.Kind == "SendCoreEvent", nil
	})
	if err != nil {
		return err
	}
	running, _, err := e.Store.Deployments(ctx, store.Running, 1, 0)
	if err != nil {
		return err
	}
	for _, d := range running {
		step := d.Step
		if _, err := e.update(ctx, d, store.Running, store.Fields{"status": store.Failed, "error": deployInterrupted,
			"finished_at": store.DBTime(e.Store.Now())}, true); err != nil {
			return err
		}
		e.line(ctx, d.ID, 0, "error", step, deployInterrupted)
	}
	runs, err := e.Store.RunsIn(ctx, store.Running)
	if err != nil {
		return err
	}
	for _, r := range runs {
		seen, err := e.Store.RunLastSeen(ctx, r.ID) // before the end changes it
		if err != nil {
			return err
		}
		why := updateInterrupted
		if r.Snapshot != "" && r.SnapshotExists {
			why += fmt.Sprintf(" Snapshot %s steht für einen Rollback bereit.", r.Snapshot)
		}
		if err := e.endRun(ctx, r, store.Fields{"status": store.Failed, "error": why}); err != nil {
			return err
		}
		e.line(ctx, r.DeploymentID, r.ID, "error", r.Step, why)
		e.rollBackHalfway(ctx, r, r.Step, seen)
	}
	return nil
}
