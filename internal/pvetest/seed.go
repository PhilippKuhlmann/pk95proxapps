package pvetest

import (
	"context"
	"database/sql"
	"encoding/base64"
	"path/filepath"
	"strings"
	"testing"

	"pk95proxapps/internal/doc"
	"pk95proxapps/internal/laravel"
	"pk95proxapps/internal/store"
)

// Values that must never show up in an answer or a log.
const (
	TokenSecret  = "00000000-1111-2222-3333-444444444444"
	RootPassword = "RootPw987654"
	AppPassword  = "Secret123456"
)

// Fingerprint is the certificate of the seeded connection.
var Fingerprint = strings.TrimSuffix(strings.Repeat("AB:", 32), ":")

// Store is an empty database.
func Store(t testing.TB) *store.Store {
	t.Helper()
	crypt, err := laravel.NewCrypt(laravel.NewAppKey())
	if err != nil {
		t.Fatal(err)
	}
	s, err := store.Open(filepath.Join(t.TempDir(), "database.sqlite"), crypt)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

// Connection adds a connection to the cluster.
func Connection(t testing.TB, s *store.Store) *store.Connection {
	t.Helper()
	c := &store.Connection{Name: "Homelab", URL: "https://pve.test:8006", TokenID: "proxapps@pve!deploy", TLSMode: "pin",
		Fingerprint: Fingerprint, Pin: "sha256//" + base64.StdEncoding.EncodeToString(make([]byte, 32))}
	if err := s.SaveConnection(context.Background(), c, TokenSecret); err != nil {
		t.Fatal(err)
	}
	c, err := s.Connection(context.Background(), c.ID)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// Profile adds a network profile.
func Profile(t testing.TB, s *store.Store, change func(*store.Profile)) *store.Profile {
	t.Helper()
	p := &store.Profile{Name: "LAN", Bridge: "vmbr0", CIDR: "192.0.2.0/24", Gateway: "192.0.2.1", DNS: "192.0.2.1",
		PoolStart: "192.0.2.50", PoolEnd: "192.0.2.99"}
	if change != nil {
		change(p)
	}
	if err := s.SaveProfile(context.Background(), p); err != nil {
		t.Fatal(err)
	}
	return p
}

// Finished are the fields of a deployment that worked.
func Finished() store.Fields {
	return store.Fields{"status": store.Success, "step": "done", "finished_at": "2026-12-01 10:00:00",
		"result": doc.Doc{"url": "http://192.0.2.53:80/", "user": "admin", "password_param": "ADMIN_PASS", "notes": "", "container_created": true}}
}

// Deployment adds one of AdGuard Home on the connection (0 = none) and then changes its fields.
func Deployment(t testing.TB, s *store.Store, connection int64, vmid int, f store.Fields) *store.Deployment {
	t.Helper()
	ctx := context.Background()
	d := &store.Deployment{AppID: "adguard-home", AppName: "AdGuard Home", ConnectionID: connection, Node: "pve1", VMID: vmid,
		Hostname: "adguard", IP: "192.0.2.53", Spec: doc.Doc{
			"app_id": "adguard-home", "node": "pve1", "vmid": vmid, "hostname": "adguard", "cores": 1, "memory": 512, "swap": 512, "disk": 4,
			"rootfs_storage": "local-lvm", "template_storage": "local", "template": "", "profile_id": nil,
			"net": doc.Doc{"mode": "static", "ip": "192.0.2.53", "prefix": 24, "gateway": "192.0.2.1", "bridge": "vmbr0", "vlan": nil,
				"dns": "192.0.2.1", "searchdomain": "", "firewall": false},
			"unprivileged": true, "nesting": true, "onboot": true, "tags": "pk95proxapps", "ssh_keys": "", "apt_upgrade": true,
			"destroy_on_failure": false, "timezone": "Europe/Berlin", "params": doc.Doc{"ADMIN_USER": "admin", "WEB_PORT": "80"}}}
	err := s.CreateDeployment(ctx, d, store.Secrets{RootPassword: RootPassword, Params: map[string]string{"ADMIN_PASS": AppPassword}},
		"Eingeplant.", func(*sql.Tx) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	if len(f) > 0 {
		if err := s.SetDeployment(ctx, d.ID, f); err != nil {
			t.Fatal(err)
		}
	}
	if d, err = s.Deployment(ctx, d.ID); err != nil {
		t.Fatal(err)
	}
	return d
}

// Run adds an update of a deployment.
func Run(t testing.TB, s *store.Store, deployment int64, f store.Fields) *store.Run {
	t.Helper()
	ctx := context.Background()
	r, err := s.CreateRun(ctx, deployment, "manual", func(*sql.Tx, int64) error { return nil })
	if err != nil || r == nil {
		t.Fatal(r, err)
	}
	if len(f) > 0 {
		if err := s.SetRun(ctx, r.ID, f); err != nil {
			t.Fatal(err)
		}
	}
	if r, err = s.Run(ctx, r.ID); err != nil {
		t.Fatal(err)
	}
	return r
}
