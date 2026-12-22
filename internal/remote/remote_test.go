package remote

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"net"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
)

// container is an SSH server that notes the commands and answers scripts as the test says.
type container struct {
	t       *testing.T
	address string
	host    ssh.Signer
	client  ssh.Signer

	mu     sync.Mutex
	cmds   []string
	files  map[string]string
	logins int
	script func(out io.Writer, stopped <-chan struct{}) int // -1 = the connection breaks
	fail   string                                           // commands that start like this fail
	stop   chan struct{}
}

func signer(t *testing.T) ssh.Signer {
	t.Helper()
	_, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	s, err := ssh.NewSignerFromKey(key)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func start(t *testing.T, script func(io.Writer, <-chan struct{}) int) *container {
	t.Helper()
	c := &container{t: t, host: signer(t), client: signer(t), files: map[string]string{}, script: script, stop: make(chan struct{})}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	c.address = l.Addr().String()
	config := &ssh.ServerConfig{PublicKeyCallback: func(_ ssh.ConnMetadata, key ssh.PublicKey) (*ssh.Permissions, error) {
		c.mu.Lock()
		defer c.mu.Unlock()
		c.logins++
		if ssh.FingerprintSHA256(key) != ssh.FingerprintSHA256(c.client.PublicKey()) {
			return nil, errors.New("unbekannt")
		}
		return nil, nil
	}}
	config.AddHostKey(c.host)
	go func() {
		for {
			raw, err := l.Accept()
			if err != nil {
				return
			}
			go c.serve(raw, config)
		}
	}()
	return c
}

func (c *container) serve(raw net.Conn, config *ssh.ServerConfig) {
	defer raw.Close()
	_, channels, requests, err := ssh.NewServerConn(raw, config)
	if err != nil {
		return
	}
	go ssh.DiscardRequests(requests)
	for nc := range channels {
		ch, reqs, err := nc.Accept()
		if err != nil {
			return
		}
		go func() {
			defer ch.Close()
			for r := range reqs {
				if r.Type != "exec" {
					_ = r.Reply(false, nil)
					continue
				}
				_ = r.Reply(true, nil)
				var p struct{ Command string }
				_ = ssh.Unmarshal(r.Payload, &p)
				code := c.run(p.Command, ch)
				if code < 0 {
					raw.Close()
					return
				}
				_, _ = ch.SendRequest("exit-status", false, ssh.Marshal(struct{ Code uint32 }{uint32(code)}))
				return
			}
		}()
	}
}

var target = regexp.MustCompile(`^umask 077 && cat > (\S+)$`)

func (c *container) run(cmd string, ch ssh.Channel) int {
	input := ""
	if target.MatchString(cmd) {
		raw, _ := io.ReadAll(ch)
		input = string(raw)
	}
	c.mu.Lock()
	c.cmds = append(c.cmds, cmd)
	if m := target.FindStringSubmatch(cmd); m != nil {
		c.files[m[1]] = input
	}
	fail := c.fail != "" && strings.HasPrefix(cmd, c.fail)
	if strings.HasPrefix(cmd, "pkill ") {
		close(c.stop)
	}
	c.mu.Unlock()
	if fail {
		return 1
	}
	if strings.HasPrefix(cmd, "setsid ") && c.script != nil {
		return c.script(ch, c.stop)
	}
	return 0
}

func (c *container) commands() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.cmds)
}

func (c *container) file(suffix string) string {
	c.mu.Lock()
	defer c.mu.Unlock()
	for name, text := range c.files {
		if strings.HasSuffix(name, suffix) {
			return text
		}
	}
	return ""
}

func (c *container) target() Target {
	return Target{Address: c.address, Signer: c.client, Timeout: 5 * time.Second, Retry: 10 * time.Millisecond}
}

func (c *container) connect() Machine {
	c.t.Helper()
	m, err := Connect(c.t.Context(), c.target())
	if err != nil {
		c.t.Fatal(err)
	}
	c.t.Cleanup(m.Close)
	return m
}

func say(text string, code int) func(io.Writer, <-chan struct{}) int {
	return func(out io.Writer, _ <-chan struct{}) int { _, _ = io.WriteString(out, text); return code }
}

// A script that prints nothing until somebody stops it.
func hang(_ io.Writer, stopped <-chan struct{}) int { <-stopped; return 143 }

func TestFingerprintMatchesOpenSSH(t *testing.T) {
	// ssh-keygen -lf of this key prints SHA256:BrMg81bfXDQJQQxvaHjreqgE7p/rpYvNX/ejEBYAmUo
	key, _, _, _, err := ssh.ParseAuthorizedKey([]byte("ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIJf+xC7PUe626tob3HTjpxyUTFnMHwGpXfha5X6N18gE"))
	if err != nil {
		t.Fatal(err)
	}
	const want = "BrMg81bfXDQJQQxvaHjreqgE7p/rpYvNX/ejEBYAmUo"
	for _, v := range []string{ssh.FingerprintSHA256(key), "SHA256:" + want + "=", want, " sha256:" + want} {
		if got := Fingerprint(v); got != want {
			t.Errorf("%s: %s", v, got)
		}
	}
}

func TestConnectChecksTheHostKey(t *testing.T) {
	c := start(t, nil)
	to := c.target()
	to.HostKeys = []string{"other", ssh.FingerprintSHA256(c.host.PublicKey()) + "="}
	m, err := Connect(t.Context(), to)
	if err != nil {
		t.Fatal(err)
	}
	m.Close()
	m.Close() // twice does no harm

	before := c.logins
	to.HostKeys = []string{"Xv8b3Qb6f0FQx2bqvHkqzLwE4m3cBf5iUZ1k8gYpNnA"}
	tries := 0
	to.Wait = func(string) { tries++ }
	_, err = Connect(t.Context(), to)
	if err == nil || !strings.Contains(err.Error(), "SSH-Hostschlüssel von 127.0.0.1 ("+ssh.FingerprintSHA256(c.host.PublicKey())+")") ||
		!strings.Contains(err.Error(), "aus Sicherheitsgründen abgebrochen") {
		t.Error(err)
	}
	if c.logins != before || tries != 0 {
		t.Error("bei einem fremden Gerät angemeldet oder noch einmal versucht:", c.logins-before, tries)
	}

	to.HostKeys = []string{""}
	if m, err = Connect(t.Context(), to); err != nil {
		t.Error("ohne bekannte Schlüssel:", err)
	} else {
		m.Close()
	}
}

// After a new deployer key, a container that only knows the old one is still reached with it.
func TestConnectWithAnOlderKey(t *testing.T) {
	c := start(t, nil)
	to := c.target()
	to.Signer, to.Older = signer(t), []ssh.Signer{signer(t), c.client}
	m, err := Connect(t.Context(), to)
	if err != nil {
		t.Fatal(err)
	}
	m.Close()
	to.Older = nil
	to.Timeout = 60 * time.Millisecond
	if _, err := Connect(t.Context(), to); err == nil {
		t.Error("ohne den alten Schlüssel angemeldet")
	}
}

func TestConnectGivesUp(t *testing.T) {
	c := start(t, nil)
	to := c.target()
	to.Signer, to.Timeout = signer(t), 60*time.Millisecond
	var waits []string
	to.Wait = func(why string) { waits = append(waits, why) }
	_, err := Connect(t.Context(), to)
	if err == nil || err.Error() != "SSH auf 127.0.0.1 nicht erreichbar: Anmeldung mit dem Deployer-Schlüssel abgelehnt" {
		t.Error(err)
	}
	if len(waits) == 0 || !strings.HasPrefix(waits[0], "Warte auf SSH (127.0.0.1): ") {
		t.Error(waits)
	}

	l, _ := net.Listen("tcp", "127.0.0.1:0")
	to.Address = l.Addr().String()
	l.Close()
	if _, err = Connect(t.Context(), to); err == nil || !strings.HasSuffix(err.Error(), "Verbindung abgelehnt") {
		t.Error(err)
	}

	stop := errors.New("abgebrochen")
	ctx, cancel := context.WithCancelCause(t.Context())
	to.Timeout, to.Wait = time.Minute, func(string) { cancel(stop) }
	if _, err = Connect(ctx, to); !errors.Is(err, stop) {
		t.Error(err)
	}
}

func TestRunStreamsTheOutputAndCleansUp(t *testing.T) {
	c := start(t, func(out io.Writer, _ <-chan struct{}) int {
		for _, part := range []string{"hello\nwor", "ld\r\n\n  \n", "tail"} {
			_, _ = io.WriteString(out, part)
			time.Sleep(5 * time.Millisecond)
		}
		return 0
	})
	var lines []string
	code, err := c.connect().Run(t.Context(), Script{Text: "echo hi", Env: map[string]string{"A": "x y", "bad-key": "no", "B": "Geheim123"},
		Timeout: 30 * time.Minute, Line: func(l string) { lines = append(lines, l) }, Warn: func(w string) { t.Error(w) }})
	if code != 0 || err != nil || !slices.Equal(lines, []string{"hello", "world", "tail"}) {
		t.Fatalf("%d %v %q", code, err, lines)
	}
	cmds := c.commands()
	var dir string
	for _, cmd := range cmds {
		if m := regexp.MustCompile(`^setsid -w timeout --kill-after=15 1800 bash (/root/\.pk95proxapps-[0-9a-f]{16})/run\.sh 2>&1$`).FindStringSubmatch(cmd); m != nil {
			dir = m[1]
		}
		if strings.Contains(cmd, "Geheim123") || strings.HasPrefix(cmd, "pkill") {
			t.Error(cmd)
		}
	}
	if dir == "" || cmds[0] != "umask 077 && mkdir -m 700 "+dir || cmds[len(cmds)-1] != "rm -rf "+dir {
		t.Fatal(cmds)
	}
	if env := c.file("/env"); env != "A='x y'\nB=Geheim123\n" {
		t.Errorf("%q", env)
	}
	if run := c.file("/run.sh"); !strings.HasPrefix(run, "set -a\n. "+dir+"/env\nset +a\nrm -f "+dir+"/env\nset -euo pipefail\n") ||
		!strings.HasSuffix(run, "echo hi\n") {
		t.Errorf("%q", run)
	}
}

func TestRunGivesTheExitCode(t *testing.T) {
	c := start(t, say("", 3))
	if code, err := c.connect().Run(t.Context(), Script{Text: "false", Timeout: time.Minute}); code != 3 || err != nil {
		t.Error(code, err)
	}
	// 124 long before the time is up is the script's own
	c = start(t, say("", 124))
	if code, err := c.connect().Run(t.Context(), Script{Text: "false", Timeout: time.Minute}); code != 124 || err != nil {
		t.Error(code, err)
	}
	if code, err := c.connect().Run(t.Context(), Script{Text: "false", Timeout: time.Second}); err == nil ||
		err.Error() != "Zeitüberschreitung beim Ausführen des Skripts (nach 1 s)" {
		t.Error(code, err)
	}
}

func TestCancelStopsASilentScript(t *testing.T) {
	c := start(t, hang)
	stop := errors.New("abgebrochen")
	ctx, cancel := context.WithCancelCause(t.Context())
	m := c.connect()
	time.AfterFunc(50*time.Millisecond, func() { cancel(stop) })
	if _, err := m.Run(ctx, Script{Text: "sleep 600", Timeout: time.Minute}); !errors.Is(err, stop) {
		t.Error(err)
	}
	cmds := c.commands()
	n := len(cmds)
	if !regexp.MustCompile(`^pkill -f '\[/\]root/\.pk95proxapps-[0-9a-f]{16}/run\.sh'; true$`).MatchString(cmds[n-2]) || !strings.HasPrefix(cmds[n-1], "rm -rf ") {
		t.Error(cmds)
	}
}

func TestABrokenConnectionIsAnError(t *testing.T) {
	c := start(t, say("halb", -1))
	warned := ""
	_, err := c.connect().Run(t.Context(), Script{Text: "x", Timeout: time.Minute, Warn: func(w string) { warned = w }})
	if err == nil || err.Error() != "Die SSH-Verbindung wurde während des Skripts unterbrochen." {
		t.Error(err)
	}
	if !strings.HasSuffix(warned, "das Skript läuft eventuell noch.") {
		t.Error(warned)
	}
}

func TestProblemsAroundTheScript(t *testing.T) {
	c := start(t, say("", 0))
	c.fail = "rm -rf"
	var warnings []string
	code, err := c.connect().Run(t.Context(), Script{Text: "true", Timeout: time.Minute, Warn: func(w string) { warnings = append(warnings, w) }})
	if code != 0 || err != nil || len(warnings) != 1 || !strings.HasPrefix(warnings[0], "Aufräumen im Container fehlgeschlagen (/root/.pk95proxapps-") ||
		!strings.HasSuffix(warnings[0], "Exit-Code 1") {
		t.Error(code, err, warnings)
	}
	for prefix, want := range map[string]string{"umask 077 && mkdir": "kein Verzeichnis", "umask 077 && cat": "konnte nicht übertragen werden"} {
		c := start(t, nil)
		c.fail = prefix
		if _, err := c.connect().Run(t.Context(), Script{Text: "true", Timeout: time.Minute}); err == nil || !strings.Contains(err.Error(), want) {
			t.Error(prefix, err)
		}
		if slices.ContainsFunc(c.commands(), func(s string) bool { return strings.HasPrefix(s, "setsid") }) {
			t.Error("trotzdem gestartet")
		}
	}
}

func TestReadCutsEndlessLines(t *testing.T) {
	var lines []string
	read(strings.NewReader(strings.Repeat("x", 3*maxLine)+"Ende\nnext\xff\n"), func(l string) { lines = append(lines, l) })
	if len(lines) != 2 || len(lines[0]) != maxLine || lines[1] != "next?" {
		t.Error(len(lines), fmt.Sprint(len(lines[0])), lines[1:])
	}
}

func TestQuoteAndMask(t *testing.T) {
	for in, want := range map[string]string{"plain-value_1.2": "plain-value_1.2", "": "''", "it's $HOME": `'it'"'"'s $HOME'`, "a\n": "'a\n'"} {
		if got := Quote(in); got != want {
			t.Errorf("%q: %s", in, got)
		}
	}
	if got := Mask("pw=Geheim123 short=abc", []string{"Geheim123", "abc", ""}); got != "pw=•••••• short=abc" {
		t.Error(got)
	}
}

// The container ends a script itself; when it does not, the program does.
func TestScriptThatNeverEnds(t *testing.T) {
	before := grace
	grace = 50 * time.Millisecond
	defer func() { grace = before }()
	if _, err := start(t, hang).connect().Run(t.Context(), Script{Text: "sleep 600", Timeout: time.Second}); err == nil || !strings.HasPrefix(err.Error(), "Zeitüberschreitung beim Ausführen des Skripts") {
		t.Error(err)
	}
}
