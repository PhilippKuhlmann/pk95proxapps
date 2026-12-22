package engine

import (
	"context"
	"crypto/tls"
	"encoding/base64"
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

	"golang.org/x/crypto/ssh"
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

// signIn opens the SSH connection to the container of a deployment. While a replaced deployer key is kept,
// it is tried as well, and the container gets the new one.
func (e *Engine) signIn(ctx context.Context, d *store.Deployment, ip string, hostKeys []string, timeout time.Duration, wait func(string)) (remote.Machine, error) {
	key, err := e.Key.Signer()
	if err != nil {
		return nil, err
	}
	older, err := e.Key.Retired()
	if err != nil {
		e.Log.Error("Alte Deployer-Schlüssel", "error", err)
		older = nil
	}
	m, err := e.SSH(ctx, remote.Target{Address: net.JoinHostPort(ip, "22"), HostKeys: hostKeys, Signer: key, Older: older, Timeout: timeout,
		Retry: e.Config.RetryInterval, Wait: wait})
	if err == nil && len(older) > 0 {
		e.switchKey(ctx, m, d, key, older)
	}
	return m, err
}

// keySwitch puts the deployer key into authorized_keys of root and takes the replaced ones out: by the key
// itself, whatever stands before and after it. Other keys stay.
const keySwitch = `f=/root/.ssh/authorized_keys
install -d -m 0700 /root/.ssh
touch "$f"
awk -v old="$PK95PROXAPPS_OLD_KEYS" -v new="$PK95PROXAPPS_NEW_KEY" '
  BEGIN { n = split(old, o, " "); for (i = 1; i <= n; i++) drop[o[i]] = 1; split(new, k, " ") }
  { for (i = 1; i <= NF; i++) { if ($i in drop) next; if ($i == k[2]) has = 1 } print }
  END { if (!has) print new }' "$f" > "$f.pk95proxapps"
chmod 600 "$f.pk95proxapps"
mv "$f.pk95proxapps" "$f"`

// switchKey moves a container to the deployer key. It is noted on the deployment; once every container has
// the key, the replaced ones are deleted. When it fails, the old key stays and the next sign-in tries again.
func (e *Engine) switchKey(ctx context.Context, m remote.Machine, d *store.Deployment, key ssh.Signer, older []ssh.Signer) {
	var blobs []string
	for _, s := range older {
		blobs = append(blobs, base64.StdEncoding.EncodeToString(s.PublicKey().Marshal()))
	}
	exit, err := m.Run(ctx, remote.Script{Text: keySwitch, Timeout: time.Minute, Line: func(string) {},
		Env: scriptEnv(map[string]string{"NEW_KEY": public(key), "OLD_KEYS": strings.Join(blobs, " ")})})
	if err == nil && exit != 0 {
		err = fmt.Errorf("Exit-Code %d", exit)
	}
	if err == nil {
		_, err = e.update(ctx, d, "", store.Fields{"result": d.Result.With(doc.Doc{"deployer_key": ssh.FingerprintSHA256(key.PublicKey()),
			"deployer_key_at": e.Store.Now().Unix()})}, false)
	}
	if err != nil {
		e.Log.Warn("Neuer Deployer-Schlüssel nicht übertragen", "deployment", d.ID, "error", err)
		return
	}
	e.line(ctx, d.ID, 0, "info", "", "Der Container hat jetzt den neuen Deployer-Schlüssel.")
	e.forgetOldKeys(ctx, ssh.FingerprintSHA256(key.PublicKey()))
}

// forgetOldKeys deletes the replaced deployer keys when no container may need them any more: every one has the
// key, and none has a snapshot of an update from before it got it, which a rollback would bring back.
func (e *Engine) forgetOldKeys(ctx context.Context, current string) {
	all, _, err := e.Store.Deployments(ctx, store.All, 1, 0)
	if err != nil {
		return
	}
	for _, d := range all {
		mayExist := !d.Result.Bool("container_removed") && (d.Status == store.Success || d.Active() || d.Result.Bool("container_created"))
		if !mayExist {
			continue
		}
		if d.Result.Str("deployer_key") != current {
			return
		}
		since := time.Unix(int64(d.Result.Int("deployer_key_at")), 0)
		if !d.Result.Has("deployer_key_at") {
			since = e.Store.Now()
		}
		if before, err := e.Store.SnapshotSince(ctx, d.ID, since); err != nil || before {
			return
		}
	}
	if err := e.Key.Forget(); err != nil {
		e.Log.Error("Alte Deployer-Schlüssel löschen", "error", err)
		return
	}
	e.Log.Info("Alle Container haben den neuen Deployer-Schlüssel, die alten sind gelöscht.")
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
