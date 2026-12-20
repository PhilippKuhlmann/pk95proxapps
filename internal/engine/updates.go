package engine

import (
	"context"
	"database/sql"
	"errors"
	"regexp"
	"slices"
	"strings"
	"time"

	"pk95proxapps/internal/doc"
	"pk95proxapps/internal/jobs"
	"pk95proxapps/internal/store"
)

var beforeDigits = regexp.MustCompile(`^[^0-9]*`)

// bareVersion takes the part from the first digit on: "version/2026.8.5", "v17.0.2", "Forgejo 17.0.2".
func bareVersion(v string) string {
	if n := strings.TrimSpace(beforeDigits.ReplaceAllString(v, "")); n != "" {
		return n
	}
	return strings.TrimSpace(v)
}

// AppUpdate says that there is a newer version of the app, as of the last check.
func AppUpdate(d *store.Deployment) bool {
	return d.Latest != "" && d.AppVersion != "" && bareVersion(d.Latest) != bareVersion(d.AppVersion)
}

// HasUpdates says that there is anything to update.
func HasUpdates(d *store.Deployment) bool {
	return d.OSUpdates != nil && *d.OSUpdates > 0 || AppUpdate(d)
}

// RunLabels name the states of an update.
var RunLabels = map[string]string{store.Queued: "Eingeplant", store.Running: "Läuft", store.Success: "Erfolgreich",
	store.Failed: "Fehlgeschlagen", store.RolledBack: "Zurückgerollt", store.Cancelled: "Abgebrochen"}

const (
	noUpdate   = "Update nicht möglich – läuft schon eines oder ist der Container nicht verwaltet?"
	noRollback = "Rollback nicht möglich (kein Snapshot vorhanden oder ein Update läuft)."
)

// Rollbacks are the updates that are being rolled back, or wait for it.
func (e *Engine) Rollbacks(ctx context.Context) (map[int64]bool, error) {
	waiting, running, err := e.Jobs.All(ctx)
	out := map[int64]bool{}
	for _, j := range append(waiting, running...) {
		if j.Kind == "RollbackUpdate" {
			out[int64(j.Args.Int("updateRunId"))] = true
		}
	}
	return out, err
}

// RollbackActive says whether a container is being rolled back.
func (e *Engine) RollbackActive(ctx context.Context, deployment int64) (bool, error) {
	runs, err := e.Rollbacks(ctx)
	if err != nil {
		return false, err
	}
	for id := range runs {
		r, err := e.Store.Run(ctx, id)
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			return false, err
		}
		if err == nil && r.DeploymentID == deployment {
			return true, nil
		}
	}
	return false, nil
}

// updateOrRollback says whether either waits or runs for a deployment.
func (e *Engine) updateOrRollback(ctx context.Context, deployment int64) (bool, error) {
	if busy, err := e.Store.UpdateActive(ctx, deployment); busy || err != nil {
		return busy, err
	}
	return e.RollbackActive(ctx, deployment)
}

// Updating says whether anything about updates is going on: an update, a rollback or the search.
func (e *Engine) Updating(ctx context.Context) (bool, error) {
	if busy, err := e.Store.UpdateActive(ctx, 0); busy || err != nil {
		return busy, err
	}
	waiting, running, err := e.Jobs.All(ctx)
	return slices.ContainsFunc(append(waiting, running...), func(j jobs.Job) bool {
		return j.Kind == "CheckUpdates" || j.Kind == "RollbackUpdate"
	}), err
}

// Check looks for updates in the background: of one container or (0) of all.
func (e *Engine) Check(ctx context.Context, id int64) error {
	args := doc.Doc{"deploymentId": nil}
	if id != 0 {
		d, err := e.Store.Deployment(ctx, id)
		if err != nil {
			return err
		}
		if !d.Managed() {
			return &Conflict{"Dieses Deployment hat keinen verwalteten Container (mehr)."}
		}
		args["deploymentId"] = id
	}
	waiting, running, err := e.Jobs.All(ctx)
	if err != nil {
		return err
	}
	for _, j := range append(waiting, running...) {
		if j.Kind == "CheckUpdates" && int64(j.Args.Int("deploymentId")) == id {
			return nil // one is enough
		}
	}
	return e.Jobs.Add(ctx, "CheckUpdates", args)
}

// Update queues an update. Never two at once for the same container.
func (e *Engine) Update(ctx context.Context, d *store.Deployment, trigger string) (r *store.Run, err error) {
	err = e.alone(d.ID, func() error {
		r, err = e.queueUpdate(ctx, d, trigger)
		return err
	})
	return r, err
}

func (e *Engine) queueUpdate(ctx context.Context, d *store.Deployment, trigger string) (*store.Run, error) {
	if !d.Managed() {
		return nil, &Conflict{noUpdate}
	}
	if busy, err := e.RollbackActive(ctx, d.ID); busy || err != nil {
		if err == nil {
			err = &Conflict{noUpdate}
		}
		return nil, err
	}
	r, err := e.Store.CreateRun(ctx, d.ID, trigger, func(tx *sql.Tx, id int64) error {
		return e.Jobs.AddTx(ctx, tx, "RunUpdate", doc.Doc{"updateRunId": id})
	})
	if err != nil {
		return nil, err
	}
	if r == nil {
		return nil, &Conflict{noUpdate}
	}
	e.Jobs.Wake()
	return r, nil
}

// UpdateAll queues an update for every container that has something to update.
func (e *Engine) UpdateAll(ctx context.Context) (int, error) {
	list, err := e.Store.ManagedDeployments(ctx)
	if err != nil {
		return 0, err
	}
	n := 0
	for _, d := range list {
		if !HasUpdates(d) {
			continue
		}
		_, err := e.Update(ctx, d, "manual")
		var busy *Conflict
		if err != nil && !errors.As(err, &busy) {
			return n, err
		}
		if err == nil {
			n++
		}
	}
	return n, nil
}

// Rollback queues the way back to the snapshot from before an update of a deployment.
func (e *Engine) Rollback(ctx context.Context, deployment, run int64) (r *store.Run, err error) {
	err = e.alone(deployment, func() error {
		r, err = e.queueRollback(ctx, deployment, run)
		return err
	})
	return r, err
}

func (e *Engine) queueRollback(ctx context.Context, deployment, run int64) (*store.Run, error) {
	r, err := e.Store.Run(ctx, run)
	if err != nil {
		return nil, err
	}
	if r.DeploymentID != deployment {
		return nil, store.ErrNotFound
	}
	d, err := e.Store.Deployment(ctx, deployment)
	if err != nil {
		return nil, err
	}
	updating, err := e.Store.UpdateActive(ctx, deployment)
	if err != nil {
		return nil, err
	}
	rolling, err := e.RollbackActive(ctx, deployment)
	if err != nil {
		return nil, err
	}
	if r.Snapshot == "" || !r.SnapshotExists || r.Active() || !d.Managed() || updating || rolling {
		return nil, &Conflict{noRollback}
	}
	return r, e.Jobs.Add(ctx, "RollbackUpdate", doc.Doc{"updateRunId": run})
}

// endRun writes the end of an update and tells PK95 Core.
func (e *Engine) endRun(ctx context.Context, r *store.Run, f store.Fields) error {
	ctx = context.WithoutCancel(ctx)
	f["finished_at"] = store.DBTime(e.Store.Now())
	return e.changeRun(ctx, r, f)
}

func (e *Engine) changeRun(ctx context.Context, r *store.Run, f store.Fields) error {
	ctx = context.WithoutCancel(ctx)
	var now *store.Run
	_, err := e.Store.SetRunFrom(ctx, r.ID, "", f, func(tx *sql.Tx) (err error) {
		if now, err = e.Store.RunTx(ctx, tx, r.ID); err != nil || now.Status == r.Status {
			return err
		}
		d, err := e.Store.DeploymentTx(ctx, tx, r.DeploymentID)
		if err != nil {
			return err
		}
		return e.tell(ctx, tx, runEvent(now, d))
	})
	if err == nil && now != nil {
		*r = *now
		e.Jobs.Wake()
	}
	return err
}

// AutoUpdate belongs to the minute timer: once a day, in the minute from the settings, it checks every
// container and updates those that have something to update.
func (e *Engine) AutoUpdate(ctx context.Context) error {
	v, err := e.Store.Settings(ctx)
	if err != nil || !v.AutoUpdateEnabled {
		return err
	}
	now := e.Store.Now().In(v.Location())
	if now.Format("15:04") != v.AutoUpdateTime {
		return nil
	}
	const key = "auto_update_last_run"
	var last string
	if _, err := e.Store.State(ctx, key, &last); err != nil {
		e.Log.Warn("Update-Fenster", "error", err)
	}
	today := now.Format(time.DateOnly)
	if last == today {
		return nil
	}
	if err := e.Store.PutState(ctx, key, today); err != nil {
		return err
	}
	list, err := e.Store.ManagedDeployments(ctx)
	if err != nil {
		return err
	}
	queued := 0
	for _, d := range list {
		if busy, err := e.Store.UpdateActive(ctx, d.ID); busy || err != nil {
			continue
		}
		if err := e.lookForUpdates(ctx, d); err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			e.Log.Warn("Update-Fenster", "host", d.Hostname, "error", err)
			continue
		}
		if d.CheckError != "" || !HasUpdates(d) {
			continue
		}
		if _, err := e.Update(ctx, d, "schedule"); err == nil {
			queued++
		}
	}
	e.Log.Info("Update-Fenster", "queued", queued)
	return nil
}

func (e *Engine) checkJob(ctx context.Context, j jobs.Job) error {
	var list []*store.Deployment
	if id := int64(j.Args.Int("deploymentId")); id != 0 {
		d, err := e.Store.Deployment(ctx, id)
		if errors.Is(err, store.ErrNotFound) || err == nil && !d.Managed() {
			return nil
		}
		if err != nil {
			return err
		}
		list = append(list, d)
	} else {
		var err error
		if list, err = e.Store.ManagedDeployments(ctx); err != nil {
			return err
		}
	}
	for _, d := range list {
		if busy, err := e.Store.UpdateActive(ctx, d.ID); busy || err != nil {
			continue
		}
		if err := e.lookForUpdates(ctx, d); err != nil && ctx.Err() != nil {
			return ctx.Err()
		}
	}
	return nil
}
