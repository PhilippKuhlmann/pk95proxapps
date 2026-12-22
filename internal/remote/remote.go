// Package remote runs scripts in a container over SSH.
package remote

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"time"

	"golang.org/x/crypto/ssh"
)

// Machine is a container the program is signed in to.
type Machine interface {
	// Run runs a script and gives its exit code. When ctx ends, the script is stopped.
	Run(ctx context.Context, s Script) (int, error)
	Close()
}

// Script is run with bash as root. Env are variables for it.
type Script struct {
	Text    string
	Env     map[string]string
	Timeout time.Duration
	Line    func(string) // every line it prints, as it is: what is secret has to be hidden by the caller
	Warn    func(string) // a problem that does not make the script fail
}

// Target is where to sign in.
type Target struct {
	Address  string   // host:port
	HostKeys []string // expected SHA256 fingerprints, as ssh-keygen prints them; none = no check
	Signer   ssh.Signer
	Older    []ssh.Signer  // keys of before, tried after Signer
	Timeout  time.Duration // how long to wait for the container
	Retry    time.Duration // between two tries
	Wait     func(why string)
}

// Error is an answer for the user.
type Error struct{ Message string }

func (e *Error) Error() string { return e.Message }

const (
	dialTimeout    = 8 * time.Second
	commandTimeout = 30 * time.Second // for the small commands around a script
	keepAlive      = 20 * time.Second
	maxLine        = 64 << 10
)

// grace comes on top of the limit the container itself keeps.
var grace = 30 * time.Second

// Connect tries until the container lets the program in. A wrong host key ends it at once, before the
// program signs in: something else answers at that address.
func Connect(ctx context.Context, t Target) (Machine, error) {
	host, _, err := net.SplitHostPort(t.Address)
	if err != nil {
		return nil, err
	}
	until := time.Now().Add(t.Timeout)
	last := "Zeitüberschreitung"
	for attempt := 0; ; attempt++ {
		c, err := connect(ctx, host, t)
		if err == nil {
			return c, nil
		}
		if ctx.Err() != nil {
			return nil, context.Cause(ctx)
		}
		var foreign *Error
		if errors.As(err, &foreign) {
			return nil, err
		}
		last = Reason(err)
		if attempt%5 == 0 && t.Wait != nil {
			t.Wait(fmt.Sprintf("Warte auf SSH (%s): %s", host, last))
		}
		if time.Now().Add(t.Retry).After(until) {
			return nil, &Error{fmt.Sprintf("SSH auf %s nicht erreichbar: %s", host, last)}
		}
		select {
		case <-ctx.Done():
			return nil, context.Cause(ctx)
		case <-time.After(t.Retry):
		}
	}
}

// Reason says in German why there is no connection.
func Reason(err error) string {
	var timeout net.Error
	switch {
	case errors.Is(err, syscall.ECONNREFUSED):
		return "Verbindung abgelehnt"
	case errors.Is(err, syscall.EHOSTUNREACH), errors.Is(err, syscall.ENETUNREACH), errors.Is(err, syscall.EHOSTDOWN):
		return "Adresse nicht erreichbar"
	case errors.As(err, &timeout) && timeout.Timeout():
		return "Zeitüberschreitung"
	case strings.Contains(err.Error(), "unable to authenticate"):
		return "Anmeldung mit dem Deployer-Schlüssel abgelehnt"
	}
	return err.Error()
}

type conn struct {
	client *ssh.Client
	done   chan struct{}
}

func connect(ctx context.Context, host string, t Target) (*conn, error) {
	ctx, cancel := context.WithTimeout(ctx, 2*dialTimeout)
	defer cancel()
	raw, err := (&net.Dialer{Timeout: dialTimeout}).DialContext(ctx, "tcp", t.Address)
	if err != nil {
		return nil, err
	}
	stop := context.AfterFunc(ctx, func() { raw.Close() })
	var foreign error
	config := &ssh.ClientConfig{User: "root", Auth: []ssh.AuthMethod{ssh.PublicKeys(append([]ssh.Signer{t.Signer}, t.Older...)...)}, Timeout: dialTimeout,
		HostKeyCallback: func(_ string, _ net.Addr, key ssh.PublicKey) error {
			foreign = checkHostKey(host, key, t.HostKeys)
			return foreign
		}}
	c, channels, requests, err := ssh.NewClientConn(raw, t.Address, config)
	if !stop() && err == nil {
		err = context.DeadlineExceeded
	}
	if err != nil {
		raw.Close()
		if foreign != nil {
			return nil, foreign
		}
		return nil, err
	}
	out := &conn{client: ssh.NewClient(c, channels, requests), done: make(chan struct{})}
	go out.stayAlive()
	return out, nil
}

// checkHostKey compares with the keys Proxmox printed when it created the container.
func checkHostKey(host string, key ssh.PublicKey, expected []string) error {
	got := Fingerprint(ssh.FingerprintSHA256(key))
	known := false
	for _, e := range expected {
		if e = Fingerprint(e); e != "" {
			if e == got {
				return nil
			}
			known = true
		}
	}
	if !known {
		return nil
	}
	return &Error{fmt.Sprintf("Der SSH-Hostschlüssel von %s (SHA256:%s) passt nicht zu den Schlüsseln, die Proxmox beim Anlegen erzeugt hat – "+
		"Verbindung aus Sicherheitsgründen abgebrochen (antwortet ein anderes Gerät auf dieser IP?).", host, got)}
}

// Fingerprint brings "SHA256:…=" and the bare text into one form.
func Fingerprint(v string) string {
	v = strings.TrimSpace(v)
	if len(v) >= 7 && strings.EqualFold(v[:7], "SHA256:") {
		v = v[7:]
	}
	return strings.TrimRight(v, "=")
}

// stayAlive notices a container that is gone, so that a script does not wait for ever.
func (c *conn) stayAlive() {
	for {
		select {
		case <-c.done:
			return
		case <-time.After(keepAlive):
		}
		answer := make(chan error, 1)
		go func() {
			_, _, err := c.client.SendRequest("keepalive@openssh.com", true, nil)
			answer <- err
		}()
		select {
		case <-c.done:
			return
		case err := <-answer:
			if err == nil {
				continue
			}
		case <-time.After(2 * keepAlive):
		}
		c.client.Close()
		return
	}
}

func (c *conn) Close() {
	select {
	case <-c.done:
	default:
		close(c.done)
	}
	c.client.Close()
}

// command runs something small; input goes to its standard input, never onto the command line.
func (c *conn) command(ctx context.Context, line, input string) error {
	ctx, cancel := context.WithTimeout(ctx, commandTimeout)
	defer cancel()
	s, err := c.client.NewSession()
	if err != nil {
		return err
	}
	defer s.Close()
	s.Stdin = strings.NewReader(input)
	done := make(chan error, 1)
	go func() { done <- s.Run(line) }()
	select {
	case err = <-done:
	case <-ctx.Done():
		return context.Cause(ctx)
	}
	var exit *ssh.ExitError
	if errors.As(err, &exit) {
		return fmt.Errorf("Exit-Code %d", exit.ExitStatus())
	}
	return err
}

var validName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// Run puts the script and the variables into a private directory and runs
// "setsid -w timeout --kill-after=15 <seconds> bash <dir>/run.sh". The "timeout" in the container kills
// the whole process group when the time is up, and setsid gives the script a group of its own, so that
// "pkill -f <dir>/run.sh" stops it as well. run.sh deletes the variables right after reading them; the
// directory is always removed.
func (c *conn) Run(ctx context.Context, s Script) (code int, err error) {
	seconds := max(1, int(s.Timeout/time.Second))
	overdue := &Error{fmt.Sprintf("Zeitüberschreitung beim Ausführen des Skripts (nach %d s)", seconds)}
	id := make([]byte, 8)
	_, _ = rand.Read(id) // never fails
	dir := "/root/.pk95proxapps-" + hex.EncodeToString(id)

	var env strings.Builder
	for _, k := range slices.Sorted(maps.Keys(s.Env)) {
		if validName.MatchString(k) {
			env.WriteString(k + "=" + Quote(s.Env[k]) + "\n")
		}
	}
	runner := "set -a\n. " + dir + "/env\nset +a\nrm -f " + dir + "/env\nset -euo pipefail\nexport DEBIAN_FRONTEND=noninteractive\ncd /root\n" +
		s.Text + "\n"

	if err := c.command(ctx, "umask 077 && mkdir -m 700 "+dir, ""); err != nil {
		return 0, c.lost(ctx, "Im Container ließ sich kein Verzeichnis anlegen", err)
	}
	running := false
	defer func() { c.cleanUp(ctx, dir, running, s.Warn) }()
	for _, f := range []struct{ name, text string }{{"env", env.String()}, {"run.sh", runner}} {
		if err := c.command(ctx, "umask 077 && cat > "+dir+"/"+f.name, f.text); err != nil {
			return 0, c.lost(ctx, "Datei "+dir+"/"+f.name+" konnte nicht übertragen werden", err)
		}
	}

	session, err := c.client.NewSession()
	if err != nil {
		return 0, c.lost(ctx, "Das Skript konnte nicht gestartet werden", err)
	}
	defer session.Close()
	out, err := session.StdoutPipe()
	if err != nil {
		return 0, err
	}
	begin := time.Now()
	if err := session.Start(fmt.Sprintf("setsid -w timeout --kill-after=15 %d bash %s/run.sh 2>&1", seconds, dir)); err != nil {
		return 0, c.lost(ctx, "Das Skript konnte nicht gestartet werden", err)
	}
	running = true

	lines, end, gone := make(chan string), make(chan error, 1), make(chan struct{})
	defer close(gone)
	go func() {
		read(out, func(line string) {
			select {
			case lines <- line:
			case <-gone:
			}
		})
		end <- session.Wait()
	}()
	limit := time.NewTimer(time.Duration(seconds)*time.Second + grace)
	defer limit.Stop()
	for {
		select {
		case <-ctx.Done():
			return 0, context.Cause(ctx)
		case <-limit.C:
			return 0, overdue
		case line := <-lines:
			if s.Line != nil {
				s.Line(line)
			}
		case err := <-end:
			var exit *ssh.ExitError
			if err != nil && !errors.As(err, &exit) {
				return 0, &Error{"Die SSH-Verbindung wurde während des Skripts unterbrochen."}
			}
			running = false
			if exit != nil {
				code = exit.ExitStatus()
			}
			if code == 124 && time.Since(begin) >= time.Duration(seconds-1)*time.Second {
				return 0, overdue
			}
			return code, nil
		}
	}
}

// lost says what could not be done; the end of ctx stays what it is.
func (c *conn) lost(ctx context.Context, what string, err error) error {
	if ctx.Err() != nil {
		return context.Cause(ctx)
	}
	return &Error{what + ": " + err.Error()}
}

// cleanUp stops a script that still runs and removes its directory.
func (c *conn) cleanUp(ctx context.Context, dir string, running bool, warn func(string)) {
	ctx = context.WithoutCancel(ctx)
	if running {
		// "[/]" keeps the pattern from matching the shell that runs pkill itself
		_ = c.command(ctx, "pkill -f '[/]"+strings.TrimPrefix(dir, "/")+"/run.sh'; true", "")
	}
	if err := c.command(ctx, "rm -rf "+dir, ""); err != nil {
		text := fmt.Sprintf("Aufräumen im Container fehlgeschlagen (%s): %s", dir, err)
		if running {
			text += " – das Skript läuft eventuell noch."
		}
		slog.Warn(text)
		if warn != nil {
			warn(text)
		}
	}
}

// read hands on every line that is not empty. Of an endless one only the beginning counts.
func read(r io.Reader, line func(string)) {
	in := bufio.NewReaderSize(r, 4096)
	var buf []byte
	flush := func() {
		if text := strings.TrimRight(strings.ToValidUTF8(string(buf), "?"), "\r"); strings.TrimSpace(text) != "" {
			line(text)
		}
		buf = buf[:0]
	}
	for {
		part, err := in.ReadSlice('\n')
		if room := maxLine - len(buf); room > 0 {
			buf = append(buf, part[:min(room, len(part))]...)
		}
		switch {
		case err == nil:
			buf = []byte(strings.TrimSuffix(string(buf), "\n"))
			flush()
		case !errors.Is(err, bufio.ErrBufferFull):
			flush()
			return
		}
	}
}

var plain = regexp.MustCompile(`^[A-Za-z0-9_@%+=:,./-]+$`)

// Quote makes a text one word for the shell.
func Quote(v string) string {
	if plain.MatchString(v) && !strings.HasSuffix(v, "\n") {
		return v
	}
	return "'" + strings.ReplaceAll(v, "'", `'"'"'`) + "'"
}

// Mask hides the secrets in a text; short ones would hide too much.
func Mask(text string, secrets []string) string {
	for _, s := range secrets {
		if len([]rune(s)) >= 4 {
			text = strings.ReplaceAll(text, s, "••••••")
		}
	}
	return text
}
