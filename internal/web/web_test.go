package web

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"html"
	"io"
	"log/slog"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"pk95proxapps/internal/catalog"
	"pk95proxapps/internal/config"
	"pk95proxapps/internal/demo"
	"pk95proxapps/internal/engine"
	"pk95proxapps/internal/jobs"
	"pk95proxapps/internal/laravel"
	"pk95proxapps/internal/proxmox"
	"pk95proxapps/internal/pvetest"
	"pk95proxapps/internal/store"
)

const password = "lang-genug-1"

func TestMain(m *testing.M) {
	store.HashCost, wrongPasswordDelay = 4, 0
	os.Exit(m.Run())
}

type step = map[string]any

type buffer struct {
	mu sync.Mutex
	bytes.Buffer
}

func (b *buffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.Buffer.Write(p)
}

func (b *buffer) String() string { b.mu.Lock(); defer b.mu.Unlock(); return b.Buffer.String() }

// browser is a visitor of an instance with the made-up cluster of pvetest.
type browser struct {
	t      *testing.T
	server *Server
	store  *store.Store
	pve    *pvetest.Cluster
	base   string
	prefix string // of the live pages
	http   *http.Client
	log    *buffer

	mu    sync.Mutex
	clock time.Time
}

func (b *browser) now() time.Time        { b.mu.Lock(); defer b.mu.Unlock(); return b.clock }
func (b *browser) later(d time.Duration) { b.mu.Lock(); defer b.mu.Unlock(); b.clock = b.clock.Add(d) }

func start(t *testing.T, env map[string]string) *browser {
	t.Helper()
	dir := t.TempDir()
	cfg, err := config.Load(func(key string) string {
		if key == "PK95PROXAPPS_STORAGE" {
			return dir
		}
		return env[key]
	})
	if err != nil {
		t.Fatal(err)
	}
	crypt, err := laravel.NewCrypt(cfg.AppKey)
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(filepath.Join(dir, "test.sqlite"), crypt)
	if err != nil {
		t.Fatal(err)
	}
	b := &browser{t: t, store: st, pve: pvetest.New(), clock: time.Now(), log: &buffer{}}
	st.SetClock(b.now)
	log := slog.New(slog.NewTextHandler(b.log, nil))
	e := engine.New(st, jobs.New(st, log), catalog.New(os.DirFS("../../catalog"), false), cfg, log)
	e.Transport = b.pve
	e.Ping = func(context.Context, string) bool { return false }
	e.Inspect = func(_ context.Context, url string) (proxmox.Certificate, error) {
		address, err := proxmox.NormalizeURL(url)
		return proxmox.Certificate{URL: address, Fingerprint: pvetest.Fingerprint, Pin: "sha256//" + base64.StdEncoding.EncodeToString(make([]byte, 32))}, err
	}
	public := fstest.MapFS{"build/manifest.json": {Data: []byte(`{"resources/css/app.css":{"file":"assets/a.css"},"resources/js/app.js":{"file":"assets/a.js"}}`)},
		"build/assets/a.css": {Data: []byte("a{}")}, "pk95/logos/proxapps.svg": {Data: []byte(`<svg viewBox="0 0 1 1"/>`)}, "index.php": {Data: []byte("<?php")}}
	if cfg.Demo {
		if err := demo.Install(t.Context(), e); err != nil {
			t.Fatal(err)
		}
	}
	if b.server, err = New(e, public); err != nil {
		t.Fatal(err)
	}
	if b.server.live != nil { // none under PK95 Core
		b.prefix = b.server.live.Prefix
	}
	ts := httptest.NewServer(b.server.Handler())
	t.Cleanup(func() {
		ts.Close()
		e.Wait()
		for _, secret := range []string{password, pvetest.TokenSecret, pvetest.AppPassword, pvetest.RootPassword} {
			if strings.Contains(b.log.String(), secret) {
				t.Errorf("ein Geheimnis steht im Log: %s", b.log)
			}
		}
		st.Close()
	})
	b.base = ts.URL
	b.clean()
	return b
}

// clean is another browser without cookies.
func (b *browser) clean() {
	jar, _ := cookiejar.New(nil)
	b.http = &http.Client{Jar: jar, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}

func (b *browser) user(name, password string) *store.User {
	b.t.Helper()
	u, err := b.store.CreateFirstUser(b.t.Context(), name, password)
	if err != nil {
		b.t.Fatal(err)
	}
	return u
}

// member is a browser that is signed in.
func member(t *testing.T) *browser {
	t.Helper()
	b := start(t, nil)
	b.user("admin", password)
	b.leads(b.login("admin", password), "/")
	return b
}

func (b *browser) do(r *http.Request, err error) (*http.Response, string) {
	b.t.Helper()
	if err != nil {
		b.t.Fatal(err)
	}
	res, err := b.http.Do(r)
	if err != nil {
		b.t.Fatal(err)
	}
	defer res.Body.Close()
	body, err := io.ReadAll(res.Body)
	if err != nil {
		b.t.Fatal(err)
	}
	return res, string(body)
}

func (b *browser) get(path string) (*http.Response, string) {
	b.t.Helper()
	return b.do(http.NewRequest(http.MethodGet, b.base+path, nil))
}

func second(_ *http.Response, body string) string { return body }

var csrf = regexp.MustCompile(`<meta name="csrf-token" content="([^"]+)"`)

// post sends a form with the token of the page before.
func (b *browser) post(page, path string, form url.Values) (*http.Response, string) {
	b.t.Helper()
	_, body := b.get(page)
	m := csrf.FindStringSubmatch(body)
	if m == nil {
		b.t.Fatalf("%s hat kein Formular-Merkmal", page)
	}
	form.Set("_token", m[1])
	r, err := http.NewRequest(http.MethodPost, b.base+path, strings.NewReader(form.Encode()))
	if err == nil {
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	return b.do(r, err)
}

func (b *browser) login(name, password string, more ...string) *http.Response {
	b.t.Helper()
	form := url.Values{"username": {name}, "password": {password}}
	for _, m := range more {
		form.Set(m, "on")
	}
	res, _ := b.post("/login", "/login", form)
	return res
}

func (b *browser) leads(res *http.Response, to string) {
	b.t.Helper()
	if res.StatusCode != http.StatusFound || res.Header.Get("Location") != to {
		b.t.Fatalf("%s: %d nach %q statt %q", res.Request.URL.Path, res.StatusCode, res.Header.Get("Location"), to)
	}
}

func (b *browser) cookie(name string) string {
	u, _ := url.Parse(b.base)
	for _, c := range b.http.Jar.Cookies(u) {
		if c.Name == name {
			return c.Value
		}
	}
	return ""
}

func (b *browser) count(query string, args ...any) (n int) {
	b.t.Helper()
	if err := b.store.DB.QueryRowContext(b.t.Context(), query, args...).Scan(&n); err != nil {
		b.t.Fatal(err)
	}
	return n
}

func (b *browser) exec(query string, args ...any) {
	b.t.Helper()
	if _, err := b.store.DB.ExecContext(b.t.Context(), query, args...); err != nil {
		b.t.Fatal(err)
	}
}

// ---- live pages --------------------------------------------------------------------------------

// screen is a live page the way the browser holds it.
type screen struct {
	b        *browser
	token    string
	snapshot string
	html     string
	effects  map[string]any
	status   int
}

var snapshots = regexp.MustCompile(`wire:snapshot="([^"]*)"`)

// open loads a page and finds its component.
func (b *browser) open(path, name string) *screen {
	b.t.Helper()
	res, body := b.get(path)
	if res.StatusCode != http.StatusOK {
		b.t.Fatalf("%s: %d", path, res.StatusCode)
	}
	return (&screen{b: b, token: csrf.FindStringSubmatch(body)[1], html: body}).child(name)
}

// child is a component within the page; a deferred one loads at once.
func (p *screen) child(name string) *screen {
	p.b.t.Helper()
	c := *p
	for _, m := range snapshots.FindAllStringSubmatch(p.html, -1) {
		if s := html.UnescapeString(m[1]); strings.Contains(s, `"name":"`+name+`"`) {
			c.snapshot = s
			if strings.Contains(s, `"lazyLoaded":false`) {
				c.call("__lazyLoad", "")
			}
			return &c
		}
	}
	p.b.t.Fatalf("%s fehlt auf der Seite", name)
	return nil
}

func (p *screen) send(updates step, calls ...step) *screen {
	p.b.t.Helper()
	if calls == nil {
		calls = []step{}
	}
	body, err := json.Marshal(step{"_token": p.token, "components": []any{step{"snapshot": p.snapshot, "updates": updates, "calls": calls}}})
	if err != nil {
		p.b.t.Fatal(err)
	}
	r, err := http.NewRequest("POST", p.b.base+p.b.prefix+"/update", bytes.NewReader(body))
	if err == nil {
		r.Header.Set("X-Livewire", "1")
		r.Header.Set("Content-Type", "application/json")
	}
	res, answer := p.b.do(r, err)
	p.status, p.effects = res.StatusCode, nil
	if res.StatusCode != http.StatusOK {
		return p
	}
	var out struct {
		Components []struct {
			Snapshot string         `json:"snapshot"`
			Effects  map[string]any `json:"effects"`
		} `json:"components"`
	}
	if err := json.Unmarshal([]byte(answer), &out); err != nil || len(out.Components) != 1 {
		p.b.t.Fatalf("%v: %s", err, answer)
	}
	p.snapshot, p.effects = out.Components[0].Snapshot, out.Components[0].Effects
	if h, ok := p.effects["html"].(string); ok {
		p.html = h
	}
	return p
}

// set changes a field the page follows.
func (p *screen) set(field string, value any) *screen {
	p.b.t.Helper()
	return p.send(step{field: value})
}

func (p *screen) call(method string, params ...any) *screen {
	p.b.t.Helper()
	if params == nil {
		params = []any{}
	}
	return p.send(step{}, step{"method": method, "params": params})
}

// value is a field of the state, as "v.ip".
func (p *screen) value(path string) any {
	p.b.t.Helper()
	var snapshot struct {
		Data any `json:"data"`
	}
	if err := json.Unmarshal([]byte(p.snapshot), &snapshot); err != nil {
		p.b.t.Fatal(err)
	}
	v := snapshot.Data
	for _, key := range strings.Split(path, ".") {
		if pair, ok := v.([]any); ok && len(pair) == 2 { // [value, what it is]
			v = pair[0]
		}
		v = v.(map[string]any)[key]
	}
	return v
}

func (p *screen) holds(path string, want any) *screen {
	p.b.t.Helper()
	if got := p.value(path); got != want {
		p.b.t.Errorf("%s = %v statt %v", path, got, want)
	}
	return p
}

// shows compares with the text a person sees, in this order.
func (p *screen) shows(texts ...string) *screen {
	p.b.t.Helper()
	seen := visible(p.html)
	for _, want := range texts {
		i := strings.Index(seen, want)
		if i < 0 {
			p.b.t.Errorf("Es fehlt (in dieser Reihenfolge): %q", want)
			continue
		}
		seen = seen[i:]
	}
	return p
}

func (p *screen) hides(texts ...string) *screen {
	p.b.t.Helper()
	for _, no := range texts {
		if strings.Contains(visible(p.html), no) {
			p.b.t.Errorf("Zu viel: %q", no)
		}
	}
	return p
}

// has and lacks look at the markup.
func (p *screen) has(parts ...string) *screen {
	p.b.t.Helper()
	for _, want := range parts {
		if !strings.Contains(html.UnescapeString(p.html), want) {
			p.b.t.Errorf("Im Quelltext fehlt %q", want)
		}
	}
	return p
}

func (p *screen) lacks(parts ...string) *screen {
	p.b.t.Helper()
	for _, no := range parts {
		if strings.Contains(html.UnescapeString(p.html), no) {
			p.b.t.Errorf("Im Quelltext steht %q", no)
		}
	}
	return p
}

func (p *screen) notice(kind, text string) *screen {
	p.b.t.Helper()
	for _, d := range p.dispatched("notice") {
		if d["kind"] == kind && (text == "" || d["text"] == text) {
			return p
		}
	}
	p.b.t.Errorf("Meldung %q fehlt: %v", text, p.effects["dispatches"])
	return p
}

func (p *screen) dispatched(name string) (out []step) {
	list, _ := p.effects["dispatches"].([]any)
	for _, d := range list {
		if d := d.(step); d["name"] == name {
			params, _ := d["params"].(step)
			out = append(out, params)
		}
	}
	return out
}

func (p *screen) goes(to string) *screen {
	p.b.t.Helper()
	if p.effects["redirect"] != to {
		p.b.t.Errorf("Weiterleitung nach %v statt %s: %s", p.effects["redirect"], to, visible(p.html))
	}
	return p
}

// forgets checks that a secret is nowhere in the page.
func (p *screen) forgets(secret string) *screen {
	p.b.t.Helper()
	if strings.Contains(p.html+p.snapshot, secret) {
		p.b.t.Errorf("das Geheimnis %q steht in der Seite", secret)
	}
	return p
}

var (
	tags = regexp.MustCompile(`<[^>]*>`)
	gaps = regexp.MustCompile(`\s+`)
)

func visible(page string) string {
	return gaps.ReplaceAllString(html.UnescapeString(tags.ReplaceAllString(page, " ")), " ")
}
