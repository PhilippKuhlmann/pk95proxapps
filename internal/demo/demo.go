// Package demo is the demo mode (PK95_DEMO=1, never under PK95 Core): the sample installation of Muster GmbH
// that everybody may look at. Nothing leaves the program: Proxmox answers from here, and there is no SSH, no
// ping and no other request. Nothing changes either, in three layers, each closed unless it is opened:
// the API (api.Handler) and the pages (web.Server) refuse what writes, and the database refuses it too.
package demo

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"pk95proxapps/internal/engine"
	"pk95proxapps/internal/proxmox"
	"pk95proxapps/internal/remote"
	"pk95proxapps/internal/store"
)

// Message is what a visitor reads who tries to change something.
const Message = "In der Demo nicht möglich."

// The account all visitors share; the sign-in page shows it.
const (
	User     = "demo"
	Password = "pk95-demo-2026"
)

var errClosed = errors.New("Im Demo-Modus nicht verfügbar.")

// Install keeps the engine inside the program, fills its empty database and locks it.
func Install(ctx context.Context, e *engine.Engine) error {
	e.Transport = &cluster{store: e.Store}
	e.HTTP, e.Probe = &http.Client{Transport: nowhere{}}, &http.Client{Transport: nowhere{}}
	e.Inspect = func(context.Context, string) (proxmox.Certificate, error) { return proxmox.Certificate{}, errClosed }
	e.SSH = func(context.Context, remote.Target) (remote.Machine, error) { return nil, errClosed }
	e.Dial = func(context.Context, string) error { return errClosed }
	e.Ping = func(context.Context, string) bool { return false } // every address is free
	if err := seed(ctx, e); err != nil {
		return fmt.Errorf("Beispieldaten: %w", err)
	}
	return lock(ctx, e.Store)
}

// nowhere is the network of the demo: nobody answers.
type nowhere struct{}

func (nowhere) RoundTrip(r *http.Request) (*http.Response, error) {
	return answer(r, http.StatusNotFound, map[string]any{"error": errClosed.Error()}), nil
}

// open is what the database still takes: the sessions, "Angemeldet bleiben" and the time of the last check.
var open = map[string][]string{
	"web_sessions": nil, // all columns
	"users":        {"remember_token", "updated_at"},
	"deployments":  {"updates_checked_at", "update_check_error", "updated_at"},
}

// lock makes the database refuse every other change, also in tables that come later.
func lock(ctx context.Context, s *store.Store) error {
	tables, err := names(ctx, s, `SELECT name FROM sqlite_master WHERE type = 'table' AND name NOT LIKE 'sqlite\_%' ESCAPE '\'`)
	if err != nil {
		return err
	}
	for _, table := range tables {
		columns, known := open[table]
		if known && columns == nil {
			continue
		}
		update := "UPDATE"
		if known {
			all, err := names(ctx, s, `SELECT name FROM pragma_table_info('`+table+`')`)
			if err != nil {
				return err
			}
			update += " OF " + strings.Join(slices.DeleteFunc(all, func(c string) bool { return slices.Contains(columns, c) }), ", ")
		}
		for i, change := range []string{"INSERT", update, "DELETE"} {
			if _, err := s.DB.ExecContext(ctx, fmt.Sprintf(`CREATE TRIGGER demo_%s_%d BEFORE %s ON %s BEGIN SELECT RAISE(ABORT, '%s'); END`, table, i, change, table, Message)); err != nil {
				return fmt.Errorf("%s: %w", table, err)
			}
		}
	}
	return nil
}

func names(ctx context.Context, s *store.Store, query string) ([]string, error) {
	rows, err := s.DB.QueryContext(ctx, query)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, err
		}
		out = append(out, name)
	}
	return out, rows.Err()
}

// Checked is the search for updates of the demo: the sample versions stay, only the time moves, so that a
// demo that runs for weeks still looks current.
func Checked(ctx context.Context, s *store.Store) error {
	managed, err := s.ManagedDeployments(ctx)
	if err != nil {
		return err
	}
	for _, d := range managed {
		if err := s.SetDeployment(ctx, d.ID, store.Fields{"updates_checked_at": store.DBTime(s.Now())}); err != nil {
			return err
		}
	}
	return nil
}

const (
	minute = time.Minute
	hour   = time.Hour
	day    = 24 * time.Hour
)
