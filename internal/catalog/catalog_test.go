package catalog

import (
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
)

func builtIn(t *testing.T) *Catalog {
	t.Helper()
	c := New(os.DirFS("../../catalog"), false)
	if p := c.Problems(); len(p) != 0 {
		t.Fatal(p)
	}
	return c
}

func TestEveryBuiltInAppIsComplete(t *testing.T) {
	c := builtIn(t)
	for _, id := range []string{"adguard-home", "nextcloud-aio", "vaultwarden", "node-red", "paperless-ngx", "immich", "rustdesk-server",
		"authentik", "bookstack", "forgejo", "jellyfin", "stirling-pdf"} {
		if c.Get(id) == nil {
			t.Error("fehlt:", id)
		}
	}
	tcp := regexp.MustCompile(`^\{ip\}:(\d+|\{[A-Z_]+\})$`)
	target := regexp.MustCompile(`^(https?://\{ip\}:\{[A-Z_]+\}|https?://\{ip\}:\d+|\{[A-Z_]+\})$`)
	name := regexp.MustCompile(`^[a-z0-9-]+$`)
	for _, a := range c.All() {
		if a.Icon == "" || len(a.Healthcheck) == 0 {
			t.Error(a.ID, "ohne Icon oder Funktionsprüfung")
		}
		port := a.Healthcheck.Str("tcp")
		if port != "" && !tcp.MatchString(port) {
			t.Error(a.ID, port)
		}
		// PK95 Core puts every app with a web interface behind the proxy. Apps without one (checked by
		// TCP port, e.g. RustDesk) are reached directly and have no proxy block.
		if (len(a.Proxy) > 0 || port == "") && (!target.MatchString(a.Proxy.Str("url")) || !name.MatchString(a.Proxy.Str("subdomain"))) {
			t.Error(a.ID, a.Proxy)
		}
		if key := a.Proxy.Str("domain_param"); key != "" && a.Param(key) == nil {
			t.Error(a.ID, "domain_param", key)
		}
		for _, p := range a.Params {
			if p.Generate && !p.Secret() { // would stand in the open part of the database
				t.Error(a.ID, "erzeugt kein Passwort:", p.Key)
			}
		}
		// the scripts run with "set -euo pipefail" over SSH: they must at least parse
		for _, script := range []string{a.InstallScript, a.UpdateScript} {
			cmd := exec.Command("bash", "-n")
			cmd.Stdin = strings.NewReader("set -euo pipefail\n" + script)
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Errorf("%s: %v %s", a.ID, err, out)
			}
		}
	}
}

func TestAdGuard(t *testing.T) {
	c := builtIn(t)
	a := c.Get("adguard-home")
	if a == nil || a.Name != "AdGuard Home" || a.Category != "Netzwerk" || a.Hostname != "adguard" || a.Template != "debian-13-standard" ||
		a.Resources != (Resources{1, 512, 512, 4}) || !a.Unprivileged || !a.Nesting || !a.OnBoot || !slices.Equal(a.Tags, []string{"dns", "adblock"}) ||
		!strings.Contains(a.InstallScript, "AdGuard") || a.Icon != "icon.svg" || a.Healthcheck.Str("url") != "http://{ip}:{WEB_PORT}/login.html" ||
		a.Access.Str("password_param") != "ADMIN_PASS" || len(a.Params) != 3 {
		t.Fatalf("%+v", a)
	}
	pass, port := a.Param("ADMIN_PASS"), a.Param("WEB_PORT")
	if !pass.Secret() || !pass.Generate || pass.MinLength != 8 || port.Default != 80 || *port.Min != 1 || *port.Max != 65535 || a.Param("NOPE") != nil {
		t.Fatal(pass, port)
	}
	if user := a.Param("ADMIN_USER"); user.Matches("bad user") || !user.Matches("admin") {
		t.Error("Muster von ADMIN_USER")
	}
	if c.Get("does-not-exist") != nil {
		t.Error("gibt es nicht")
	}
	raw, kind, err := c.IconFile("adguard-home")
	if err != nil || kind != "image/svg+xml" || !strings.Contains(string(raw), "<svg") {
		t.Error(kind, err)
	}
}

func TestRender(t *testing.T) {
	got := Render("http://{ip}:{WEB_PORT}/ {unknown} {vmid}", map[string]string{"ip": "192.0.2.5", "WEB_PORT": "3000", "vmid": "150"})
	if got != "http://192.0.2.5:3000/ {unknown} 150" {
		t.Error(got)
	}
	if got := Render("{ not a placeholder }", nil); got != "{ not a placeholder }" {
		t.Error(got)
	}
}

func TestBrokenAppsAreReported(t *testing.T) {
	file := func(v string) *fstest.MapFile { return &fstest.MapFile{Data: []byte(v)} }
	c := New(fstest.MapFS{
		"good/app.yaml":     file("name: Gut\ncategory: B\nparameters:\n  - {key: TOKEN, label: Token}\n"),
		"good/install.sh":   file("echo ok\n"),
		"aaa/app.yaml":      file("name: Alpha\ncategory: A\n"),
		"aaa/install.sh":    file("echo ok\n"),
		"Bad_Id/app.yaml":   file("name: x\n"),
		"noscript/app.yaml": file("name: x\n"),
		"badparam/app.yaml": file("parameters:\n  - {key: lower, label: L}\n"), "badparam/install.sh": file(""),
		"badtype/app.yaml": file("parameters:\n  - {key: OK, label: L, type: color}\n"), "badtype/install.sh": file(""),
		"badregex/app.yaml": file("parameters:\n  - {key: OK, label: L, pattern: '(?=x)'}\n"), "badregex/install.sh": file(""),
		"broken/app.yaml": file("name: [unclosed\n"), "broken/install.sh": file(""),
	}, false)
	var ids []string
	for _, a := range c.All() {
		ids = append(ids, a.ID)
	}
	if !slices.Equal(ids, []string{"aaa", "good"}) {
		t.Fatal(ids)
	}
	good := c.Get("good")
	if good.Param("TOKEN").Type != "text" || good.Icon != "" {
		t.Error(good)
	}
	found := map[string]string{}
	for _, p := range c.Problems() {
		found[p.File] = p.Error
	}
	for file, want := range map[string]string{
		"Bad_Id/app.yaml":   "ungültige id 'Bad_Id'",
		"noscript/app.yaml": "Installationsskript 'install.sh' fehlt",
		"badparam/app.yaml": "ungültiger Parameter-Schlüssel 'lower'",
		"badtype/app.yaml":  "unbekannter Parametertyp 'color'",
		"badregex/app.yaml": "unlesbares Muster beim Parameter 'OK'",
		"broken/app.yaml":   "yaml",
	} {
		if !strings.Contains(found[file], want) {
			t.Errorf("%s: %q", file, found[file])
		}
	}
	if len(found) != 6 {
		t.Error(found)
	}
}
