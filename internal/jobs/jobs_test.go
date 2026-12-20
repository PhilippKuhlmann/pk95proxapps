package jobs

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"pk95proxapps/internal/doc"
	"pk95proxapps/internal/laravel"
	"pk95proxapps/internal/store"
)

// the kinds and arguments of 1.7
var kinds = map[string]Handler{
	"RunDeployment":   {Params: []string{"deploymentId"}, Timeout: 2 * time.Hour},
	"RunUpdate":       {Params: []string{"updateRunId"}, Timeout: time.Hour},
	"RollbackUpdate":  {Params: []string{"updateRunId"}, Timeout: time.Minute},
	"CheckUpdates":    {Params: []string{"deploymentId"}, Timeout: time.Minute},
	"RemoveContainer": {Params: []string{"deploymentId", "previousStatus"}, Timeout: time.Minute},
	"SendCoreEvent": {Params: []string{"event"}, Timeout: time.Second, Tries: 8, Lane: "events",
		Backoff: []time.Duration{10 * time.Second, 30 * time.Second, time.Minute}},
}

type recorder struct {
	mu   sync.Mutex
	jobs []Job
	fail error
	last error
}

func open(t *testing.T, file string, key string) *store.Store {
	t.Helper()
	crypt, err := laravel.NewCrypt(key)
	if err != nil {
		t.Fatal(err)
	}
	s, err := store.Open(file, crypt)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func queue(t *testing.T, s *store.Store) (*Queue, *recorder) {
	t.Helper()
	if s == nil {
		s = open(t, filepath.Join(t.TempDir(), "q.sqlite"), laravel.NewAppKey())
	}
	q, r := New(s, slog.New(slog.NewTextHandler(io.Discard, nil))), &recorder{}
	for kind, h := range kinds {
		h.Run = func(_ context.Context, j Job) error {
			r.mu.Lock()
			defer r.mu.Unlock()
			r.jobs = append(r.jobs, j)
			return r.fail
		}
		h.Failed = func(_ context.Context, _ Job, err error) { r.last = err }
		q.Handle(kind, h)
	}
	return q, r
}

func count(t *testing.T, q *Queue, table string) (n int) {
	t.Helper()
	if err := q.store.DB.QueryRow(`SELECT count(*) FROM ` + table).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// What waits in the queue of 1.7 runs after the update: everything once.
func TestRunsTheJobsOf17(t *testing.T) {
	dir := filepath.Join("..", "store", "testdata")
	raw, err := os.ReadFile(filepath.Join(dir, "proxapps-1.7.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	key, err := os.ReadFile(filepath.Join(dir, "proxapps-1.7.key"))
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(t.TempDir(), "old.sqlite")
	if err := os.WriteFile(file, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	q, r := queue(t, open(t, file, strings.TrimSpace(string(key))))
	before := count(t, q, "jobs")
	if err := q.RunAll(t.Context()); err != nil {
		t.Fatal(err)
	}
	if before == 0 || len(r.jobs) != before || count(t, q, "jobs") != 0 || count(t, q, "failed_jobs") != 0 {
		t.Fatal(before, len(r.jobs))
	}
	seen := map[string]doc.Doc{}
	for _, j := range r.jobs {
		seen[j.Kind] = j.Args
	}
	if len(seen) != len(kinds) || seen["RunDeployment"].Int("deploymentId") != 2 || seen["RunUpdate"].Int("updateRunId") == 0 ||
		seen["RemoveContainer"].Str("previousStatus") == "" || seen["SendCoreEvent"].Sub("event").Str("type") == "" {
		t.Fatalf("%v", seen)
	}
}

// What 2.x writes has the form Laravel writes.
func TestWritesWhatLaravelReads(t *testing.T) {
	q, _ := queue(t, nil)
	if err := q.Add(t.Context(), "RunDeployment", doc.Doc{"deploymentId": int64(7)}); err != nil {
		t.Fatal(err)
	}
	if err := q.Add(t.Context(), "CheckUpdates", doc.Doc{"deploymentId": nil}); err != nil {
		t.Fatal(err)
	}
	rows, err := q.store.DB.Query(`SELECT payload FROM jobs ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for _, want := range []string{`O:22:"App\Jobs\RunDeployment":1:{s:12:"deploymentId";i:7;}`, `O:21:"App\Jobs\CheckUpdates":1:{s:12:"deploymentId";N;}`} {
		var payload string
		if !rows.Next() || rows.Scan(&payload) != nil {
			t.Fatal("kein Auftrag")
		}
		p, err := doc.Parse([]byte(payload))
		if err != nil || p.Str("job") != `Illuminate\Queue\CallQueuedHandler@call` || p.Sub("data").Str("command") != want || p.Int("maxTries") != 1 {
			t.Errorf("%s", payload)
		}
	}
}

func TestTriesAgainAndGivesUp(t *testing.T) {
	q, r := queue(t, nil)
	now := time.Unix(1_800_000_000, 0)
	q.store.SetClock(func() time.Time { return now })
	r.fail = errors.New("nicht erreichbar")
	if err := q.Add(t.Context(), "SendCoreEvent", doc.Doc{"event": doc.Doc{"type": "x"}}); err != nil {
		t.Fatal(err)
	}
	for i, wait := range []time.Duration{9 * time.Second, time.Second, 29 * time.Second, time.Second} {
		if err := q.RunAll(t.Context()); err != nil {
			t.Fatal(err)
		}
		if want := i/2 + 1; len(r.jobs) != want {
			t.Fatalf("Schritt %d: %d Versuche", i, len(r.jobs))
		}
		now = now.Add(wait)
	}
	for range 10 {
		now = now.Add(time.Hour)
		if err := q.RunAll(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	if len(r.jobs) != 8 || r.last == nil || count(t, q, "jobs") != 0 || count(t, q, "failed_jobs") != 1 {
		t.Fatal(len(r.jobs), r.last)
	}
}

func TestKeepsWhatItCannotRead(t *testing.T) {
	q, r := queue(t, nil)
	for _, payload := range []string{`kein JSON`, `{"displayName":"App\\Jobs\\Other","data":{"command":"O:14:\"App\\Jobs\\Other\":0:{}"}}`,
		`{"displayName":"App\\Jobs\\RunUpdate","data":{"command":"O:8:"}}`} {
		if _, err := q.store.DB.Exec(`INSERT INTO jobs (queue, payload, attempts, available_at, created_at) VALUES ('default', ?, 0, 0, 0)`, payload); err != nil {
			t.Fatal(err)
		}
	}
	if err := q.RunAll(t.Context()); err != nil {
		t.Fatal(err)
	}
	if len(r.jobs) != 0 || count(t, q, "jobs") != 0 || count(t, q, "failed_jobs") != 3 {
		t.Fatal(len(r.jobs))
	}
}

func TestInterruptedJobs(t *testing.T) {
	q, r := queue(t, nil)
	ctx, stop := context.WithCancel(t.Context())
	started := make(chan struct{}, 2)
	h := kinds["RunDeployment"]
	h.Run = func(ctx context.Context, _ Job) error {
		started <- struct{}{}
		<-ctx.Done()
		return ctx.Err()
	}
	q.Handle("RunDeployment", h)
	for id := range 2 {
		if err := q.Add(t.Context(), "RunDeployment", doc.Doc{"deploymentId": id + 1}); err != nil {
			t.Fatal(err)
		}
	}
	q.Start(ctx, 2)
	<-started
	<-started
	stop()
	if !q.Wait(5 * time.Second) {
		t.Fatal("läuft noch")
	}
	if _, running, err := q.All(t.Context()); err != nil || len(running) != 2 {
		t.Fatal(running, err)
	}
	if err := q.Recover(t.Context(), func(j Job) (bool, error) { return j.Args.Int("deploymentId") == 2, nil }); err != nil {
		t.Fatal(err)
	}
	waiting, running, err := q.All(t.Context())
	if err != nil || len(running) != 0 || len(waiting) != 1 || waiting[0].Args.Int("deploymentId") != 2 || waiting[0].Attempts != 0 {
		t.Fatal(waiting, running, err)
	}
	if r.last != nil {
		t.Fatal("der Abbruch beim Beenden zählt nicht als Fehler")
	}
}

func TestTimeoutAndPanic(t *testing.T) {
	q, r := queue(t, nil)
	h := kinds["RunUpdate"]
	h.Timeout = 10 * time.Millisecond
	h.Failed = func(_ context.Context, _ Job, err error) { r.last = err }
	h.Run = func(ctx context.Context, _ Job) error { <-ctx.Done(); return ctx.Err() }
	q.Handle("RunUpdate", h)
	if err := q.Add(t.Context(), "RunUpdate", doc.Doc{"updateRunId": 1}); err != nil {
		t.Fatal(err)
	}
	if err := q.RunAll(t.Context()); err != nil || !errors.Is(r.last, ErrTimeout) {
		t.Fatal(err, r.last)
	}
	h.Run = func(context.Context, Job) error { panic("x") }
	q.Handle("RunUpdate", h)
	if err := q.Add(t.Context(), "RunUpdate", doc.Doc{"updateRunId": 1}); err != nil {
		t.Fatal(err)
	}
	if err := q.RunAll(t.Context()); err != nil || r.last == nil || errors.Is(r.last, ErrTimeout) {
		t.Fatal(err, r.last)
	}
}
