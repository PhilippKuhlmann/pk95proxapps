package store

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"pk95proxapps/internal/doc"
	"pk95proxapps/internal/laravel"
)

func read(t *testing.T, name string) []byte {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// testdata holds a database, its key and a cookie written by PK95 ProxApps 1.7 (PHP), sample data only.
func openPHP(t *testing.T) *Store {
	t.Helper()
	path := filepath.Join(t.TempDir(), "proxapps.sqlite")
	if err := os.WriteFile(path, read(t, "proxapps-1.7.sqlite"), 0o644); err != nil {
		t.Fatal(err)
	}
	crypt, err := laravel.NewCrypt(strings.TrimSpace(string(read(t, "proxapps-1.7.key"))))
	if err != nil {
		t.Fatal(err)
	}
	s, err := Open(path, crypt)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func openNew(t *testing.T) *Store {
	t.Helper()
	crypt, err := laravel.NewCrypt(laravel.NewAppKey())
	if err != nil {
		t.Fatal(err)
	}
	s, err := Open(filepath.Join(t.TempDir(), "new.sqlite"), crypt)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func dbPath(t *testing.T, s *Store) (path string) {
	t.Helper()
	if err := s.DB.QueryRow(`SELECT file FROM pragma_database_list WHERE name = 'main'`).Scan(&path); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestKeepsACopyOfTheOldDatabase(t *testing.T) {
	s, ctx := openPHP(t), context.Background()
	path := dbPath(t, s)
	copied := filepath.Join(filepath.Dir(path), CopyOf1x)
	look := func() (users, own int) {
		t.Helper()
		db, err := sql.Open("sqlite", "file:"+copied+"?mode=ro")
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		if err := db.QueryRow(`SELECT (SELECT count(*) FROM users), (SELECT count(*) FROM sqlite_master WHERE name = 'web_sessions')`).Scan(&users, &own); err != nil {
			t.Fatal(err)
		}
		return users, own
	}
	for _, file := range []string{copied, path, path + "-wal", path + "-shm"} {
		if info, err := os.Stat(file); err != nil || info.Mode().Perm()&0o007 != 0 {
			t.Errorf("%s ist für andere lesbar: %v %v", file, info, err)
		}
	}
	if users, own := look(); users != 1 || own != 0 {
		t.Errorf("die Kopie hat %d Konten und %d Tabellen von 2.x", users, own)
	}

	// the next start leaves it alone
	if _, err := s.DB.ExecContext(ctx, `UPDATE settings SET value = '"anders"' WHERE key = 'timezone'`); err != nil {
		t.Fatal(err)
	}
	was, err := os.ReadFile(copied)
	if err != nil {
		t.Fatal(err)
	}
	s.Close()
	again, err := Open(path, s.Crypt)
	if err != nil {
		t.Fatal(err)
	}
	again.Close()
	if is, err := os.ReadFile(copied); err != nil || string(is) != string(was) {
		t.Error("ein weiterer Start hat die Kopie überschrieben", err)
	}

	// a new installation has nothing to keep
	if _, err := os.Stat(filepath.Join(filepath.Dir(dbPath(t, openNew(t))), CopyOf1x)); !errors.Is(err, os.ErrNotExist) {
		t.Error("Kopie ohne alte Datenbank:", err)
	}
}

// Without a copy nothing is changed: the old version goes on with its data.
func TestWithoutACopyItDoesNotStart(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "proxapps.sqlite")
	if err := os.WriteFile(path, read(t, "proxapps-1.7.sqlite"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, CopyOf1x+".teil", "belegt"), 0o700); err != nil {
		t.Fatal(err)
	}
	crypt, err := laravel.NewCrypt(laravel.NewAppKey())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Open(path, crypt); err == nil || !strings.Contains(err.Error(), "Sicherheitskopie") {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var own int
	if err := db.QueryRow(`SELECT count(*) FROM sqlite_master WHERE name = 'web_sessions'`).Scan(&own); err != nil || own != 0 {
		t.Error("trotzdem verändert", own, err)
	}
}

func TestReadsTheDataOf17(t *testing.T) {
	s, ctx := openPHP(t), context.Background()

	if _, err := s.Authenticate(ctx, "beispiel", "beispiel-passwort-1"); err != nil {
		t.Fatalf("Anmeldung mit dem alten Passwort: %v", err)
	}
	if _, err := s.Authenticate(ctx, "beispiel", "falsch"); err == nil {
		t.Fatal("falsches Passwort angenommen")
	}

	v, err := s.Settings(ctx)
	want := Defaults()
	want.Timezone, want.VMIDMin, want.AptUpgrade, want.DefaultTags = "Europe/Vienna", 200, false, "pk95proxapps;lab"
	if err != nil || v != want {
		t.Fatalf("Einstellungen: %+v, %v", v, err)
	}

	connections, err := s.Connections(ctx)
	if err != nil || len(connections) != 1 {
		t.Fatal(connections, err)
	}
	c := connections[0]
	if secret, err := s.ConnectionSecret(c); err != nil || secret != "beispiel-secret-äöü" {
		t.Fatalf("Geheimnis der Verbindung: %q, %v", secret, err)
	}
	if c.Deployments != 3 || c.ActiveDeployments != 2 {
		t.Fatalf("%+v", c)
	}
	profiles, err := s.Profiles(ctx)
	if err != nil || len(profiles) != 1 || profiles[0].Name != "LAN" || profiles[0].VLAN != 20 || !profiles[0].Default {
		t.Fatal(profiles, err)
	}

	all, total, err := s.Deployments(ctx, All, 1, 50)
	if err != nil || total != 3 || all[0].ID != 3 || all[0].Status != Running || all[1].Status != Queued || !all[2].Managed() {
		t.Fatal(all, total, err)
	}
	secrets, err := s.Secrets(all[2])
	if err != nil || secrets.RootPassword != "beispiel-root" || secrets.Params["ADMIN_PASS"] != "beispiel-admin" {
		t.Fatal("Passwörter des Deployments", err)
	}
	runs, err := s.Runs(ctx, 1, 10)
	if err != nil || len(runs) != 2 || runs[0].Status != Queued || !runs[1].SnapshotExists {
		t.Fatal(runs, err)
	}
	if lines, err := s.LastLines(ctx, 1, 5000); err != nil || len(lines) == 0 || lines[0].At.IsZero() {
		t.Fatal(lines, err)
	}
}

// 1.7 has to read what 2.x writes: no changed columns, no migration it does not know.
func TestKeepsTheTablesOf17(t *testing.T) {
	s, ctx := openPHP(t), context.Background()
	before, err := sql.Open("sqlite", "file:"+filepath.Join("testdata", "proxapps-1.7.sqlite")+"?mode=ro&immutable=1")
	if err != nil {
		t.Fatal(err)
	}
	defer before.Close()
	fresh := openNew(t).DB
	tables := func(db *sql.DB) map[string]string {
		out := map[string]string{}
		rows, err := db.Query(`SELECT m.name, group_concat(c.name || ' ' || c.type || ' ' || c."notnull" || ' ' || coalesce(c.dflt_value, ''))
			FROM sqlite_master m, pragma_table_info(m.name) c WHERE m.type = 'table' AND m.name NOT LIKE 'sqlite%' GROUP BY m.name`)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		for rows.Next() {
			var name, columns string
			if err := rows.Scan(&name, &columns); err != nil {
				t.Fatal(err)
			}
			out[name] = columns
		}
		return out
	}
	now, created, old := tables(s.DB), tables(fresh), tables(before)
	if len(old) < 10 {
		t.Fatal(old)
	}
	for name, columns := range old {
		if now[name] != columns {
			t.Errorf("%s: %s statt %s", name, now[name], columns)
		}
		if created[name] != columns {
			t.Errorf("%s einer neuen Datenbank: %s statt %s", name, created[name], columns)
		}
	}

	var counts [3]int
	for i, db := range []*sql.DB{before, s.DB, fresh} {
		if err := db.QueryRowContext(ctx, `SELECT count(*) FROM migrations`).Scan(&counts[i]); err != nil {
			t.Fatal(err)
		}
	}
	if counts[0] != counts[1] || counts[0] != counts[2] {
		t.Errorf("Migrationen: %v", counts)
	}
}

func TestSettingsKeepTheirTypes(t *testing.T) {
	s, ctx := openNew(t), context.Background()
	v, err := s.Settings(ctx)
	if err != nil || v != Defaults() {
		t.Fatal(v, err)
	}
	v.KeepSnapshots, v.AutoRollback, v.DefaultTags = 5, false, "pk95proxapps;bär"
	if err := s.SaveSettings(ctx, v, "keep_snapshots", "auto_rollback", "default_tags"); err != nil {
		t.Fatal(err)
	}
	for key, want := range map[string]string{"keep_snapshots": "5", "auto_rollback": "false", "default_tags": `"pk95proxapps;bär"`} {
		if raw, _, err := s.rawSetting(ctx, key); err != nil || raw != want {
			t.Errorf("%s = %s", key, raw)
		}
	}
	if got, err := s.Settings(ctx); err != nil || got != v {
		t.Fatal(got, err)
	}
}

// Every name 1.x could store still means the same time.
func TestTimeZonesOf1x(t *testing.T) {
	at := time.Date(2026, 7, 1, 12, 0, 0, 0, time.UTC)
	for name, want := range map[string]int{"Europe/Berlin": 7200, "europe/berlin": 7200, "America/New_York": -14400, "america/new_york": -14400, "UTC": 0, "utc": 0,
		"CEST": 7200, "cest": 7200, "+02:00": 7200, "+2": 7200, "-0330": -12600, "GMT+1": 3600} {
		if _, got := at.In(Settings{Timezone: name}.Location()).Zone(); got != want {
			t.Errorf("%s: %d", name, got)
		}
		if _, ok := Zone(name); !ok {
			t.Errorf("%s gilt nicht", name)
		}
	}
	for _, name := range []string{"", "Local", "Mars/Olympus", "+99:00", "../etc/passwd"} {
		if _, ok := Zone(name); ok {
			t.Errorf("%q gilt", name)
		}
	}
}

func TestOldTagMovesOnce(t *testing.T) {
	s, ctx := openNew(t), context.Background()
	run := func() string {
		if err := s.migrate(ctx); err != nil {
			t.Fatal(err)
		}
		v, err := s.Settings(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return v.DefaultTags
	}
	if err := s.PutState(ctx, "default_tags", "proxapps, lab;pk95proxapps"); err != nil {
		t.Fatal(err)
	}
	if got := run(); got != "proxapps, lab;pk95proxapps" {
		t.Errorf("nach der Migration: %q", got)
	}
	if _, err := s.DB.Exec(`DELETE FROM migrations WHERE migration = ?`, tagMigration); err != nil {
		t.Fatal(err)
	}
	if got := run(); got != "pk95proxapps;lab" {
		t.Errorf("%q", got)
	}
	if err := s.PutState(ctx, "default_tags", "web"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DB.Exec(`DELETE FROM migrations WHERE migration = ?`, tagMigration); err != nil {
		t.Fatal(err)
	}
	if got := run(); got != "web" {
		t.Errorf("ohne das alte Tag geändert: %q", got)
	}
}

func TestUpdatesADatabaseOf10(t *testing.T) {
	s, ctx := openNew(t), context.Background()
	for _, q := range []string{`ALTER TABLE connections DROP COLUMN pool`, `ALTER TABLE deployments DROP COLUMN os_updates`} {
		if _, err := s.DB.Exec(q); err != nil {
			t.Fatal(q, err)
		}
	}
	if err := s.migrate(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Connections(ctx); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.Deployments(ctx, All, 1, 50); err != nil {
		t.Fatal(err)
	}
}

func TestDeploymentsAndRuns(t *testing.T) {
	s, ctx := openNew(t), context.Background()
	now := time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)
	s.SetClock(func() time.Time { return now })
	c := &Connection{Name: "pve", URL: "https://pve.test:8006", TokenID: "root@pam!x", TLSMode: "pin"}
	if err := s.SaveConnection(ctx, c, "geheim"); err != nil {
		t.Fatal(err)
	}
	nothing := func(*sql.Tx) error { return nil }
	d := &Deployment{AppID: "adguard", AppName: "AdGuard", ConnectionID: c.ID, Node: "pve1", VMID: 100055, Hostname: "dns",
		IP: "198.51.100.55", Spec: doc.Doc{"params": doc.Doc{"A": "ä<b>"}}}
	if err := s.CreateDeployment(ctx, d, Secrets{RootPassword: "x1"}, "eingeplant", nothing); err != nil {
		t.Fatal(err)
	}

	// what fails later leaves nothing behind
	broken := errors.New("kaputt")
	if err := s.CreateDeployment(ctx, &Deployment{Spec: doc.Doc{}}, Secrets{}, "", func(*sql.Tx) error { return broken }); !errors.Is(err, broken) {
		t.Fatal(err)
	}
	if _, total, _ := s.Deployments(ctx, All, 1, 50); total != 1 {
		t.Fatal(total)
	}

	if ok, err := s.DeleteConnection(ctx, c.ID); ok || err != nil {
		t.Fatal("Verbindung in Benutzung gelöscht", err)
	}
	if ok, err := s.DeleteDeployment(ctx, d.ID); ok || err != nil {
		t.Fatal("laufendes Deployment gelöscht", err)
	}
	if busy, err := s.VMIDBusy(ctx, 100055); !busy || err != nil {
		t.Fatal(busy, err)
	}
	if ok, err := s.SetDeploymentFrom(ctx, d.ID, Running, Fields{"status": Success}, nil); ok || err != nil {
		t.Fatal(ok, err)
	}
	if ok, err := s.SetDeploymentFrom(ctx, d.ID, Queued, Fields{"status": Success, "result": doc.Doc{}}, nil); !ok || err != nil {
		t.Fatal(ok, err)
	}
	got, err := s.Deployment(ctx, d.ID)
	if err != nil || !got.Managed() || got.Params().Str("A") != "ä<b>" || !got.CreatedAt.Equal(now) || got.ConnectionName != "pve" {
		t.Fatalf("%+v, %v", got, err)
	}

	queue := func(*sql.Tx, int64) error { return nil }
	run, err := s.CreateRun(ctx, d.ID, "manual", queue)
	if err != nil || run == nil {
		t.Fatal(run, err)
	}
	if second, err := s.CreateRun(ctx, d.ID, "manual", queue); second != nil || err != nil {
		t.Fatal("zwei Updates zugleich", err)
	}
	if ok, err := s.ClaimRun(ctx, run.ID); !ok || err != nil {
		t.Fatal(ok, err)
	}
	if ok, err := s.ClaimRun(ctx, run.ID); ok || err != nil {
		t.Fatal("zweimal übernommen", err)
	}

	// deleting the connection keeps the deployment, deleting the deployment takes its log along
	if ok, err := s.DeleteConnection(ctx, c.ID); !ok || err != nil {
		t.Fatal(ok, err)
	}
	if got, err := s.Deployment(ctx, d.ID); err != nil || got.ConnectionID != 0 || got.Managed() {
		t.Fatal(got, err)
	}
	if ok, err := s.DeleteDeployment(ctx, d.ID); !ok || err != nil {
		t.Fatal(ok, err)
	}
	if id, err := s.LastLineID(ctx, d.ID); id != 0 || err != nil {
		t.Fatal(id, err)
	}
	if _, err := s.DeleteDeployment(ctx, d.ID); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
}

func TestOneDefaultProfile(t *testing.T) {
	s, ctx := openNew(t), context.Background()
	for _, p := range []*Profile{{Name: "B"}, {Name: "A"}, {Name: "C", Default: true}} {
		if err := s.SaveProfile(ctx, p); err != nil {
			t.Fatal(err)
		}
	}
	profiles, err := s.Profiles(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var names string
	for _, p := range profiles {
		names += p.Name
		if p.Default != (p.Name == "C") {
			t.Errorf("%+v", p)
		}
	}
	if names != "CAB" {
		t.Error(names)
	}
	if err := s.DeleteProfile(ctx, 99); !errors.Is(err, ErrNotFound) {
		t.Error(err)
	}
}

func TestDefaultsAndRawValues(t *testing.T) {
	s, ctx := openNew(t), context.Background()
	v, err := s.Settings(ctx)
	if err != nil || v.VMIDMin != 100 || v.VMIDMax != 999999 || v.VMIDPattern != "{o3}{o4:03}" || v.Timezone != "Europe/Berlin" || v.DefaultTags != "pk95proxapps" ||
		!v.AptUpgrade || v.DestroyOnFailure || v.AutoUpdateEnabled || v.AutoUpdateTime != "03:00" || !v.SnapshotBeforeUpdate || !v.AutoRollback || v.KeepSnapshots != 3 {
		t.Errorf("%+v %v", v, err)
	}
	for _, min := range []int{200, 300} {
		v.VMIDMin = min
		if err := s.SaveSettings(ctx, v, "vmid_min"); err != nil {
			t.Fatal(err)
		}
	}
	var rows, value int
	if err := s.DB.QueryRow(`SELECT count(*), max(CAST(value AS integer)) FROM settings WHERE key = 'vmid_min'`).Scan(&rows, &value); err != nil || rows != 1 || value != 300 {
		t.Error(rows, value, err)
	}

	c := &Connection{Name: "pve", URL: "https://pve.test:8006", TokenID: "root@pam!x", TLSMode: "pin"}
	if err := s.SaveConnection(ctx, c, "ganz-geheim"); err != nil {
		t.Fatal(err)
	}
	d := &Deployment{AppID: "a", AppName: "A", ConnectionID: c.ID, Node: "pve1", VMID: 100, Hostname: "a", Spec: doc.Doc{}}
	if err := s.CreateDeployment(ctx, d, Secrets{RootPassword: "ganz-geheim"}, "x", func(*sql.Tx) error { return nil }); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateFirstUser(ctx, "admin", "ganz-geheim"); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{`SELECT token_secret FROM connections`, `SELECT secrets FROM deployments`, `SELECT password FROM users`} {
		var raw string
		if err := s.DB.QueryRow(q).Scan(&raw); err != nil || raw == "" || strings.Contains(raw, "ganz-geheim") {
			t.Errorf("%s: %q %v", q, raw, err)
		}
	}
	if got := (&Profile{}).Prefix(); got != 32 {
		t.Error("ohne Netz:", got)
	}
}
