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
	if c = load(t, map[string]string{"PK95_CORE_MODE": "true", "PK95_CORE_TOKEN": token, "PK95_DEMO": "yes"}); c.Core || c.CoreToken != "" || !c.Demo {
		t.Fatalf("%+v", c)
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
