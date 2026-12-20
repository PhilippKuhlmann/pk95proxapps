// PK95 ProxApps: deploys apps as Debian containers on Proxmox VE and keeps them up to date.
package main

import (
	"context"
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"pk95proxapps/internal/catalog"
	"pk95proxapps/internal/config"
	"pk95proxapps/internal/demo"
	"pk95proxapps/internal/engine"
	"pk95proxapps/internal/jobs"
	"pk95proxapps/internal/laravel"
	"pk95proxapps/internal/store"
	"pk95proxapps/internal/web"
)

// The apps that can be deployed: app.yaml and scripts.
//
//go:embed catalog
var catalogFiles embed.FS

// Prepares a new container before the app is installed.
//
//go:embed resources/provisioning/base.sh
var baseScript string

// What the browser needs: the built styles and scripts (npm run build), fonts and images.
//
//go:embed all:public
var publicFiles embed.FS

// workers are the jobs that run side by side, as many as 1.x had.
const workers = 2

func main() {
	if err := run(); err != nil {
		slog.Error("PK95 ProxApps beendet sich", "error", err)
		os.Exit(1)
	}
}

func run() error {
	// the volume holds keys and password hashes: new files are for owner and group only
	syscall.Umask(0o027)
	log := slog.Default()
	cfg, err := config.Load(os.Getenv)
	if err != nil {
		return err
	}
	if cfg.Demo {
		dir, err := os.MkdirTemp("", "pk95proxapps-demo-")
		if err != nil {
			return err
		}
		defer os.RemoveAll(dir)
		cfg.MoveTo(dir)
	}
	for _, w := range cfg.Warnings {
		log.Warn(w)
	}
	crypt, err := laravel.NewCrypt(cfg.AppKey)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(cfg.Database), 0o750); err != nil {
		return err
	}
	s, err := store.Open(cfg.Database, crypt)
	if err != nil {
		return err
	}
	defer s.Close()
	apps, err := apps(cfg)
	if err != nil {
		return err
	}

	public, err := fs.Sub(publicFiles, "public")
	if err != nil {
		return err
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	queue := jobs.New(s, log)
	e := engine.New(s, queue, apps, cfg, log)
	e.Base = baseScript
	server, err := web.New(e, public)
	if err != nil {
		return err
	}
	if cfg.Demo {
		fmt.Println("==> Demo-Modus: Beispieldaten, nichts verlässt den Container")
		if err := demo.Install(ctx, e); err != nil {
			return err
		}
		schedule(ctx, log, 6*time.Hour, "Suche nach Updates", func(ctx context.Context) error { return demo.Checked(ctx, s) })
	} else {
		if err := setupCode(ctx, cfg, s); err != nil {
			return err
		}
		if err := e.Recover(ctx); err != nil {
			return err
		}
		queue.Start(ctx, workers)
		schedule(ctx, log, time.Minute, "Automatische Updates", e.AutoUpdate)
		schedule(ctx, log, 6*time.Hour, "Suche nach Updates", func(ctx context.Context) error { return e.Check(ctx, 0) })
	}
	schedule(ctx, log, time.Hour, "Aufräumen der Sitzungen", s.PruneSessions)

	srv := &http.Server{
		Addr: cfg.Listen, Handler: server.Handler(),
		ReadHeaderTimeout: 10 * time.Second, ReadTimeout: time.Minute, WriteTimeout: 2 * time.Minute, IdleTimeout: 2 * time.Minute,
	}
	done := make(chan error, 1)
	go func() { done <- srv.ListenAndServe() }()
	log.Info("PK95 ProxApps läuft", "adresse", cfg.Listen, "version", cfg.Version, "core", cfg.Core)
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
	}
	shutdown, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := srv.Shutdown(shutdown); err != nil && !errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	if !queue.Wait(5 * time.Second) {
		log.Warn("Ein Lauf ist noch nicht fertig und wird abgebrochen")
	}
	return nil
}

// setupCode prints the code for the first account to the container's log while there is none.
func setupCode(ctx context.Context, cfg *config.Config, s *store.Store) error {
	if cfg.Core {
		return nil // the users of PK95 Core
	}
	code, err := web.EnsureSetupCode(ctx, cfg, s)
	if err == nil && code != "" {
		fmt.Println("==> Einrichtungscode: " + code)
	}
	return err
}

// apps is the built-in catalog or the one of PK95PROXAPPS_CATALOG.
func apps(cfg *config.Config) (*catalog.Catalog, error) {
	if cfg.CatalogDir != "" {
		return catalog.New(os.DirFS(cfg.CatalogDir), true), nil
	}
	files, err := fs.Sub(catalogFiles, "catalog")
	return catalog.New(files, false), err
}

// schedule runs fn at every full minute, hour and so on (UTC), never twice at the same time. The same
// failure is logged once, not every minute.
func schedule(ctx context.Context, log *slog.Logger, d time.Duration, what string, fn func(context.Context) error) {
	go func() {
		last := ""
		for {
			now := time.Now()
			select {
			case <-ctx.Done():
				return
			case <-time.After(now.Truncate(d).Add(d).Sub(now)):
			}
			problem := ""
			if err := fn(ctx); err != nil && ctx.Err() == nil {
				problem = err.Error()
			}
			if problem != "" && problem != last {
				log.Warn(what+" fehlgeschlagen", "error", problem)
			} else if problem == "" && last != "" {
				log.Info(what + " geht wieder")
			}
			last = problem
		}
	}()
}
