package api

import (
	"context"
	"maps"
	"net/http"
	"strconv"

	"pk95proxapps/internal/doc"
	"pk95proxapps/internal/engine"
	"pk95proxapps/internal/store"
)

func (a *API) deploymentOut(d *store.Deployment) M {
	app := a.Catalog.Get(d.AppID)
	out := M{"id": d.ID, "app_id": d.AppID, "app_name": d.AppName, "has_icon": app != nil && app.Icon != "", "connection": nil, "node": d.Node,
		"vmid": d.VMID, "hostname": d.Hostname, "net_mode": "static", "ip": d.IP, "status": d.Status, "step": d.Step, "error": d.Error,
		"cancel_requested": d.CancelRequested, "active": d.Active(), "managed": d.Managed(), "app_version": d.AppVersion, "latest_version": d.Latest,
		"app_update": engine.AppUpdate(d), "os_updates": d.OSUpdates, "has_updates": engine.HasUpdates(d), "updates_checked_at": millis(d.CheckedAt),
		"update_check_error": d.CheckError, "created_at": millis(d.CreatedAt), "finished_at": millis(d.FinishedAt)}
	if d.ConnectionID != 0 {
		out["connection"] = M{"id": d.ConnectionID, "name": d.ConnectionName}
	}
	if d.Spec.Sub("net").Str("mode") == "dhcp" {
		out["net_mode"] = "dhcp"
	}
	return out
}

func runOut(r *store.Run) M {
	label, known := engine.RunLabels[r.Status]
	if !known {
		label = r.Status
	}
	return M{"id": r.ID, "deployment_id": r.DeploymentID, "status": r.Status, "status_label": label, "trigger": r.Trigger, "step": r.Step,
		"step_label": engine.StepLabel(r.Step), "snapshot": r.Snapshot, "snapshot_exists": r.SnapshotExists, "from_version": r.FromVersion,
		"to_version": r.ToVersion, "os_packages": r.OSPackages, "error": r.Error, "active": r.Active(), "created_at": millis(r.CreatedAt),
		"started_at": millis(r.StartedAt), "finished_at": millis(r.FinishedAt)}
}

// positive reads a number of the query, def without one.
func positive(r *http.Request, name string, def int) int {
	if n, err := strconv.Atoi(r.URL.Query().Get(name)); err == nil && n > 0 {
		return n
	}
	return def
}

// page is a part of a list; one behind the end is the last one.
func (a *API) page(ctx context.Context, status string, number, size int) (M, error) {
	list, total, err := a.Store.Deployments(ctx, status, number, size)
	if err != nil {
		return nil, err
	}
	pages := max(1, (total+size-1)/size)
	if number > pages {
		return a.page(ctx, status, pages, size)
	}
	items := []M{}
	for _, d := range list {
		items = append(items, a.deploymentOut(d))
	}
	return M{"items": items, "page": number, "pages": pages, "total": total}, nil
}

func (a *API) deployments(ctx context.Context, r *http.Request) (answer, error) {
	query, number := r.URL.Query(), positive(r, "page", 1)
	if status, limit := query.Get("status"), positive(r, "limit", 0); status != "" || limit > 0 {
		size := perPage
		if limit > 0 {
			size = min(limit, 500)
		}
		list, err := a.page(ctx, status, number, size)
		if err != nil {
			return answer{}, err
		}
		active, err := a.Store.AnyActive(ctx)
		return answer{http.StatusOK, M{"list": list, "active": active}}, err
	}
	out := M{}
	for name, status := range map[string]string{"running": store.OnlyActive, "live": store.Success} {
		list, _, err := a.Store.Deployments(ctx, status, 1, 0)
		if err != nil {
			return answer{}, err
		}
		items := []M{}
		for _, d := range list {
			items = append(items, a.deploymentOut(d))
		}
		out[name] = items
	}
	history, err := a.page(ctx, store.OnlyHistory, number, perPage)
	out["history"] = history
	return answer{http.StatusOK, out}, err
}

func (a *API) deployment(ctx context.Context, r *http.Request) (answer, error) {
	d, err := a.Store.Deployment(ctx, number(r, "id"))
	if err != nil {
		return answer{}, err
	}
	found, err := a.Store.Runs(ctx, d.ID, 10)
	if err != nil {
		return answer{}, err
	}
	runs := []M{}
	for _, run := range found {
		runs = append(runs, runOut(run))
	}
	updating, err := a.Store.UpdateActive(ctx, d.ID)
	if err != nil {
		return answer{}, err
	}
	rolling, err := a.RollbackActive(ctx, d.ID)
	if err != nil {
		return answer{}, err
	}
	last, err := a.Store.LastLineID(ctx, d.ID)
	if err != nil {
		return answer{}, err
	}
	// what cannot be decrypted is not there to show
	secrets, err := a.Store.Secrets(d)
	if err != nil {
		a.Log.Warn("Passwörter eines Deployments nicht lesbar", "deployment", d.ID)
	}
	steps := func(list []engine.Step, state func(*store.Deployment, string) string) []M {
		out := []M{}
		for _, s := range list {
			out = append(out, M{"key": s.Key, "label": s.Label, "state": state(d, s.Key)})
		}
		return out
	}
	key := d.Result.Str("password_param")
	out := a.deploymentOut(d)
	maps.Copy(out, M{"spec": a.spec(d), "result": result(d), "can_manage": d.CanManage(),
		"secrets":      M{"root_password": secrets.RootPassword != "", "password": key != "" && secrets.Params[key] != ""},
		"steps":        steps(engine.DeploySteps, engine.DeployState),
		"remove_steps": steps(engine.RemoveSteps, engine.RemoveState),
		"update_runs":  runs, "update_active": updating || rolling, "rollback_active": rolling,
		"action_running": a.Acting(d.ID), "last_log_id": last})
	return ok(out)
}

// spec is what was asked for, without passwords: also those of an app whose parameter became one later.
func (a *API) spec(d *store.Deployment) doc.Doc {
	out, params := d.Spec.With(nil), doc.Doc{}
	app := a.Catalog.Get(d.AppID)
	for k, v := range d.Params() {
		if app != nil {
			if p := app.Param(k); p != nil && p.Secret() {
				continue
			}
		}
		params[k] = v
	}
	out["params"] = params
	delete(out, "root_password")
	return out
}

func result(d *store.Deployment) M {
	out := M{}
	for _, k := range []string{"url", "user", "notes", "removal_error", "removal_step"} {
		if v := d.Result.Str(k); v != "" {
			out[k] = v
		}
	}
	for _, k := range []string{"container_created", "container_removed"} {
		if d.Result.Bool(k) {
			out[k] = true
		}
	}
	return out
}

func (a *API) logs(ctx context.Context, r *http.Request) (answer, error) {
	d, err := a.Store.Deployment(ctx, number(r, "id"))
	if err != nil {
		return answer{}, err
	}
	var lines []store.Line
	last := int64(0)
	if after, err := strconv.ParseInt(r.URL.Query().Get("after"), 10, 64); err == nil {
		last = max(after, 0)
		if lines, err = a.Store.LinesAfter(ctx, d.ID, last, min(positive(r, "limit", nextLogs), nextLogs)); err != nil {
			return answer{}, err
		}
	} else if lines, err = a.Store.LastLines(ctx, d.ID, min(positive(r, "limit", firstLogs), firstLogs)); err != nil {
		return answer{}, err
	}
	out := []M{}
	for _, l := range lines {
		var run any
		if l.RunID != 0 {
			run = l.RunID
		}
		last = l.ID
		out = append(out, M{"id": l.ID, "level": l.Level, "step": l.Step, "message": l.Message, "at": millis(l.At), "update_run_id": run})
	}
	return ok(M{"lines": out, "last_id": last})
}

func (a *API) status(ctx context.Context, r *http.Request) (answer, error) {
	d, err := a.Store.Deployment(ctx, number(r, "id"))
	if err != nil {
		return answer{}, err
	}
	s := a.Status(ctx, d)
	switch {
	case s == nil:
		return ok(M{"status": nil})
	case s.Error != "":
		return ok(M{"status": s.Status, "error": s.Error})
	}
	return ok(M{"status": s.Status, "uptime": s.Uptime, "mem": s.Mem, "maxmem": s.MaxMem, "cpu": s.CPU, "cpus": s.CPUs})
}

func (a *API) secrets(ctx context.Context, r *http.Request) (answer, error) {
	d, err := a.Store.Deployment(ctx, number(r, "id"))
	if err != nil {
		return answer{}, err
	}
	p, err := a.Passwords(d)
	return answer{http.StatusOK, M{"root_password": p.Root, "password": p.App}}, err
}

func (a *API) action(ctx context.Context, r *http.Request) (answer, error) {
	in, err := body(r)
	if err != nil {
		return answer{}, err
	}
	running, err := a.Action(ctx, number(r, "id"), in.Str("action"))
	if err != nil || !running {
		return done(http.StatusNoContent, err)
	}
	return answer{http.StatusAccepted, M{"running": true}}, nil
}

// checkOne looks for updates of one container; 0 would be all of them.
func (a *API) checkOne(ctx context.Context, id int64) error {
	if id == 0 {
		return store.ErrNotFound
	}
	return a.Check(ctx, id)
}

func (a *API) update(ctx context.Context, r *http.Request) (answer, error) {
	d, err := a.Store.Deployment(ctx, number(r, "id"))
	if err != nil {
		return answer{}, err
	}
	run, err := a.Update(ctx, d, "manual")
	if err != nil {
		return answer{}, err
	}
	return answer{http.StatusAccepted, M{"run_id": run.ID}}, nil
}

func (a *API) rollback(ctx context.Context, r *http.Request) (answer, error) {
	in, err := body(r)
	if err != nil {
		return answer{}, err
	}
	run, err := a.Rollback(ctx, number(r, "id"), int64(in.Int("run_id")))
	if err != nil {
		return answer{}, err
	}
	return answer{http.StatusAccepted, M{"run_id": run.ID}}, nil
}

func (a *API) updates(ctx context.Context, _ *http.Request) (answer, error) {
	list, err := a.Store.ManagedDeployments(ctx)
	if err != nil {
		return answer{}, err
	}
	last, err := a.Store.LastRuns(ctx)
	if err != nil {
		return answer{}, err
	}
	settings, err := a.Store.Settings(ctx)
	if err != nil {
		return answer{}, err
	}
	active, err := a.Updating(ctx)
	if err != nil {
		return answer{}, err
	}
	out := []M{}
	for _, d := range list {
		item := a.deploymentOut(d)
		item["last_run"] = nil
		if r := last[d.ID]; r != nil {
			item["last_run"] = runOut(r)
		}
		out = append(out, item)
	}
	return ok(M{"deployments": out, "active": active, "pending": pending(list), "timezone": settings.Location().String()})
}
