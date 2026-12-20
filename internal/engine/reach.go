package engine

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"

	"pk95proxapps/internal/catalog"
	"pk95proxapps/internal/doc"
	"pk95proxapps/internal/proxmox"
	"pk95proxapps/internal/remote"
	"pk95proxapps/internal/store"
)

// What deployments and updates both need to reach a container and the app in it.

// failed is an expected end of a run: its text says everything.
type failed struct{ message string }

func (e *failed) Error() string { return e.message }

func fail(format string, args ...any) error { return &failed{fmt.Sprintf(format, args...)} }

// expected says whether the text of an error is made for the user; anything else belongs into the log
// of the program as well.
func expected(err error) bool {
	var f *failed
	var c *Conflict
	var u *Upstream
	var p *proxmox.Error
	var r *remote.Error
	return errors.As(err, &f) || errors.As(err, &c) || errors.As(err, &u) || errors.As(err, &p) || errors.As(err, &r)
}

// signIn opens the SSH connection to a container.
func (e *Engine) signIn(ctx context.Context, ip string, hostKeys []string, timeout time.Duration, wait func(string)) (remote.Machine, error) {
	key, err := e.Key.Signer()
	if err != nil {
		return nil, err
	}
	return e.SSH(ctx, remote.Target{Address: net.JoinHostPort(ip, "22"), HostKeys: hostKeys, Signer: key, Timeout: timeout,
		Retry: e.Config.RetryInterval, Wait: wait})
}

// scriptEnv are the variables for a script, also with the prefix from before 1.3 that older catalogs use.
func scriptEnv(vars map[string]string) map[string]string {
	env := map[string]string{}
	for k, v := range vars {
		env["PK95PROXAPPS_"+k], env["PROXAPPS_"+k] = v, v
	}
	return env
}

// appEnv are the variables for the scripts of an app: where it runs and what the user chose.
func appEnv(d *store.Deployment, secrets store.Secrets) map[string]string {
	env := scriptEnv(map[string]string{"IP": d.IP, "HOSTNAME": d.Hostname, "VMID": strconv.Itoa(d.VMID)})
	params := d.Params()
	for k := range params {
		env[k] = params.Str(k)
	}
	for k, v := range secrets.Params {
		env[k] = v
	}
	return env
}

// placeholders are the values for {ip}, {hostname}, {vmid} and {PARAM} in the texts of an app.
func placeholders(d *store.Deployment) map[string]string {
	out := map[string]string{}
	params := d.Params()
	for k := range params {
		out[k] = params.Str(k)
	}
	out["ip"], out["hostname"], out["vmid"] = d.IP, d.Hostname, strconv.Itoa(d.VMID)
	return out
}

// baseScript prepares a new container.
func (e *Engine) baseScript() (string, error) {
	file := e.Config.BaseScript
	if file == "" {
		return e.Base, nil
	}
	raw, err := os.ReadFile(file)
	if err != nil {
		return "", fail("Grundskript %s fehlt.", file)
	}
	return string(raw), nil
}

// pause waits between two tries.
func (e *Engine) pause(ctx context.Context) error {
	select {
	case <-ctx.Done():
		return context.Cause(ctx)
	case <-time.After(e.Config.RetryInterval):
		return nil
	}
}

// ---- whether the app answers -----------------------------------------------------------------

// probe asks an app in a container: its certificate is self-signed and where it redirects to does not matter.
func probe() *http.Client {
	return &http.Client{
		Timeout:       5 * time.Second,
		Transport:     &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}, DisableKeepAlives: true},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

func dial(ctx context.Context, address string) error {
	c, err := (&net.Dialer{Timeout: 3 * time.Second}).DialContext(ctx, "tcp", address)
	if err == nil {
		c.Close()
	}
	return err
}

// reason says why something did not answer, without the address: that stands before it.
func reason(err error) string {
	var u *url.Error
	if errors.As(err, &u) {
		err = u.Err
	}
	return remote.Reason(err)
}

var hostPort = regexp.MustCompile(`^\[?([A-Za-z0-9.:-]+?)\]?:(\d{1,5})$`)

// parsePort reads "host:port" ("[v6]:port"), "" when it is none.
func parsePort(target string) string {
	m := hostPort.FindStringSubmatch(strings.TrimSpace(target))
	if m == nil {
		return ""
	}
	if n, _ := strconv.Atoi(m[2]); n < 1 || n > 65535 {
		return ""
	}
	return net.JoinHostPort(m[1], m[2])
}

// checkTime is how long the app has to answer its health check.
func checkTime(app *catalog.App) time.Duration {
	if app != nil {
		if n, ok := app.Healthcheck.IntOK("timeout"); ok {
			return time.Duration(n) * time.Second
		}
	}
	return 2 * time.Minute
}

// verify waits until the app answers. after is "" or " nach dem Update".
func (e *Engine) verify(ctx context.Context, app *catalog.App, values map[string]string, timeout time.Duration, after string, say func(string)) error {
	var check doc.Doc
	if app != nil {
		check = app.Healthcheck
	}
	address, port := catalog.Render(check.Str("url"), values), catalog.Render(check.Str("tcp"), values)
	var try func() (ok, why string)
	var given func(why string) error
	switch {
	case address != "":
		say("Prüfe " + address + " …")
		given = func(why string) error { return fail("Dienst unter %s%s nicht erreichbar (%s).", address, after, why) }
		try = func() (string, string) {
			req, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
			if err != nil {
				return "", "keine gültige Adresse"
			}
			resp, err := e.Probe.Do(req)
			if err != nil {
				return "", reason(err)
			}
			resp.Body.Close()
			if resp.StatusCode >= 500 {
				return "", fmt.Sprintf("HTTP %d", resp.StatusCode)
			}
			return fmt.Sprintf("Antwort HTTP %d – Dienst erreichbar.", resp.StatusCode), ""
		}
	case port != "":
		target := parsePort(port)
		if target == "" {
			return fail("Ungültige Funktionsprüfung '%s' im Katalog.", port)
		}
		say("Prüfe TCP-Port " + port + " …")
		given = func(string) error { return fail("Port %s nimmt%s keine Verbindungen an.", port, after) }
		try = func() (string, string) {
			if err := e.Dial(ctx, target); err != nil {
				return "", reason(err)
			}
			return "Port " + port + " erreichbar – Dienst läuft.", ""
		}
	default:
		say("Keine Funktionsprüfung definiert.")
		return nil
	}
	for until := time.Now().Add(timeout); ; {
		ok, why := try()
		if ctx.Err() != nil {
			return context.Cause(ctx)
		}
		if ok != "" {
			say(ok)
			return nil
		}
		if err := e.pause(ctx); err != nil {
			return err
		}
		if !time.Now().Before(until) {
			return given(why)
		}
	}
}
