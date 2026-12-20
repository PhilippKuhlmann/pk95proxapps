// Package store is the SQLite database. It is the database of 1.x: the tables keep the names, columns
// and formats Laravel gave them, additions never change what 1.7 reads. So the first start of 2.x takes
// over everything and going back stays possible.
package store

import (
	"context"
	"database/sql"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	_ "modernc.org/sqlite"

	"pk95proxapps/internal/laravel"
)

//go:embed schema.sql
var schema string

// The migrations of 1.7. They stand in the table "migrations" also for a database created by 2.x,
// otherwise 1.7 would try to create its tables again.
var migrations = []string{
	"0001_01_01_000000_create_users_table",
	"0001_01_01_000001_create_cache_table",
	"0001_01_01_000002_create_jobs_table",
	"2026_11_08_000000_create_proxapps_tables",
	"2026_11_08_000001_add_pool_to_connections",
	"2026_11_08_000002_create_update_runs",
	tagMigration,
	"2026_12_13_000000_create_passkeys_table",
}

// 1.3 renamed the tag of new containers; it also moves the stored default.
const tagMigration = "2026_12_12_000000_pk95proxapps_default_tags"

// Columns later 1.x versions added, for an update from an older one.
var addedColumns = [][3]string{
	{"connections", "pool", "varchar"},
	{"deployments", "app_version", "varchar"},
	{"deployments", "latest_version", "varchar"},
	{"deployments", "os_updates", "integer"},
	{"deployments", "updates_checked_at", "datetime"},
	{"deployments", "update_check_error", "text"},
	{"deployment_logs", "update_run_id", "integer references update_runs(id) on delete cascade"},
}

// Sessions of 2.x. Laravel's table "sessions" holds serialized PHP and stays as it is.
const ownSchema = `
CREATE TABLE IF NOT EXISTS web_sessions (
	id text primary key not null,           -- SHA-256 of the cookie, so a copy of the database signs nobody in
	user_id integer references users(id) on delete cascade,
	csrf text not null,
	data text not null default '{}',
	last_use integer not null,              -- last real use (clicks, pages), not the polls of an open page
	expires_at integer not null
);
CREATE INDEX IF NOT EXISTS web_sessions_expires_at on web_sessions (expires_at);
`

// ErrNotFound says that there is no such record.
var ErrNotFound = errors.New("nicht gefunden")

type Store struct {
	DB    *sql.DB
	Crypt *laravel.Crypt
	now   func() time.Time
}

// Open opens or creates the database and brings it to the current schema.
func Open(path string, crypt *laravel.Crypt) (*Store, error) {
	q := url.Values{"_txlock": {"immediate"}, "_pragma": {
		"busy_timeout(10000)", "journal_mode(WAL)", "foreign_keys(1)", "synchronous(NORMAL)",
	}}
	db, err := sql.Open("sqlite", (&url.URL{Scheme: "file", Opaque: (&url.URL{Path: path}).EscapedPath(), RawQuery: q.Encode()}).String())
	if err != nil {
		return nil, err
	}
	s := &Store{DB: db, Crypt: crypt, now: time.Now}
	if err := s.keepCopy(context.Background(), filepath.Join(filepath.Dir(path), CopyOf1x)); err != nil {
		db.Close()
		return nil, fmt.Errorf("Sicherheitskopie der Datenbank vor dem Umstieg: %w", err)
	}
	if err := hide(path); err != nil {
		db.Close()
		return nil, err
	}
	if err := s.migrate(context.Background()); err != nil {
		db.Close()
		return nil, fmt.Errorf("Datenbank vorbereiten: %w", err)
	}
	return s, nil
}

func (s *Store) Close() error { return s.DB.Close() }

// Now is the time all records get.
func (s *Store) Now() time.Time { return s.now() }

// SetClock replaces the clock in tests.
func (s *Store) SetClock(now func() time.Time) { s.now = now }

// CopyOf1x is the database as 1.x left it, next to the one in use.
const CopyOf1x = "database-vor-2.0.sqlite"

// keepCopy saves the database of 1.x once, before 2.x changes anything in it. Without the copy the program
// does not start, and an update by PK95 Core returns to 1.x by itself. Going back does not need it: it is
// for the worst case.
func (s *Store) keepCopy(ctx context.Context, target string) error {
	var old, taken int
	if err := s.DB.QueryRowContext(ctx, `SELECT coalesce(sum(name = 'migrations'), 0), coalesce(sum(name = 'web_sessions'), 0)
		FROM sqlite_master WHERE type = 'table'`).Scan(&old, &taken); err != nil || old == 0 || taken > 0 {
		return err
	}
	if _, err := os.Stat(target); !errors.Is(err, os.ErrNotExist) {
		return err
	}
	half := target + ".teil"
	if err := os.Remove(half); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	// password hashes: never readable by others, not even while it is written
	f, err := os.OpenFile(half, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o640)
	if err != nil {
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if _, err := s.DB.ExecContext(ctx, `VACUUM INTO ?`, half); err != nil {
		return err
	}
	return os.Rename(half, target)
}

// hide takes the database of 1.x, which everybody could read, away from others.
func hide(path string) error {
	for _, p := range []string{path, path + "-wal", path + "-shm"} {
		info, err := os.Stat(p)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		if mode := info.Mode().Perm(); mode&0o007 != 0 {
			if err := os.Chmod(p, mode&^0o007); err != nil {
				return err
			}
		}
	}
	return nil
}

func (s *Store) migrate(ctx context.Context) error {
	return s.Tx(ctx, func(tx *sql.Tx) error {
		// an older 1.x database first gets its missing columns: the schema has indexes on some of them
		for _, c := range addedColumns {
			table, column, err := hasColumn(ctx, tx, c[0], c[1])
			if err != nil {
				return err
			}
			if table && !column {
				if _, err := tx.ExecContext(ctx, fmt.Sprintf(`ALTER TABLE "%s" ADD COLUMN "%s" %s`, c[0], c[1], c[2])); err != nil {
					return err
				}
			}
		}
		if _, err := tx.ExecContext(ctx, schema+ownSchema); err != nil {
			return err
		}
		for _, name := range migrations {
			if name == tagMigration {
				if err := moveDefaultTags(ctx, tx); err != nil {
					return err
				}
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO migrations (migration, batch)
				SELECT ?, coalesce((SELECT max(batch) FROM migrations), 0) + (SELECT count(*) = 0 FROM migrations)
				WHERE NOT EXISTS (SELECT 1 FROM migrations WHERE migration = ?)`, name, name); err != nil {
				return err
			}
		}
		return nil
	})
}

// moveDefaultTags replaces the old tag in the stored default, once.
func moveDefaultTags(ctx context.Context, tx *sql.Tx) error {
	var raw, tags string
	err := tx.QueryRowContext(ctx, `SELECT value FROM settings WHERE key = 'default_tags'
		AND NOT EXISTS (SELECT 1 FROM migrations WHERE migration = ?)`, tagMigration).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil || json.Unmarshal([]byte(raw), &tags) != nil {
		return err
	}
	parts := regexp.MustCompile(`[;,\s]+`).Split(strings.Trim(tags, ";, \t\r\n"), -1)
	if !slices.Contains(parts, "proxapps") {
		return nil
	}
	var out []string
	for _, t := range parts {
		if t == "proxapps" {
			t = "pk95proxapps"
		}
		if !slices.Contains(out, t) {
			out = append(out, t)
		}
	}
	moved, err := json.Marshal(strings.Join(out, ";"))
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `UPDATE settings SET value = ? WHERE key = 'default_tags'`, string(moved))
	return err
}

func hasColumn(ctx context.Context, tx *sql.Tx, table, column string) (tableExists, columnExists bool, err error) {
	var columns, found int
	err = tx.QueryRowContext(ctx, `SELECT count(*), coalesce(sum(name = ?), 0) FROM pragma_table_info(?)`, column, table).Scan(&columns, &found)
	return columns > 0, found > 0, err
}

// Tx runs fn in a write transaction.
func (s *Store) Tx(ctx context.Context, fn func(*sql.Tx) error) error {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := fn(tx); err != nil {
		return err
	}
	return tx.Commit()
}

// ---- times -----------------------------------------------------------------------------------

const timeFormat = "2006-01-02 15:04:05"

// Time is a time column of Laravel: UTC without a zone, or NULL (the zero time).
type Time struct{ time.Time }

func (t *Time) Scan(v any) error {
	switch v := v.(type) {
	case nil:
		t.Time = time.Time{}
	case time.Time:
		t.Time = time.Date(v.Year(), v.Month(), v.Day(), v.Hour(), v.Minute(), v.Second(), v.Nanosecond(), time.UTC)
	case string:
		for _, layout := range []string{timeFormat, "2006-01-02 15:04:05.999999", time.RFC3339Nano, "2006-01-02"} {
			if parsed, err := time.Parse(layout, v); err == nil {
				t.Time = parsed.UTC()
				return nil
			}
		}
		return fmt.Errorf("unbekannte Zeitangabe %q", v)
	default:
		return fmt.Errorf("unbekannte Zeitangabe vom Typ %T", v)
	}
	return nil
}

// DBTime is a time as the tables of 1.x hold it, NULL for the zero time.
func DBTime(t time.Time) any {
	if t.IsZero() {
		return nil
	}
	return t.UTC().Format(timeFormat)
}

// ---- settings --------------------------------------------------------------------------------

// Settings are the values of the settings page; the defaults hold until something is saved.
type Settings struct {
	VMIDMin              int    `json:"vmid_min"`
	VMIDMax              int    `json:"vmid_max"`
	VMIDPattern          string `json:"vmid_pattern"`
	Timezone             string `json:"timezone"`
	DefaultTags          string `json:"default_tags"`
	AptUpgrade           bool   `json:"apt_upgrade"`
	DestroyOnFailure     bool   `json:"destroy_on_failure"`
	AuthorizedKeys       string `json:"authorized_keys"`
	AutoUpdateEnabled    bool   `json:"auto_update_enabled"`
	AutoUpdateTime       string `json:"auto_update_time"`
	SnapshotBeforeUpdate bool   `json:"snapshot_before_update"`
	AutoRollback         bool   `json:"auto_rollback"`
	KeepSnapshots        int    `json:"keep_snapshots"`
}

// Defaults of a new installation.
func Defaults() Settings {
	return Settings{
		VMIDMin: 100, VMIDMax: 999999, VMIDPattern: "{o3}{o4:03}", Timezone: "Europe/Berlin", DefaultTags: "pk95proxapps",
		AptUpgrade: true, AutoUpdateTime: "03:00", SnapshotBeforeUpdate: true, AutoRollback: true, KeepSnapshots: 3,
	}
}

// Location is the timezone everything is shown in.
func (v Settings) Location() *time.Location {
	if l, ok := Zone(v.Timezone); ok {
		return l
	}
	l, err := time.LoadLocation("Europe/Berlin")
	if err != nil {
		return time.UTC
	}
	return l
}

var (
	offset = regexp.MustCompile(`^(?:GMT)?([+-])(\d{1,2})(?::?([0-5]\d))?$`)
	// summer times, which are no names of zones, as hours from UTC
	summer = map[string]int{"WEST": 1, "BST": 1, "CEST": 2, "EEST": 3, "MSK": 3, "EDT": -4, "CDT": -5, "MDT": -6, "PDT": -7, "CST": -6, "PST": -8}
)

// Zone finds a time zone by any of the names 1.x took: "Europe/Berlin", "europe/berlin", "CEST", "+02:00".
func Zone(name string) (*time.Location, bool) {
	if name == "" || strings.EqualFold(name, "local") {
		return nil, false
	}
	if l, err := time.LoadLocation(name); err == nil {
		return l, true
	}
	upper := strings.ToUpper(name)
	if hours, ok := summer[upper]; ok {
		return time.FixedZone(upper, hours*3600), true
	}
	if m := offset.FindStringSubmatch(upper); m != nil {
		hours, _ := strconv.Atoi(m[2])
		minutes, _ := strconv.Atoi(m[3])
		seconds := hours*3600 + minutes*60
		if hours > 14 {
			return nil, false
		}
		if m[1] == "-" {
			seconds = -seconds
		}
		return time.FixedZone(fmt.Sprintf("%s%02d:%02d", m[1], hours, minutes), seconds), true
	}
	if l, err := time.LoadLocation(upper); err == nil { // "utc"
		return l, true
	}
	proper := []rune(strings.ToLower(name)) // "europe/berlin"
	for i := range proper {
		if i == 0 || strings.ContainsRune("/_-", proper[i-1]) {
			proper[i] = unicode.ToUpper(proper[i])
		}
	}
	l, err := time.LoadLocation(string(proper))
	return l, err == nil
}

func (v *Settings) fields() map[string]any {
	return map[string]any{
		"vmid_min": &v.VMIDMin, "vmid_max": &v.VMIDMax, "vmid_pattern": &v.VMIDPattern, "timezone": &v.Timezone,
		"default_tags": &v.DefaultTags, "apt_upgrade": &v.AptUpgrade, "destroy_on_failure": &v.DestroyOnFailure,
		"authorized_keys": &v.AuthorizedKeys, "auto_update_enabled": &v.AutoUpdateEnabled, "auto_update_time": &v.AutoUpdateTime,
		"snapshot_before_update": &v.SnapshotBeforeUpdate, "auto_rollback": &v.AutoRollback, "keep_snapshots": &v.KeepSnapshots,
	}
}

// Settings reads all settings. A value nobody can read counts as not saved.
func (s *Store) Settings(ctx context.Context) (Settings, error) {
	out := Defaults()
	fields := out.fields()
	rows, err := s.DB.QueryContext(ctx, `SELECT key, value FROM settings`)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	for rows.Next() {
		var key, raw string
		if err := rows.Scan(&key, &raw); err != nil {
			return out, err
		}
		dst, known := fields[key]
		if !known || json.Unmarshal([]byte(raw), dst) == nil {
			continue
		}
		var text string // a number or a switch stored as text
		if json.Unmarshal([]byte(raw), &text) == nil {
			_ = json.Unmarshal([]byte(strings.TrimSpace(text)), dst)
		}
	}
	return out, rows.Err()
}

// SaveSettings writes the named settings.
func (s *Store) SaveSettings(ctx context.Context, v Settings, keys ...string) error {
	fields := v.fields()
	return s.Tx(ctx, func(tx *sql.Tx) error {
		for _, k := range keys {
			if err := putSetting(ctx, tx, k, fields[k]); err != nil {
				return err
			}
		}
		return nil
	})
}

// State reads another value of the table; false = there is none.
func (s *Store) State(ctx context.Context, key string, dst any) (bool, error) {
	raw, stored, err := s.rawSetting(ctx, key)
	if err != nil || !stored || raw == "null" {
		return false, err
	}
	if err := json.Unmarshal([]byte(raw), dst); err != nil {
		return false, fmt.Errorf("die Einstellung %q hat einen unerwarteten Wert: %w", key, err)
	}
	return true, nil
}

func (s *Store) rawSetting(ctx context.Context, key string) (string, bool, error) {
	var raw string
	err := s.DB.QueryRowContext(ctx, `SELECT value FROM settings WHERE key = ?`, key).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	return raw, err == nil, err
}

// PutState saves another value of the table.
func (s *Store) PutState(ctx context.Context, key string, value any) error {
	return putSetting(ctx, s.DB, key, value)
}

type execer interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
}

func putSetting(ctx context.Context, db execer, key string, value any) error {
	raw, err := encodeJSON(value)
	if err != nil {
		return err
	}
	_, err = db.ExecContext(ctx, `INSERT INTO settings (key, value) VALUES (?, ?)
		ON CONFLICT (key) DO UPDATE SET value = excluded.value`, key, raw)
	return err
}

// encodeJSON keeps umlauts and "<" readable, as 1.x does.
func encodeJSON(v any) (string, error) {
	var b strings.Builder
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	err := enc.Encode(v)
	return strings.TrimSpace(b.String()), err
}
