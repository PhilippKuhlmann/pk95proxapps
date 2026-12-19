// Package config reads the environment variables. They are those of 1.x, so an existing
// docker-compose.yml and .env keep working.
package config

import (
	"fmt"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	_ "time/tzdata"

	"pk95proxapps/internal/laravel"
)

type Config struct {
	Version  string // 2.0.0, "main" or "dev"
	Listen   string
	Storage  string // volume: database, app key, SSH key, setup code
	Database string
	AppKey   string
	AppURL   *url.URL // address for passkeys

	// PK95 Core runs this instance: it uses the API with its token, the own interface is off.
	Core      bool
	CoreURL   string
	CoreToken string // "" when it is shorter than 32 characters: then nobody gets in

	Demo bool // sample data, nothing leaves the program; never under Core

	SessionLifetime time.Duration
	SecureCookies   bool // always; otherwise as the request came in
	TrustedProxies  Proxies

	CatalogDir string // "" = the built-in catalog
	BaseScript string // "" = the built-in script that prepares a new container
	SSHKey     string // private key of the deployer

	PollInterval  time.Duration // between two looks at a task of Proxmox
	RetryInterval time.Duration // between two tries of SSH, DHCP and health checks
	DeployBudget  time.Duration // for one whole deployment
}

// DeployTimeout ends a deployment that does not stop by itself; the budget ends it earlier.
const DeployTimeout = 2 * time.Hour

// MoveTo makes dir the volume: the demo never touches the real one.
func (c *Config) MoveTo(dir string) {
	c.Storage, c.Database, c.SSHKey = dir, filepath.Join(dir, "database.sqlite"), sshKey(dir)
}

func sshKey(storage string) string {
	return filepath.Join(storage, "app", "private", "ssh", "id_ed25519")
}

const budget = DeployTimeout - 5*time.Minute

// Load reads the environment; get is os.Getenv outside of tests.
func Load(get func(string) string) (*Config, error) {
	or := func(key, def string) string {
		if v := strings.TrimSpace(get(key)); v != "" {
			return v
		}
		return def
	}
	// PROXAPPS_* are the names from before 1.3, they still count
	own := func(key, def string) string { return or("PK95PROXAPPS_"+key, or("PROXAPPS_"+key, def)) }
	c := &Config{
		Version: own("VERSION", "dev"),
		Listen:  own("LISTEN", ":8080"),
		Storage: own("STORAGE", "/app/storage"),

		Core:          strings.TrimSpace(get("PK95_CORE_MODE")) == "1",
		CoreURL:       strings.TrimRight(or("PK95_CORE_URL", ""), "/"),
		SecureCookies: flag(get("SESSION_SECURE_COOKIE")),

		CatalogDir: own("CATALOG", ""),
		BaseScript: own("BASE_SCRIPT", ""),
	}
	if c.Core {
		if token := strings.TrimSpace(get("PK95_CORE_TOKEN")); len(token) >= 32 {
			c.CoreToken = token
		}
	}
	c.Demo = flag(get("PK95_DEMO")) && !c.Core
	c.Database = or("DB_DATABASE", filepath.Join(c.Storage, "database.sqlite"))
	c.SSHKey = own("SSH_KEY", sshKey(c.Storage))

	for _, t := range []struct {
		key, def string
		dst      *time.Duration
	}{
		{"POLL_INTERVAL", "1.5", &c.PollInterval}, {"RETRY_INTERVAL", "3", &c.RetryInterval}, {"DEPLOY_BUDGET", "6900", &c.DeployBudget},
	} {
		seconds, err := strconv.ParseFloat(own(t.key, t.def), 64)
		if err != nil || !(seconds >= 0 && seconds <= 1e6) {
			return nil, fmt.Errorf("PK95PROXAPPS_%s: keine Sekundenzahl", t.key)
		}
		*t.dst = time.Duration(seconds * float64(time.Second))
	}
	if c.DeployBudget <= 0 || c.DeployBudget > budget {
		c.DeployBudget = budget
	}

	minutes, err := strconv.Atoi(or("SESSION_LIFETIME", "720"))
	if err != nil || minutes < 1 {
		return nil, fmt.Errorf("SESSION_LIFETIME: keine Minutenzahl")
	}
	c.SessionLifetime = time.Duration(minutes) * time.Minute

	if c.TrustedProxies, err = parseProxies(get("TRUSTED_PROXIES")); err != nil {
		return nil, err
	}
	if c.AppURL, err = url.Parse(or("APP_URL", "http://localhost")); err != nil || c.AppURL.Host == "" {
		return nil, fmt.Errorf("APP_URL: keine vollständige Adresse")
	}
	if c.AppKey, err = appKey(or("APP_KEY", ""), filepath.Join(c.Storage, "app", "private", "app.key"), c.Demo); err != nil {
		return nil, err
	}
	return c, nil
}

func flag(v string) bool {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "1", "true", "yes", "on":
		return true
	}
	return false
}

// appKey returns the key from the environment or the volume and creates it on the first start. It
// encrypts the token secrets and passwords: never in the image, and without it they are lost.
func appKey(fromEnv, file string, demo bool) (string, error) {
	if demo {
		return laravel.NewAppKey(), nil
	}
	if fromEnv != "" {
		return fromEnv, nil
	}
	raw, err := os.ReadFile(file)
	if err == nil && len(strings.TrimSpace(string(raw))) > 0 {
		return strings.TrimSpace(string(raw)), nil
	}
	if err != nil && !os.IsNotExist(err) {
		return "", fmt.Errorf("Anwendungsschlüssel lesen: %w", err) // never replace a key that exists
	}
	if err := os.MkdirAll(filepath.Dir(file), 0o750); err != nil {
		return "", err
	}
	key := laravel.NewAppKey()
	return key, os.WriteFile(file, []byte(key), 0o600)
}

// VersionLabel is the version as the pages show it: "v2.0.0", but "dev" and "main" as they are.
func (c *Config) VersionLabel() string {
	v := strings.TrimPrefix(c.Version, "v")
	if v != "" && v[0] >= '0' && v[0] <= '9' {
		return "v" + v
	}
	return c.Version
}

// Proxies are the reverse proxies whose X-Forwarded-… headers count. Nobody else's do, so that an
// address for the sign-in limit cannot be made up.
type Proxies struct {
	all  bool
	nets []netip.Prefix
}

func parseProxies(v string) (Proxies, error) {
	var p Proxies
	for part := range strings.SplitSeq(v, ",") {
		part = strings.TrimSpace(part)
		switch {
		case part == "":
		case part == "*" || part == "**":
			p.all = true
		case strings.Contains(part, "/"):
			n, err := netip.ParsePrefix(part)
			if err != nil {
				return p, fmt.Errorf("TRUSTED_PROXIES: %q ist kein Netz", part)
			}
			p.nets = append(p.nets, n.Masked())
		default:
			a, err := netip.ParseAddr(part)
			if err != nil {
				return p, fmt.Errorf("TRUSTED_PROXIES: %q ist keine Adresse", part)
			}
			p.nets = append(p.nets, netip.PrefixFrom(a.Unmap(), a.Unmap().BitLen()))
		}
	}
	return p, nil
}

// Trust says whether the headers of a connection from addr count.
func (p Proxies) Trust(addr netip.Addr) bool {
	if p.all {
		return true
	}
	for _, n := range p.nets {
		if n.Contains(addr.Unmap()) {
			return true
		}
	}
	return false
}

// Client is the address of the browser: the nearest one in X-Forwarded-For that is no trusted proxy.
func (p Proxies) Client(remote netip.Addr, forwarded []string) netip.Addr {
	if !p.Trust(remote) {
		return remote.Unmap()
	}
	hops := strings.Split(strings.Join(forwarded, ","), ",")
	client := remote.Unmap()
	for i := len(hops) - 1; i >= 0; i-- {
		a, err := netip.ParseAddr(strings.TrimSpace(hops[i]))
		if err != nil {
			break
		}
		client = a.Unmap()
		if p.all || !p.Trust(client) {
			break
		}
	}
	return client
}
