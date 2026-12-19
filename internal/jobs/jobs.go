// Package jobs runs work in the background. Its queue is the table "jobs" of 1.x with the payloads of
// Laravel: what 1.7 left there runs on after the update, what 2.x leaves there runs on after going back.
package jobs

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"runtime/debug"
	"strings"
	"sync"
	"time"

	"pk95proxapps/internal/doc"
	"pk95proxapps/internal/laravel"
	"pk95proxapps/internal/store"
)

// Job is an entry of the queue. Kind is the name of the PHP class, without its namespace.
type Job struct {
	ID       int64
	Kind     string
	Args     doc.Doc
	Attempts int // with this one
}

// Handler runs the jobs of a kind.
type Handler struct {
	Run     func(context.Context, Job) error
	Params  []string // names of the arguments in the order PHP declares them
	Timeout time.Duration
	Failed  func(context.Context, Job, error) // the job is given up

	Tries   int // 0 = once
	Backoff []time.Duration
	Lane    string // jobs of a lane wait only for each other; "" is the common one
}

// ErrTimeout is the cause of the end of a job that took too long.
var ErrTimeout = errors.New("Zeitüberschreitung des Hintergrundprozesses")

type Queue struct {
	store    *store.Store
	log      *slog.Logger
	handlers map[string]Handler

	mu   sync.Mutex
	wake chan struct{} // closed and replaced when there may be new work
	wg   sync.WaitGroup
}

const (
	namespace = `App\Jobs\`
	poll      = 2 * time.Second
)

func New(s *store.Store, log *slog.Logger) *Queue {
	return &Queue{store: s, log: log, handlers: map[string]Handler{}, wake: make(chan struct{})}
}

// Handle sets what runs the jobs of a kind. All of them have to be there before Start.
func (q *Queue) Handle(kind string, h Handler) { q.handlers[kind] = h }

// Add puts a job into the queue.
func (q *Queue) Add(ctx context.Context, kind string, args doc.Doc) error {
	err := q.add(ctx, q.store.DB, kind, args)
	q.Wake()
	return err
}

// AddTx puts a job into the queue together with other changes; call Wake after the commit.
func (q *Queue) AddTx(ctx context.Context, tx *sql.Tx, kind string, args doc.Doc) error {
	return q.add(ctx, tx, kind, args)
}

type execer interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
}

func (q *Queue) add(ctx context.Context, db execer, kind string, args doc.Doc) error {
	h, ok := q.handlers[kind]
	if !ok {
		return fmt.Errorf("unbekannter Auftrag %q", kind)
	}
	command := laravel.Object{Class: namespace + kind}
	for _, name := range h.Params {
		command.Props = append(command.Props, laravel.Prop{Name: name, Value: plain(args[name])})
	}
	text, err := laravel.Serialize(command)
	if err != nil {
		return err
	}
	var backoff any
	if len(h.Backoff) > 0 {
		var seconds []string
		for _, b := range h.Backoff {
			seconds = append(seconds, fmt.Sprint(int(b.Seconds())))
		}
		backoff = strings.Join(seconds, ",")
	}
	now := q.store.Now().Unix()
	payload, err := json.Marshal(map[string]any{
		"uuid": uuid(), "displayName": namespace + kind, "job": `Illuminate\Queue\CallQueuedHandler@call`,
		"maxTries": max(h.Tries, 1), "maxExceptions": nil, "failOnTimeout": h.Tries <= 1, "backoff": backoff,
		"timeout": int(h.Timeout.Seconds()), "retryUntil": nil,
		"data":      map[string]any{"commandName": namespace + kind, "command": text, "batchId": nil},
		"createdAt": now, "delay": nil,
	})
	if err != nil {
		return err
	}
	_, err = db.ExecContext(ctx, `INSERT INTO jobs (queue, payload, attempts, reserved_at, available_at, created_at)
		VALUES ('default', ?, 0, NULL, ?, ?)`, string(payload), now, now)
	return err
}

// plain turns the values of a Doc into those PHP gets to see.
func plain(v any) any {
	switch v := v.(type) {
	case json.Number:
		if n, err := v.Int64(); err == nil {
			return n
		}
		return v.String()
	case doc.Doc:
		return plain(map[string]any(v))
	case map[string]any:
		out := make(map[string]any, len(v))
		for k, x := range v {
			out[k] = plain(x)
		}
		return out
	}
	return v
}

func uuid() string {
	var b [16]byte
	rand.Read(b[:])
	b[6], b[8] = b[6]&0x0f|0x40, b[8]&0x3f|0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[:4], b[4:6], b[6:8], b[8:10], b[10:])
}

// Wake makes the workers look for jobs at once.
func (q *Queue) Wake() {
	q.mu.Lock()
	defer q.mu.Unlock()
	close(q.wake)
	q.wake = make(chan struct{})
}

func (q *Queue) awake() <-chan struct{} {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.wake
}

// read takes the payload of Laravel apart.
func read(id int64, payload string, attempts int) (Job, error) {
	j := Job{ID: id, Attempts: attempts}
	p, err := doc.Parse([]byte(payload))
	if err != nil {
		return j, errors.New("der Auftrag ist nicht lesbar")
	}
	j.Kind = strings.TrimPrefix(p.Str("displayName"), namespace)
	command, err := laravel.Unserialize(p.Sub("data").Str("command"))
	if err != nil {
		return j, fmt.Errorf("der Auftrag ist nicht lesbar: %w", err)
	}
	object, ok := command.(laravel.Object)
	if !ok || object.Class != namespace+j.Kind {
		return j, errors.New("der Auftrag ist nicht lesbar")
	}
	j.Args = doc.Doc{}
	for _, prop := range object.Props {
		j.Args[prop.Name] = prop.Value
	}
	return j, nil
}

// All are the jobs that wait or run.
func (q *Queue) All(ctx context.Context) (waiting, running []Job, err error) {
	rows, err := q.store.DB.QueryContext(ctx, `SELECT id, payload, attempts, reserved_at IS NOT NULL FROM jobs ORDER BY id`)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		var payload string
		var attempts int
		var reserved bool
		if err := rows.Scan(&id, &payload, &attempts, &reserved); err != nil {
			return nil, nil, err
		}
		j, err := read(id, payload, attempts)
		if err != nil {
			j.Kind = "" // the worker sorts it out
		}
		if reserved {
			running = append(running, j)
		} else {
			waiting = append(waiting, j)
		}
	}
	return waiting, running, rows.Err()
}

// Recover looks at the jobs that ran when the program ended, before Start. Those for which again says
// yes run once more, the others are dropped. A job nobody can read waits for the worker.
func (q *Queue) Recover(ctx context.Context, again func(Job) (bool, error)) error {
	_, running, err := q.All(ctx)
	if err != nil {
		return err
	}
	for _, j := range running {
		yes := j.Kind == ""
		if !yes {
			if yes, err = again(j); err != nil {
				return err
			}
		}
		if !yes {
			err = q.done(ctx, j.ID)
		} else {
			// the try that was cut off does not count, 1.x would give the job up otherwise
			_, err = q.store.DB.ExecContext(ctx, `UPDATE jobs SET reserved_at = NULL, attempts = max(attempts - 1, 0) WHERE id = ?`, j.ID)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

func (q *Queue) done(ctx context.Context, id int64) error {
	_, err := q.store.DB.ExecContext(ctx, `DELETE FROM jobs WHERE id = ?`, id)
	return err
}

// Start runs the jobs until ctx ends: those of the common lane in so many workers, every other lane
// in one of its own.
func (q *Queue) Start(ctx context.Context, workers int) {
	lanes := map[string]bool{}
	for _, h := range q.handlers {
		if h.Lane != "" && !lanes[h.Lane] {
			lanes[h.Lane] = true
			q.wg.Go(func() { q.work(ctx, h.Lane) })
		}
	}
	for range workers {
		q.wg.Go(func() { q.work(ctx, "") })
	}
}

// Wait waits for the end of the workers after their context ended; false = they still run. A job that
// was cut off stays in the queue, Recover decides about it at the next start.
func (q *Queue) Wait(timeout time.Duration) bool {
	done := make(chan struct{})
	go func() { q.wg.Wait(); close(done) }()
	select {
	case <-done:
		return true
	case <-time.After(timeout):
		return false
	}
}

func (q *Queue) work(ctx context.Context, lane string) {
	for ctx.Err() == nil {
		wake := q.awake() // before looking, so that nothing is missed
		ran, err := q.next(ctx, lane)
		if err != nil && ctx.Err() == nil {
			q.log.Error("Warteschlange", "error", err)
			ran = false
		}
		if ran {
			continue
		}
		select {
		case <-ctx.Done():
		case <-wake:
		case <-time.After(poll):
		}
	}
}

// RunAll runs what is waiting right now, one after the other, for tests.
func (q *Queue) RunAll(ctx context.Context) error {
	lanes := map[string]bool{"": true}
	for _, h := range q.handlers {
		lanes[h.Lane] = true
	}
	for again := true; again; {
		again = false
		for lane := range lanes {
			ran, err := q.next(ctx, lane)
			if err != nil {
				return err
			}
			again = again || ran
		}
	}
	return nil
}

// next runs a job; false = there was none.
func (q *Queue) next(ctx context.Context, lane string) (bool, error) {
	var kinds []any
	for kind, h := range q.handlers {
		if h.Lane != "" && (lane == "" || h.Lane == lane) {
			kinds = append(kinds, namespace+kind)
		}
	}
	// the common lane takes everything no other one takes, also what nobody knows
	in := "IN"
	if lane == "" {
		in = "NOT IN"
	}
	marks := strings.TrimSuffix(strings.Repeat("?, ", len(kinds)), ", ")
	now := q.store.Now().Unix()
	args := append([]any{now, now}, kinds...)
	var id int64
	var payload string
	var attempts int
	err := q.store.DB.QueryRowContext(ctx, `UPDATE jobs SET reserved_at = ?, attempts = attempts + 1 WHERE id = (
			SELECT id FROM jobs WHERE reserved_at IS NULL AND available_at <= ?
			AND coalesce(CASE WHEN json_valid(payload) THEN json_extract(payload, '$.displayName') END, '') `+in+` (`+marks+`)
			ORDER BY id LIMIT 1) RETURNING id, payload, attempts`, args...).Scan(&id, &payload, &attempts)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}

	// what follows has to be written also when the program ends right now
	keep := context.WithoutCancel(ctx)
	job, err := read(id, payload, attempts)
	h, known := q.handlers[job.Kind]
	if err == nil && !known {
		err = fmt.Errorf("unbekannter Auftrag %q", job.Kind)
	}
	if err != nil {
		q.log.Error("Auftrag verworfen", "id", id, "error", err)
		return true, q.giveUp(keep, id, payload, err)
	}

	run, cancel := context.WithTimeoutCause(ctx, h.Timeout, ErrTimeout)
	err = q.run(run, h, job)
	cancel()
	switch {
	case err == nil:
		return true, q.done(keep, id)
	case ctx.Err() != nil:
		return true, nil // the program ends: Recover decides
	case attempts < h.Tries:
		wait := time.Minute
		if len(h.Backoff) > 0 {
			wait = h.Backoff[min(attempts, len(h.Backoff))-1]
		}
		_, err = q.store.DB.ExecContext(keep, `UPDATE jobs SET reserved_at = NULL, available_at = ? WHERE id = ?`,
			q.store.Now().Add(wait).Unix(), id)
		return true, err
	}
	q.log.Error("Auftrag fehlgeschlagen", "kind", job.Kind, "id", id, "error", err)
	if h.Failed != nil {
		h.Failed(keep, job, err)
	}
	return true, q.giveUp(keep, id, payload, err)
}

func (q *Queue) run(ctx context.Context, h Handler, job Job) (err error) {
	defer func() {
		if r := recover(); r != nil {
			q.log.Error("Programmfehler im Auftrag", "kind", job.Kind, "panic", r, "stack", string(debug.Stack()))
			err = errors.New("Programmfehler")
		}
	}()
	err = h.Run(ctx, job)
	if err != nil && errors.Is(context.Cause(ctx), ErrTimeout) {
		err = ErrTimeout
	}
	return err
}

// giveUp moves a job to the table "failed_jobs", so that nothing gets lost silently.
func (q *Queue) giveUp(ctx context.Context, id int64, payload string, cause error) error {
	return q.store.Tx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `INSERT INTO failed_jobs (uuid, connection, queue, payload, exception, failed_at)
			VALUES (?, 'database', 'default', ?, ?, ?)`, uuid(), payload, cause.Error(), store.DBTime(q.store.Now())); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `DELETE FROM jobs WHERE id = ?`, id)
		return err
	})
}
