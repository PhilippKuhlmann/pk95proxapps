package config

import (
	"net/netip"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func load(t *testing.T, env map[string]string) *Config {
	t.Helper()
	if env["PK95PROXAPPS_STORAGE"] == "" {
		env["PK95PROXAPPS_STORAGE"] = t.TempDir()
	}
	c, err := Load(func(k string) string { return env[k] })
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestNamesFromBefore13(t *testing.T) {
	c := load(t, map[string]string{"PROXAPPS_CATALOG": "/old", "PROXAPPS_VERSION": "1.2.0", "PROXAPPS_RETRY_INTERVAL": "0.5",
		"PK95PROXAPPS_VERSION": "2.0.0"})
	if c.CatalogDir != "/old" || c.Version != "2.0.0" || c.RetryInterval != 500*time.Millisecond || c.VersionLabel() != "v2.0.0" {
		t.Fatalf("%+v", c)
	}
}

func TestCoreMode(t *testing.T) {
	token := "0123456789abcdef0123456789abcdef"
	c := load(t, map[string]string{"PK95_CORE_MODE": "1", "PK95_CORE_URL": "http://core.example/", "PK95_CORE_TOKEN": token, "PK95_DEMO": "1"})
	if !c.Core || c.Demo || c.CoreURL != "http://core.example" || c.CoreToken != token {
		t.Fatalf("%+v", c)
	}
	if c = load(t, map[string]string{"PK95_CORE_MODE": "1", "PK95_CORE_TOKEN": "short"}); c.CoreToken != "" {
		t.Fatal("a short token counts")
	}
	if c = load(t, map[string]string{"PK95_CORE_MODE": "true", "PK95_CORE_TOKEN": token, "PK95_DEMO": "yes"}); !c.Core || c.CoreToken != token || c.Demo {
		t.Fatalf("%+v", c)
	}
	if c = load(t, map[string]string{"PK95_CORE_MODE": "0", "PK95_CORE_TOKEN": token, "PK95_DEMO": "yes"}); c.Core || c.CoreToken != "" || !c.Demo {
		t.Fatalf("%+v", c)
	}
	if c = load(t, map[string]string{"PK95_DEMO": "0"}); c.Demo {
		t.Fatal("PK95_DEMO=0")
	}
}

func TestBudgetEndsBeforeTheJob(t *testing.T) {
	for v, want := range map[string]time.Duration{"": 6900 * time.Second, "60": time.Minute, "99999": 6900 * time.Second, "0": 6900 * time.Second} {
		if c := load(t, map[string]string{"PK95PROXAPPS_DEPLOY_BUDGET": v}); c.DeployBudget != want {
			t.Errorf("%q: %v", v, c.DeployBudget)
		}
	}
}

func TestAppKeyStaysInTheVolume(t *testing.T) {
	dir := t.TempDir()
	first := load(t, map[string]string{"PK95PROXAPPS_STORAGE": dir})
	again := load(t, map[string]string{"PK95PROXAPPS_STORAGE": dir})
	info, err := os.Stat(filepath.Join(dir, "app", "private", "app.key"))
	if err != nil || first.AppKey != again.AppKey || info.Mode().Perm() != 0o600 {
		t.Fatal(first.AppKey == again.AppKey, info, err)
	}
	if demo := load(t, map[string]string{"PK95PROXAPPS_STORAGE": dir, "PK95_DEMO": "on"}); demo.AppKey == first.AppKey {
		t.Fatal("the demo uses the real key")
	}
}

func TestClientBehindProxies(t *testing.T) {
	c := load(t, map[string]string{"TRUSTED_PROXIES": "192.0.2.0/24"})
	proxy, other := netip.MustParseAddr("192.0.2.1"), netip.MustParseAddr("198.51.100.9")
	if got := c.TrustedProxies.Client(proxy, []string{"203.0.113.7, 192.0.2.2"}); got.String() != "203.0.113.7" {
		t.Error(got)
	}
	if got := c.TrustedProxies.Client(other, []string{"203.0.113.7"}); got != other {
		t.Error(got)
	}
}

// 1.x ran with any value, so an update must not end with a program that does not start.
func TestOddValuesDoNotStopTheStart(t *testing.T) {
	proxy, client := netip.MustParseAddr("192.0.2.1"), "203.0.113.7"
	for env, want := range map[[2]string]struct {
		host     string
		warnings int
	}{
		{"APP_URL", "192.0.2.10:8080"}:              {"192.0.2.10:8080", 1},
		{"APP_URL", "proxapps.example.com"}:         {"proxapps.example.com", 1},
		{"APP_URL", "https://"}:                     {"localhost", 1},
		{"SESSION_LIFETIME", "12h"}:                 {"localhost", 1},
		{"SESSION_LIFETIME", "0"}:                   {"localhost", 1},
		{"PK95PROXAPPS_POLL_INTERVAL", "ja"}:        {"localhost", 1},
		{"TRUSTED_PROXIES", "traefik,192.0.2.0/33"}: {"localhost", 2},
	} {
		c := load(t, map[string]string{env[0]: env[1]})
		if c.AppURL.Host != want.host || len(c.Warnings) != want.warnings || c.SessionLifetime != 12*time.Hour || c.PollInterval != 1500*time.Millisecond {
			t.Errorf("%v: %s %v", env, c.AppURL.Host, c.Warnings)
		}
		if got := c.TrustedProxies.Client(proxy, []string{client}); got != proxy {
			t.Errorf("%v: traut %s", env, got)
		}
	}
	for v, trusted := range map[string]bool{"traefik, 192.0.2.1": true, "REMOTE_ADDR": true, "*": true, "private_ranges": false, "": false} {
		c := load(t, map[string]string{"TRUSTED_PROXIES": v})
		if got := c.TrustedProxies.Client(proxy, []string{client}); (got.String() == client) != trusted {
			t.Errorf("%q: %s", v, got)
		}
	}
	c := load(t, map[string]string{"TRUSTED_PROXIES": "private_ranges"})
	if !c.TrustedProxies.Trust(netip.MustParseAddr("172.17.0.1")) || len(c.Warnings) != 0 {
		t.Error("private_ranges:", c.Warnings)
	}
}

func TestAddressesAsProxiesWriteThem(t *testing.T) {
	c := load(t, map[string]string{"TRUSTED_PROXIES": "192.0.2.0/24"})
	for header, want := range map[string]string{"203.0.113.7:51234": "203.0.113.7", "[2001:db8::5]:443": "2001:db8::5", "2001:db8::5": "2001:db8::5",
		"203.0.113.7, unknown": "203.0.113.7", "": "192.0.2.1", "198.51.100.1, 203.0.113.7": "203.0.113.7"} {
		if got := c.TrustedProxies.Client(netip.MustParseAddr("192.0.2.1"), []string{header}); got.String() != want {
			t.Errorf("%q: %s", header, got)
		}
	}
}
