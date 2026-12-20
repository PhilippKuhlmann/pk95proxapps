// Command devserver runs PK95 ProxApps with sample data and the made-up Proxmox cluster of the tests.
// Nothing leaves the program. With a token it runs in Core mode, to build the pages of PK95 Core against:
//
//	PK95_CORE_TOKEN=<at least 32 characters> go run ./internal/pvetest/devserver
//
// Without one it shows its own interface (npm run build first); /setup makes the account.
//
// It listens on 127.0.0.1:8095 (PK95PROXAPPS_LISTEN changes that) and starts anew every time. Jobs only
// wait: nothing is deployed, updated or removed.
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"pk95proxapps/internal/catalog"
	"pk95proxapps/internal/config"
	"pk95proxapps/internal/doc"
	"pk95proxapps/internal/engine"
	"pk95proxapps/internal/jobs"
	"pk95proxapps/internal/proxmox"
	"pk95proxapps/internal/pvetest"
	"pk95proxapps/internal/store"
	"pk95proxapps/internal/web"
)

// tb lets the helpers of the tests run in a program.
type tb struct {
	testing.TB
	dir string
}

func (t tb) Helper()           {}
func (t tb) Cleanup(func())    {}
func (t tb) TempDir() string   { return t.dir }
func (t tb) Fatal(args ...any) { fmt.Fprintln(os.Stderr, args...); os.Exit(1) }

func main() {
	dir, err := os.MkdirTemp("", "pk95proxapps-dev-")
	t := tb{dir: dir}
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(func(key string) string {
		switch key {
		case "PK95_CORE_MODE":
			if os.Getenv("PK95_CORE_TOKEN") == "" {
				return ""
			}
			return "1"
		case "PK95PROXAPPS_STORAGE":
			return dir
		case "PK95PROXAPPS_LISTEN":
			if os.Getenv(key) == "" {
				return "127.0.0.1:8095"
			}
		}
		return os.Getenv(key)
	})
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Core && cfg.CoreToken == "" {
		t.Fatal("PK95_CORE_TOKEN ist kürzer als 32 Zeichen")
	}
	apps := "catalog"
	if cfg.CatalogDir != "" {
		apps = cfg.CatalogDir
	}
	if _, err := os.Stat(filepath.Join(apps, "adguard-home")); err != nil {
		t.Fatal("Bitte im Verzeichnis des Repositorys starten:", err)
	}
	s := pvetest.Store(t)
	conn := pvetest.Connection(t, s)
	pvetest.Profile(t, s, func(p *store.Profile) { p.VMIDPattern = "{o3}{o4:03}" })

	log := slog.Default()
	e := engine.New(s, jobs.New(s, log), catalog.New(os.DirFS(apps), true), cfg, log)
	pve, back, stopping := sample(t, s, conn)
	e.Transport, e.HTTP = pve, &http.Client{Transport: pve}
	e.Ping = func(context.Context, string) bool { return false }
	e.Inspect = func(_ context.Context, url string) (proxmox.Certificate, error) {
		address, err := proxmox.NormalizeURL(url)
		return proxmox.Certificate{URL: address, Fingerprint: pvetest.Fingerprint, Pin: conn.Pin}, err
	}
	if _, err := e.Rollback(context.Background(), back.DeploymentID, back.ID); err != nil { // waits like every job here
		t.Fatal(err)
	}
	go shuttingDown(e, stopping)
	server, err := web.New(e, os.DirFS("public"))
	if err != nil {
		t.Fatal(err)
	}
	log.Info("Entwicklungsserver läuft", "adresse", cfg.Listen)
	t.Fatal(http.ListenAndServe(cfg.Listen, server.Handler()))
}

// shuttingDown keeps an action running for a deployment: each one is given up after three minutes.
func shuttingDown(e *engine.Engine, id int64) {
	for {
		_, err := e.Action(context.Background(), id, "shutdown")
		var busy *engine.Conflict
		if err != nil && !errors.As(err, &busy) {
			e.Log.Warn("Beispielaktion", "error", err)
			return
		}
		time.Sleep(time.Second)
	}
}

// sample adds a deployment in every state, with updates and protocols. It returns the update one of them
// shall go back from and the deployment that shall shut down.
func sample(t tb, s *store.Store, c *store.Connection) (*pvetest.Cluster, *store.Run, int64) {
	ctx, pve := context.Background(), pvetest.New()
	done := func(more store.Fields) store.Fields {
		f := pvetest.Finished()
		for k, v := range more {
			f[k] = v
		}
		return f
	}
	current := pvetest.Deployment(t, s, c.ID, 2053, done(nil))
	old := pvetest.Deployment(t, s, c.ID, 2054, done(store.Fields{"hostname": "adguard-alt", "ip": "192.0.2.54", "app_version": "v0.107.0",
		"latest_version": "v0.108.0", "os_updates": 7, "updates_checked_at": "2026-12-01 12:00:00"}))
	pvetest.Deployment(t, s, c.ID, 2055, store.Fields{"hostname": "wartet", "ip": "192.0.2.55"})
	running := pvetest.Deployment(t, s, c.ID, 2056, store.Fields{"hostname": "laeuft", "ip": "192.0.2.56", "status": store.Running, "step": "base",
		"result": doc.Doc{"container_created": true}})
	pvetest.Deployment(t, s, c.ID, 2057, store.Fields{"hostname": "kaputt", "ip": "192.0.2.57", "status": store.Failed, "step": "ssh",
		"error": "SSH nicht erreichbar", "finished_at": "2026-12-01 11:00:00", "result": doc.Doc{"container_created": true}})
	pvetest.Deployment(t, s, c.ID, 2058, store.Fields{"hostname": "abgebrochen", "ip": "192.0.2.58", "status": store.Cancelled,
		"finished_at": "2026-12-01 11:00:00"})
	pvetest.Deployment(t, s, c.ID, 2059, done(store.Fields{"hostname": "weg", "ip": "192.0.2.59", "status": store.Removed,
		"result": doc.Doc{"container_created": true, "container_removed": true}}))

	run := pvetest.Run(t, s, old.ID, store.Fields{"status": store.Success, "step": "done", "from_version": "v0.106.0", "to_version": "v0.107.0",
		"os_packages": 12, "snapshot": "pa-update-1", "snapshot_exists": true, "started_at": "2026-11-20 03:00:00", "finished_at": "2026-11-20 03:04:00"})
	for i, line := range []string{"Container wird geprüft.", "Snapshot pa-update-1 angelegt.", "12 Debian-Pakete aktualisiert.", "Fertig."} {
		if err := s.AddLog(ctx, old.ID, run.ID, []string{"info", "info", "cmd", "success"}[i], "u_check", line); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.AddLog(ctx, running.ID, 0, "info", "base", "Grundeinrichtung läuft."); err != nil {
		t.Fatal(err)
	}
	// one that is being removed, one that goes back to its snapshot and one that shuts down
	going := pvetest.Deployment(t, s, c.ID, 2060, done(store.Fields{"hostname": "geht", "ip": "192.0.2.60", "status": store.Removing, "step": "r_stop"}))
	restored := pvetest.Deployment(t, s, c.ID, 2061, done(store.Fields{"hostname": "zurueck", "ip": "192.0.2.61", "app_version": "v0.108.0"}))
	stopping := pvetest.Deployment(t, s, c.ID, 2062, done(store.Fields{"hostname": "faehrt-runter", "ip": "192.0.2.62"}))
	if _, err := s.DB.Exec(`UPDATE deployments SET created_at = '2026-12-01 10:50:00' WHERE finished_at IS NOT NULL`); err != nil { // not after the end
		t.Fatal(err)
	}
	for _, l := range [][2]string{{"r_check", "Entfernen von Container 2060 eingeplant."}, {"r_stop", "Stoppe Container 2060 …"}} {
		if err := s.AddLog(ctx, going.ID, 0, "info", l[0], l[1]); err != nil {
			t.Fatal(err)
		}
	}
	back := pvetest.Run(t, s, restored.ID, store.Fields{"status": store.Success, "step": "done", "from_version": "v0.107.0", "to_version": "v0.108.0",
		"snapshot": "pa-update-2", "snapshot_exists": true, "started_at": "2026-12-01 03:00:00", "finished_at": "2026-12-01 03:04:00"})
	for _, d := range []*store.Deployment{current, old, restored, stopping} {
		path := fmt.Sprintf("GET /nodes/pve1/lxc/%d/", d.VMID)
		pve.Set(path+"status/current", pvetest.M{"status": "running", "uptime": 86400, "mem": 180 << 20, "maxmem": 512 << 20, "cpu": 0.03, "cpus": 1})
		pve.Set(path+"config", pvetest.M{"hostname": d.Hostname, "tags": fmt.Sprintf("pk95proxapps;pk95proxapps-d%d", d.ID)})
		for _, action := range []string{"start", "shutdown", "stop", "reboot"} {
			pve.Task(fmt.Sprintf("POST /nodes/pve1/lxc/%d/status/%s", d.VMID, action),
				fmt.Sprintf("UPID:pve1:0001:0:0:vz%s:%d:proxapps@pve!deploy:", action, d.VMID), "OK")
		}
	}
	pve.Set("GET /nodes/pve1/tasks/UPID:pve1:0001:0:0:vzshutdown:2062:proxapps@pve!deploy:/status", pvetest.M{"status": "running"})
	return pve, back, stopping.ID
}
