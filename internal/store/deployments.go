package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"pk95proxapps/internal/doc"
)

// States of a deployment.
const (
	Queued    = "queued"
	Running   = "running"
	Removing  = "removing" // its container is being removed; VMID and IP stay taken
	Success   = "success"
	Failed    = "failed"
	Cancelled = "cancelled"
	Removed   = "removed"

	RolledBack = "rolled_back" // only an update
)

// States in the order they are shown.
var States = []string{Queued, Running, Removing, Success, Failed, Cancelled, Removed}

const active = `('queued', 'running', 'removing')`

// Deployment is one app rolled out as a container.
type Deployment struct {
	ID                   int64
	AppID, AppName       string
	ConnectionID         int64 // 0 = the connection was deleted
	ConnectionName       string
	Node                 string
	VMID                 int
	Hostname, IP         string
	Status, Step, Error  string
	Spec, Result         doc.Doc
	CancelRequested      bool
	AppVersion, Latest   string
	OSUpdates            *int
	CheckedAt            Time
	CheckError           string
	CreatedAt, UpdatedAt Time
	FinishedAt           Time
	encrypted            string
}

// Active says that something is running on it.
func (d *Deployment) Active() bool {
	return d.Status == Queued || d.Status == Running || d.Status == Removing
}

// Managed says that its container exists and gets updates.
func (d *Deployment) Managed() bool {
	return d.Status == Success && d.ConnectionID != 0 && !d.Result.Bool("container_removed")
}

// CanManage says that start, stop and remove are possible: a container exists and nothing is running.
func (d *Deployment) CanManage() bool {
	if d.ConnectionID == 0 {
		return false
	}
	return d.Status == Success || (d.Status == Failed || d.Status == Cancelled) &&
		d.Result.Bool("container_created") && !d.Result.Bool("container_removed")
}

// Params are the values the app was installed with, without the secret ones.
func (d *Deployment) Params() doc.Doc { return d.Spec.Sub("params") }

const deploymentColumns = `SELECT d.id, d.app_id, d.app_name, coalesce(d.connection_id, 0), coalesce(c.name, ''), d.node, d.vmid, d.hostname,
	coalesce(d.ip, ''), d.status, coalesce(d.step, ''), d.spec, coalesce(d.secrets, ''), d.result, coalesce(d.error, ''), d.cancel_requested,
	d.finished_at, d.created_at, d.updated_at, coalesce(d.app_version, ''), coalesce(d.latest_version, ''), d.os_updates,
	d.updates_checked_at, coalesce(d.update_check_error, '')
	FROM deployments d LEFT JOIN connections c ON c.id = d.connection_id `

func scanDeployment(row scanner) (*Deployment, error) {
	var d Deployment
	err := row.Scan(&d.ID, &d.AppID, &d.AppName, &d.ConnectionID, &d.ConnectionName, &d.Node, &d.VMID, &d.Hostname, &d.IP, &d.Status,
		&d.Step, &d.Spec, &d.encrypted, &d.Result, &d.Error, &d.CancelRequested, &d.FinishedAt, &d.CreatedAt, &d.UpdatedAt,
		&d.AppVersion, &d.Latest, &d.OSUpdates, &d.CheckedAt, &d.CheckError)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return &d, err
}

func (s *Store) Deployment(ctx context.Context, id int64) (*Deployment, error) {
	return scanDeployment(s.DB.QueryRowContext(ctx, deploymentColumns+`WHERE d.id = ?`, id))
}

// DeploymentTx reads it inside a transaction.
func (s *Store) DeploymentTx(ctx context.Context, tx *sql.Tx, id int64) (*Deployment, error) {
	return scanDeployment(tx.QueryRowContext(ctx, deploymentColumns+`WHERE d.id = ?`, id))
}

// Filters of Deployments. A state is a filter as well.
const (
	All         = ""
	OnlyActive  = "active"
	OnlyHistory = "history" // failed, cancelled, removed
)

func filter(v string) (string, []any) {
	switch v {
	case All:
		return "1", nil
	case OnlyActive:
		return "d.status IN " + active, nil
	case OnlyHistory:
		return "d.status NOT IN ('queued', 'running', 'removing', 'success')", nil
	}
	return "d.status = ?", []any{v}
}

// Deployments returns a page of them, newest first, and how many there are. perPage 0 = all.
func (s *Store) Deployments(ctx context.Context, status string, page, perPage int) ([]*Deployment, int, error) {
	where, args := filter(status)
	var total int
	if err := s.DB.QueryRowContext(ctx, `SELECT count(*) FROM deployments d WHERE `+where, args...).Scan(&total); err != nil {
		return nil, 0, err
	}
	limit := ""
	if perPage > 0 {
		limit = fmt.Sprintf(" LIMIT %d OFFSET %d", perPage, (max(page, 1)-1)*perPage)
	}
	out, err := list(ctx, s.DB, scanDeployment, deploymentColumns+`WHERE `+where+` ORDER BY d.id DESC`+limit, args...)
	return out, total, err
}

// ManagedDeployments are those that get updates, by hostname.
func (s *Store) ManagedDeployments(ctx context.Context) ([]*Deployment, error) {
	out, err := list(ctx, s.DB, scanDeployment, deploymentColumns+`WHERE d.status = 'success' AND d.connection_id IS NOT NULL ORDER BY d.hostname, d.id`)
	return slices.DeleteFunc(out, func(d *Deployment) bool { return !d.Managed() }), err
}

// CountByState counts the deployments; every state is there.
func (s *Store) CountByState(ctx context.Context) (map[string]int, error) {
	out := map[string]int{}
	for _, state := range States {
		out[state] = 0
	}
	return out, s.count(ctx, out, `SELECT status, count(*) FROM deployments GROUP BY status`)
}

// CountByApp counts the deployments that succeeded, by app.
func (s *Store) CountByApp(ctx context.Context) (map[string]int, error) {
	out := map[string]int{}
	return out, s.count(ctx, out, `SELECT app_id, count(*) FROM deployments WHERE status = 'success' GROUP BY app_id`)
}

func (s *Store) count(ctx context.Context, out map[string]int, query string) error {
	rows, err := s.DB.QueryContext(ctx, query)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var key string
		var n int
		if err := rows.Scan(&key, &n); err != nil {
			return err
		}
		out[key] = n
	}
	return rows.Err()
}

// AnyActive says whether something is running.
func (s *Store) AnyActive(ctx context.Context) (yes bool, err error) {
	err = s.DB.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM deployments WHERE status IN `+active+`)`).Scan(&yes)
	return yes, err
}

// VMIDBusy says whether a deployment that is running has the number.
func (s *Store) VMIDBusy(ctx context.Context, vmid int) (busy bool, err error) {
	err = s.DB.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM deployments WHERE vmid = ? AND status IN `+active+`)`, vmid).Scan(&busy)
	return busy, err
}

// Reserved is what a running deployment takes although Proxmox may not know it yet.
type Reserved struct {
	VMID         int
	Hostname, IP string
	ConnectionID int64
}

func (s *Store) Reserved(ctx context.Context) ([]Reserved, error) {
	return list(ctx, s.DB, func(row scanner) (r Reserved, err error) {
		err = row.Scan(&r.VMID, &r.Hostname, &r.IP, &r.ConnectionID)
		return r, err
	}, `SELECT vmid, hostname, coalesce(ip, ''), coalesce(connection_id, 0) FROM deployments WHERE status IN `+active+` ORDER BY id`)
}

// Secrets are the passwords of a deployment.
type Secrets struct {
	RootPassword string
	Params       map[string]string
}

// List are all values, to hide them in the log.
func (v Secrets) List() []string {
	out := []string{}
	for _, p := range append([]string{v.RootPassword}, slices.Sorted(maps.Values(v.Params))...) {
		if p != "" {
			out = append(out, p)
		}
	}
	// the longest first: one may be part of another
	slices.SortStableFunc(out, func(a, b string) int { return len(b) - len(a) })
	return out
}

func (s *Store) encodeSecrets(v Secrets) (string, error) {
	params := v.Params
	if params == nil {
		params = map[string]string{}
	}
	raw, err := encodeJSON(map[string]any{"root_password": v.RootPassword, "params": params})
	if err != nil {
		return "", err
	}
	return s.Crypt.Encrypt(raw)
}

// Secrets decrypts the passwords of a deployment.
func (s *Store) Secrets(d *Deployment) (Secrets, error) {
	out := Secrets{Params: map[string]string{}}
	if d.encrypted == "" {
		return out, nil
	}
	raw, err := s.Crypt.Decrypt(d.encrypted)
	if err != nil {
		return out, err
	}
	fields, err := doc.Parse([]byte(raw))
	if err != nil {
		return out, errors.New("die gespeicherten Passwörter sind nicht lesbar")
	}
	out.RootPassword = fields.Str("root_password")
	for k := range fields.Sub("params") {
		out.Params[k] = fields.Sub("params").Str(k)
	}
	return out, nil
}

// CreateDeployment saves a new one with its first log line; then runs in the same transaction.
func (s *Store) CreateDeployment(ctx context.Context, d *Deployment, secrets Secrets, line string, then func(*sql.Tx) error) error {
	encrypted, err := s.encodeSecrets(secrets)
	if err != nil {
		return err
	}
	now := DBTime(s.now())
	return s.Tx(ctx, func(tx *sql.Tx) error {
		err := tx.QueryRowContext(ctx, `INSERT INTO deployments (app_id, app_name, connection_id, node, vmid, hostname, ip, status, step, spec, secrets,
			cancel_requested, created_at, updated_at) VALUES (?, ?, nullif(?, 0), ?, ?, ?, nullif(?, ''), 'queued', 'validate', ?, ?, 0, ?, ?) RETURNING id`,
			d.AppID, d.AppName, d.ConnectionID, d.Node, d.VMID, d.Hostname, d.IP, d.Spec, encrypted, now, now).Scan(&d.ID)
		if err != nil {
			return err
		}
		if err := s.addLog(ctx, tx, d.ID, 0, "info", "validate", line); err != nil {
			return err
		}
		return then(tx)
	})
}

// Fields are columns to change. The names come from the program, never from a request.
type Fields map[string]any

func (s *Store) set(ctx context.Context, db execer, table string, id int64, f Fields, where string, args ...any) (bool, error) {
	f = maps.Clone(f)
	f["updated_at"] = DBTime(s.now())
	var names []string
	var values []any
	for _, k := range slices.Sorted(maps.Keys(f)) {
		names, values = append(names, k+" = ?"), append(values, f[k])
	}
	if where != "" {
		where = " AND " + where
	}
	values = append(append(values, id), args...)
	err := found(db.ExecContext(ctx, `UPDATE `+table+` SET `+strings.Join(names, ", ")+` WHERE id = ?`+where, values...))
	if errors.Is(err, ErrNotFound) {
		return false, nil
	}
	return err == nil, err
}

// SetDeployment changes a deployment.
func (s *Store) SetDeployment(ctx context.Context, id int64, f Fields) error {
	ok, err := s.set(ctx, s.DB, "deployments", id, f, "")
	if err == nil && !ok {
		return ErrNotFound
	}
	return err
}

// SetDeploymentFrom changes a deployment only while it has the state ("" = any); then runs in the same
// transaction. false = it no longer has the state.
func (s *Store) SetDeploymentFrom(ctx context.Context, id int64, state string, f Fields, then func(*sql.Tx) error) (bool, error) {
	return s.setFrom(ctx, "deployments", id, state, f, then)
}

// SetRunFrom does the same with an update.
func (s *Store) SetRunFrom(ctx context.Context, id int64, state string, f Fields, then func(*sql.Tx) error) (bool, error) {
	return s.setFrom(ctx, "update_runs", id, state, f, then)
}

func (s *Store) setFrom(ctx context.Context, table string, id int64, state string, f Fields, then func(*sql.Tx) error) (changed bool, err error) {
	err = s.Tx(ctx, func(tx *sql.Tx) error {
		if changed, err = s.set(ctx, tx, table, id, f, "? IN ('', status)", state); err != nil || !changed || then == nil {
			return err
		}
		return then(tx)
	})
	return changed && err == nil, err
}

// SetSecrets replaces the passwords.
func (s *Store) SetSecrets(ctx context.Context, id int64, v Secrets) error {
	encrypted, err := s.encodeSecrets(v)
	if err != nil {
		return err
	}
	return s.SetDeployment(ctx, id, Fields{"secrets": encrypted})
}

// DeleteDeployment removes the entry with its log, not the container; false = it is running.
func (s *Store) DeleteDeployment(ctx context.Context, id int64) (bool, error) {
	err := found(s.DB.ExecContext(ctx, `DELETE FROM deployments WHERE id = ? AND status NOT IN `+active, id))
	if !errors.Is(err, ErrNotFound) {
		return err == nil, err
	}
	_, err = s.Deployment(ctx, id)
	return false, err
}

// ---- log -------------------------------------------------------------------------------------

// Line is a line of a deployment's log.
type Line struct {
	ID                   int64
	RunID                int64 // the update it belongs to, 0 = none
	Level, Step, Message string
	At                   Time
}

// Levels of a line.
var Levels = []string{"info", "step", "task", "out", "error", "success"}

const maxMessage = 4000 // characters

// AddLog writes a line.
func (s *Store) AddLog(ctx context.Context, deployment, run int64, level, step, message string) error {
	return s.addLog(ctx, s.DB, deployment, run, level, step, message)
}

// AddLogTx writes a line in a transaction.
func (s *Store) AddLogTx(ctx context.Context, tx *sql.Tx, deployment int64, level, step, message string) error {
	return s.addLog(ctx, tx, deployment, 0, level, step, message)
}

func (s *Store) addLog(ctx context.Context, db execer, deployment, run int64, level, step, message string) error {
	if !slices.Contains(Levels, level) {
		level = "info"
	}
	message = strings.ToValidUTF8(message, "?")
	if utf8.RuneCountInString(message) > maxMessage {
		message = string([]rune(message)[:maxMessage])
	}
	_, err := db.ExecContext(ctx, `INSERT INTO deployment_logs (deployment_id, update_run_id, level, step, message, created_at)
		VALUES (?, nullif(?, 0), ?, nullif(?, ''), ?, ?)`, deployment, run, level, step, message, DBTime(s.now()))
	return err
}

func scanLine(row scanner) (l Line, err error) {
	err = row.Scan(&l.ID, &l.RunID, &l.Level, &l.Step, &l.Message, &l.At)
	return l, err
}

const lineColumns = `SELECT id, coalesce(update_run_id, 0), level, coalesce(step, ''), message, created_at FROM deployment_logs WHERE deployment_id = ? `

// LastLines are the newest lines, oldest first.
func (s *Store) LastLines(ctx context.Context, deployment int64, limit int) ([]Line, error) {
	out, err := list(ctx, s.DB, scanLine, lineColumns+`ORDER BY id DESC LIMIT ?`, deployment, limit)
	slices.Reverse(out)
	return out, err
}

// LinesAfter are the lines after one, oldest first.
func (s *Store) LinesAfter(ctx context.Context, deployment, after int64, limit int) ([]Line, error) {
	return list(ctx, s.DB, scanLine, lineColumns+`AND id > ? ORDER BY id LIMIT ?`, deployment, after, limit)
}

// LastLineID is the id of the newest line, 0 without one.
func (s *Store) LastLineID(ctx context.Context, deployment int64) (id int64, err error) {
	err = s.DB.QueryRowContext(ctx, `SELECT coalesce(max(id), 0) FROM deployment_logs WHERE deployment_id = ?`, deployment).Scan(&id)
	return id, err
}

// ---- updates ---------------------------------------------------------------------------------

// Run is one update of a container.
type Run struct {
	ID, DeploymentID       int64
	Status, Trigger, Step  string // Trigger: manual or schedule
	Snapshot               string
	SnapshotExists         bool
	FromVersion, ToVersion string
	OSPackages             *int
	Error                  string
	CreatedAt              Time
	StartedAt, FinishedAt  Time
}

func (r *Run) Active() bool { return r.Status == Queued || r.Status == Running }

// RunLastSeen is when a run last changed or wrote a line of its log.
func (s *Store) RunLastSeen(ctx context.Context, id int64) (time.Time, error) {
	var run, line Time
	err := s.DB.QueryRowContext(ctx, `SELECT r.updated_at, (SELECT max(l.created_at) FROM deployment_logs l WHERE l.update_run_id = r.id)
		FROM update_runs r WHERE r.id = ?`, id).Scan(&run, &line)
	if line.After(run.Time) {
		return line.Time, err
	}
	return run.Time, err
}

// SnapshotSince says whether an update left a snapshot of the deployment, taken before t (or in the same
// second), that still exists.
func (s *Store) SnapshotSince(ctx context.Context, deployment int64, t time.Time) (yes bool, err error) {
	err = s.DB.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM update_runs WHERE deployment_id = ? AND snapshot_exists = 1 AND created_at <= ?)`,
		deployment, DBTime(t)).Scan(&yes)
	return yes, err
}

const runColumns = `SELECT id, deployment_id, status, trigger, coalesce(step, ''), coalesce(snapshot, ''), snapshot_exists, coalesce(from_version, ''),
	coalesce(to_version, ''), os_packages, coalesce(error, ''), created_at, started_at, finished_at FROM update_runs `

func scanRun(row scanner) (*Run, error) {
	var r Run
	err := row.Scan(&r.ID, &r.DeploymentID, &r.Status, &r.Trigger, &r.Step, &r.Snapshot, &r.SnapshotExists, &r.FromVersion, &r.ToVersion,
		&r.OSPackages, &r.Error, &r.CreatedAt, &r.StartedAt, &r.FinishedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return &r, err
}

func (s *Store) Run(ctx context.Context, id int64) (*Run, error) {
	return scanRun(s.DB.QueryRowContext(ctx, runColumns+`WHERE id = ?`, id))
}

// RunTx reads it inside a transaction.
func (s *Store) RunTx(ctx context.Context, tx *sql.Tx, id int64) (*Run, error) {
	return scanRun(tx.QueryRowContext(ctx, runColumns+`WHERE id = ?`, id))
}

// Runs are the newest updates of a deployment.
func (s *Store) Runs(ctx context.Context, deployment int64, limit int) ([]*Run, error) {
	return list(ctx, s.DB, scanRun, runColumns+`WHERE deployment_id = ? ORDER BY id DESC LIMIT ?`, deployment, limit)
}

// RunsIn are the updates with a state.
func (s *Store) RunsIn(ctx context.Context, state string) ([]*Run, error) {
	return list(ctx, s.DB, scanRun, runColumns+`WHERE status = ? ORDER BY id`, state)
}

// LastRuns are the newest update of every deployment.
func (s *Store) LastRuns(ctx context.Context) (map[int64]*Run, error) {
	runs, err := list(ctx, s.DB, scanRun, runColumns+`WHERE id IN (SELECT max(id) FROM update_runs GROUP BY deployment_id)`)
	out := make(map[int64]*Run, len(runs))
	for _, r := range runs {
		out[r.DeploymentID] = r
	}
	return out, err
}

// UpdateActive says whether an update waits or runs: of one deployment or (0) of any.
func (s *Store) UpdateActive(ctx context.Context, deployment int64) (yes bool, err error) {
	err = s.DB.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM update_runs WHERE status IN ('queued', 'running') AND ? IN (0, deployment_id))`,
		deployment).Scan(&yes)
	return yes, err
}

// CreateRun queues an update unless one waits or runs already (nil); then runs in the same transaction.
func (s *Store) CreateRun(ctx context.Context, deployment int64, trigger string, then func(*sql.Tx, int64) error) (*Run, error) {
	var id int64
	now := DBTime(s.now())
	err := s.Tx(ctx, func(tx *sql.Tx) error {
		err := tx.QueryRowContext(ctx, `INSERT INTO update_runs (deployment_id, status, trigger, snapshot_exists, created_at, updated_at)
			SELECT ?, 'queued', ?, 0, ?, ? WHERE NOT EXISTS (SELECT 1 FROM update_runs WHERE deployment_id = ? AND status IN ('queued', 'running'))
			RETURNING id`, deployment, trigger, now, now, deployment).Scan(&id)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		return then(tx, id)
	})
	if err != nil || id == 0 {
		return nil, err
	}
	return s.Run(ctx, id)
}

// SetRun changes an update.
func (s *Store) SetRun(ctx context.Context, id int64, f Fields) error {
	ok, err := s.set(ctx, s.DB, "update_runs", id, f, "")
	if err == nil && !ok {
		return ErrNotFound
	}
	return err
}

// ClaimRun starts a waiting update; false = it does not wait any more.
func (s *Store) ClaimRun(ctx context.Context, id int64) (bool, error) {
	return s.set(ctx, s.DB, "update_runs", id, Fields{"status": Running, "started_at": DBTime(s.now())}, "status = 'queued'")
}

// SnapshotGone notes that a snapshot was deleted.
func (s *Store) SnapshotGone(ctx context.Context, deployment int64, name string) error {
	_, err := s.DB.ExecContext(ctx, `UPDATE update_runs SET snapshot_exists = 0 WHERE deployment_id = ? AND snapshot = ?`, deployment, name)
	return err
}
