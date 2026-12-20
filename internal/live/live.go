// Package live is the server side of Core's interactive pages. The browser side is the script of
// Livewire 4 (MIT), unchanged: this package speaks its protocol, so wire:model, wire:click, wire:poll
// and the rest work in the pages as they did in 1.x.
//
// A component is a Go struct. Its fields with a `live` tag travel to the browser as a signed
// snapshot and come back with the next request; the server keeps nothing in between. Only the
// methods listed in Options.Actions can be called from the browser.
package live

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/url"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/a-h/templ"
)

// Limits of one request. A page has far fewer components, a form far less data.
const (
	maxBody       = 8 << 20
	maxComponents = 50
	maxCalls      = 50
)

// Component is a page or a part of a page.
type Component interface {
	Render(c *Ctx) (templ.Component, error)
}

// Mounter prepares a component when its page opens, not on later requests.
type Mounter interface{ Mount(c *Ctx) error }

// Updater hears of a changed field ("search", "form.name"), after all changes of the request are in.
type Updater interface {
	Updated(c *Ctx, path string) error
}

// Placeholder is what stands on the page until a deferred component has loaded.
type Placeholder interface {
	Placeholder(c *Ctx) templ.Component
}

// Params are the values a page gives a component; they go into the fields with the same name.
type Params map[string]any

// Options of a component of type P.
type Options[P Component] struct {
	Actions   map[string]func(P, *Ctx, Args) error // callable from the browser
	Listeners map[string]string                    // event → action or "$refresh"
	Defer     bool                                 // show the placeholder first, load right after
	Lazy      bool                                 // load once it scrolls into view
}

type definition struct {
	name      string
	create    func() Component
	fields    []field
	actions   map[string]func(Component, *Ctx, Args) error
	listeners map[string]string
	deferred  bool
	lazy      bool
}

// Engine knows the components and signs their snapshots.
type Engine struct {
	key    []byte
	defs   map[string]*definition
	Prefix string // path of the endpoints, e.g. "/livewire-1a2b3c4d"

	// CheckToken compares the CSRF token of the request with the session's.
	CheckToken func(r *http.Request, token string) bool
}

// New creates an engine. The key signs the snapshots.
func New(key []byte) *Engine {
	sum := sha256.Sum256(append([]byte("endpoint"), key...))
	return &Engine{key: key, defs: map[string]*definition{}, Prefix: "/livewire-" + hex.EncodeToString(sum[:4])}
}

// Register makes a component known under name. create returns a new one with its services set.
func Register[P Component](e *Engine, name string, create func() P, o Options[P]) {
	if _, dup := e.defs[name]; dup {
		panic("live: " + name + " is registered twice")
	}
	t := reflect.TypeFor[P]()
	if t.Kind() != reflect.Pointer || t.Elem().Kind() != reflect.Struct {
		panic("live: " + name + " must be a pointer to a struct")
	}
	d := &definition{
		name: name, create: func() Component { return create() }, fields: fieldsOf(t.Elem()),
		actions: map[string]func(Component, *Ctx, Args) error{}, listeners: o.Listeners, deferred: o.Defer, lazy: o.Lazy,
	}
	for method, fn := range o.Actions {
		// in the browser both are $wire.name, and the field wins: a click would call a text
		if slices.ContainsFunc(d.fields, func(f field) bool { return f.name == method }) {
			panic("live: " + name + " has a field and an action named " + method)
		}
		d.actions[method] = func(c Component, ctx *Ctx, a Args) error { return fn(c.(P), ctx, a) }
	}
	for event, method := range o.Listeners {
		if _, ok := d.actions[method]; !ok && method != "$refresh" {
			panic(fmt.Sprintf("live: %s listens to %s with the unknown action %s", name, event, method))
		}
	}
	e.defs[name] = d
}

// Actions are the names of the components with what the browser can call on them.
func (e *Engine) Actions() map[string][]string {
	out := map[string][]string{}
	for name, d := range e.defs {
		out[name] = slices.Sorted(maps.Keys(d.actions))
	}
	return out
}

// ---- errors of fields --------------------------------------------------------------------------

// Errors are messages per field.
type Errors map[string][]string

func (e Errors) Has(field string) bool { return len(e[field]) > 0 }

func (e Errors) First(field string) string {
	if m := e[field]; len(m) > 0 {
		return m[0]
	}
	return ""
}

func (e Errors) Add(field, message string) { e[field] = append(e[field], message) }

type contextKey int

const (
	errorsKey contextKey = iota
	componentKey
)

// WithErrors hands errors to the form fields of a page without a component (sign-in, setup).
func WithErrors(ctx context.Context, e Errors) context.Context {
	return context.WithValue(ctx, errorsKey, e)
}

// ErrorsFrom returns the errors of the component or page being rendered.
func ErrorsFrom(ctx context.Context) Errors {
	if c := From(ctx); c != nil {
		return c.Errors
	}
	e, _ := ctx.Value(errorsKey).(Errors)
	return e
}

// From returns the component context while a component renders, else nil.
func From(ctx context.Context) *Ctx {
	c, _ := ctx.Value(componentKey).(*Ctx)
	return c
}

// ---- context of a component --------------------------------------------------------------------

type child struct{ tag, id string }

// Ctx is one component during one request.
type Ctx struct {
	context.Context
	Request *http.Request
	Errors  Errors

	engine     *Engine
	def        *definition
	comp       Component
	id         string
	mounting   bool
	loading    bool // a deferred component loads now
	lazyState  *bool
	effects    map[string]any
	dispatches []any
	result     any
	skip       bool
	children   map[string]child
	previous   map[string]child
}

func (c *Ctx) ID() string   { return c.id }
func (c *Ctx) Name() string { return c.def.name }

// Dispatch sends an event to the browser and to the components listening to it.
func (c *Ctx) Dispatch(event string, params map[string]any) {
	if params == nil {
		params = map[string]any{}
	}
	c.dispatches = append(c.dispatches, map[string]any{"name": event, "params": params})
}

// Notice shows a toast: kind is "success" or "error".
func (c *Ctx) Notice(kind, text string) {
	c.Dispatch("notice", map[string]any{"kind": kind, "text": text})
}

// Redirect leads the browser to another page; navigate swaps it without a full reload.
func (c *Ctx) Redirect(to string, navigate bool) {
	c.effects["redirect"] = to
	if navigate {
		c.effects["redirectUsingNavigate"] = true
	}
	c.skip = true
}

// Download hands the browser a file.
func (c *Ctx) Download(name, contentType string, content []byte) {
	c.effects["download"] = map[string]any{
		"name": name, "contentType": contentType, "content": base64.StdEncoding.EncodeToString(content),
	}
}

// Return is the value $wire.action() resolves to.
func (c *Ctx) Return(v any) { c.result = v }

// SkipRender leaves the page as it is.
func (c *Ctx) SkipRender() { c.skip = true }

// ClearErrors removes the errors of the named fields, or all.
func (c *Ctx) ClearErrors(fields ...string) {
	if len(fields) == 0 {
		clear(c.Errors)
	}
	for _, f := range fields {
		delete(c.Errors, f)
	}
}

// Child places a component inside this one. The key must be unique among its children: with the same
// key the child keeps its state when this component renders again.
func (c *Ctx) Child(name, key string, p Params) templ.Component {
	return templ.ComponentFunc(func(ctx context.Context, w io.Writer) error {
		if prev, ok := c.previous[key]; ok {
			c.children[key] = prev
			_, err := fmt.Fprintf(w, `<%s wire:id="%s" wire:name="%s" wire:key="%s"></%[1]s>`,
				prev.tag, prev.id, templ.EscapeString(name), templ.EscapeString(key))
			return err
		}
		html, id, err := c.engine.mount(c.Request, name, key, p)
		if err != nil {
			return err
		}
		c.children[key] = child{tag: rootTag(html), id: id}
		_, err = io.WriteString(w, html)
		return err
	})
}

// ---- arguments of a call -----------------------------------------------------------------------

// Args are the arguments of an action, as the browser sent them: check them like any input.
type Args []any

func (a Args) at(i int) any {
	if i < len(a) {
		return a[i]
	}
	return nil
}

// String returns argument i, "" when it is missing or no single value.
func (a Args) String(i int) string {
	v, err := coerce(a.at(i), reflect.TypeFor[string]())
	if err != nil {
		return ""
	}
	return v.String()
}

// Int returns argument i, 0 when it is missing or no whole number.
func (a Args) Int(i int) int64 {
	v, err := coerce(a.at(i), reflect.TypeFor[int64]())
	if err != nil {
		return 0
	}
	return v.Int()
}

func (a Args) Bool(i int) bool {
	v, err := coerce(a.at(i), reflect.TypeFor[bool]())
	return err == nil && v.Bool()
}

// Into reads argument i into dst (a pointer).
func (a Args) Into(i int, dst any) error {
	target := reflect.ValueOf(dst).Elem()
	v, err := coerce(a.at(i), target.Type())
	if err == nil {
		target.Set(v)
	}
	return err
}

// ---- mounting ----------------------------------------------------------------------------------

// RedirectError leads to another page instead of showing the component; Mount may return it.
type RedirectError struct{ To string }

func (e RedirectError) Error() string { return "Weiterleitung nach " + e.To }

// Page is a component as the content of a page. It is rendered at once, so an error can still become
// an error page.
func (e *Engine) Page(r *http.Request, name string, p Params) (templ.Component, error) {
	html, _, err := e.mount(r, name, "", p)
	if err != nil {
		return nil, err
	}
	return templ.Raw(html), nil
}

func newID() string {
	b := make([]byte, 10)
	rand.Read(b) // never fails
	return hex.EncodeToString(b)
}

func (e *Engine) newCtx(r *http.Request, d *definition, id string) *Ctx {
	c := &Ctx{
		Request: r, Errors: Errors{}, engine: e, def: d, comp: d.create(), id: id,
		effects: map[string]any{}, children: map[string]child{}, previous: map[string]child{},
	}
	c.Context = context.WithValue(r.Context(), componentKey, c)
	return c
}

func (e *Engine) mount(r *http.Request, name, key string, p Params) (html, id string, err error) {
	d := e.defs[name]
	if d == nil {
		return "", "", fmt.Errorf("live: unknown component %q", name)
	}
	c := e.newCtx(r, d, newID())
	c.mounting = true
	if err := c.setParams(p); err != nil {
		return "", "", err
	}
	if err := c.fromURL(); err != nil {
		return "", "", err
	}

	if d.deferred || d.lazy {
		loaded := false
		c.lazyState = &loaded
		var placeholder templ.Component = templ.Raw("<div></div>")
		if pl, ok := c.comp.(Placeholder); ok {
			placeholder = pl.Placeholder(c)
		}
		if html, err = c.html(placeholder); err != nil {
			return "", "", err
		}
		// the parameters need no extra trip: they are in the signed snapshot already
		trigger := "x-init"
		if d.lazy {
			trigger = "x-intersect"
		}
		html = insertAttrs(html, trigger, "$wire.__lazyLoad('')")
	} else {
		if m, ok := c.comp.(Mounter); ok {
			if err := m.Mount(c); err != nil {
				return "", "", err
			}
		}
		if to, ok := c.effects["redirect"].(string); ok {
			return "", "", RedirectError{To: to}
		}
		if html, err = c.render(); err != nil {
			return "", "", err
		}
	}

	snapshot, err := c.snapshot()
	if err != nil {
		return "", "", err
	}
	effects, err := encode(c.finalEffects())
	if err != nil {
		return "", "", err
	}
	attrs := []string{"wire:snapshot", string(snapshot), "wire:effects", string(effects)}
	if key != "" {
		attrs = append(attrs, "wire:key", key)
	}
	return insertAttrs(html, attrs...), c.id, nil
}

func (c *Ctx) value() reflect.Value { return reflect.ValueOf(c.comp).Elem() }

func (c *Ctx) setParams(p Params) error {
	for name, v := range p {
		i := slices.IndexFunc(c.def.fields, func(f field) bool { return f.name == name })
		if i < 0 {
			return fmt.Errorf("live: %s has no field %q", c.def.name, name)
		}
		target := c.value().FieldByIndex(c.def.fields[i].index)
		rv := reflect.ValueOf(v)
		if !rv.IsValid() || !rv.Type().AssignableTo(target.Type()) {
			return fmt.Errorf("live: %s.%s: %T does not fit %s", c.def.name, name, v, target.Type())
		}
		target.Set(rv)
	}
	return nil
}

// fromURL takes the fields with a url tag from the address. What does not fit keeps its default.
func (c *Ctx) fromURL() error {
	query := c.Request.URL.Query()
	if c.Request.Header.Get("X-Livewire") != "" { // a child mounted by a later request
		ref, err := url.Parse(c.Request.Referer())
		if err != nil {
			return nil
		}
		query = ref.Query()
	}
	for _, f := range c.def.fields {
		if f.url == "" {
			continue
		}
		target := c.value().FieldByIndex(f.index)
		var v any
		if target.Kind() == reflect.Slice {
			// "tags[0]=a&tags[1]=b", as the browser script writes lists
			var list []any
			for i := 0; i < 500 && query.Has(f.url+"["+strconv.Itoa(i)+"]"); i++ {
				list = append(list, query.Get(f.url+"["+strconv.Itoa(i)+"]"))
			}
			if list == nil {
				continue
			}
			v = list
		} else if query.Has(f.url) {
			v = query.Get(f.url)
		} else {
			continue
		}
		if value, err := coerce(v, target.Type()); err == nil {
			target.Set(value)
		}
	}
	return nil
}

// ---- rendering ---------------------------------------------------------------------------------

func (c *Ctx) render() (string, error) {
	view, err := c.comp.Render(c)
	if err != nil {
		return "", err
	}
	return c.html(view)
}

func (c *Ctx) html(view templ.Component) (string, error) {
	var b strings.Builder
	if err := view.Render(c.Context, &b); err != nil {
		return "", err
	}
	html := b.String()
	if rootTag(html) == "" {
		return "", fmt.Errorf("live: %s renders no element", c.def.name)
	}
	return insertAttrs(html, "wire:id", c.id, "wire:name", c.def.name), nil
}

var firstTag = regexp.MustCompile(`^(?:\s|<!--[\s\S]*?-->)*<([a-zA-Z][a-zA-Z0-9-]*)`)

func rootTag(html string) string {
	if m := firstTag.FindStringSubmatch(html); m != nil {
		return m[1]
	}
	return ""
}

func insertAttrs(html string, pairs ...string) string {
	end := firstTag.FindStringIndex(html)[1]
	var b strings.Builder
	b.WriteString(html[:end])
	for i := 0; i < len(pairs); i += 2 {
		fmt.Fprintf(&b, ` %s="%s"`, pairs[i], templ.EscapeString(pairs[i+1]))
	}
	b.WriteString(html[end:])
	return b.String()
}

func (c *Ctx) finalEffects() map[string]any {
	if (c.mounting && c.lazyState == nil || c.loading) && len(c.def.listeners) > 0 {
		events := make([]string, 0, len(c.def.listeners))
		for event := range c.def.listeners {
			events = append(events, event)
		}
		slices.Sort(events)
		c.effects["listeners"] = events
	}
	if c.mounting {
		urls := map[string]any{}
		for _, f := range c.def.fields {
			if f.url == "" {
				continue
			}
			use := "replace"
			if f.push {
				use = "push"
			}
			var except any
			if f.hasElse {
				except = f.except
			}
			urls[f.name] = map[string]any{"as": f.url, "use": use, "alwaysShow": false, "except": except}
		}
		if len(urls) > 0 {
			c.effects["url"] = urls
		}
	}
	if len(c.dispatches) > 0 {
		c.effects["dispatches"] = c.dispatches
	}
	return c.effects
}

// ---- snapshots ---------------------------------------------------------------------------------

type memo struct {
	ID           string              `json:"id"`
	Name         string              `json:"name"`
	Children     map[string][]string `json:"children"`
	Errors       map[string][]string `json:"errors"`
	LazyLoaded   *bool               `json:"lazyLoaded,omitempty"`
	LazyIsolated *bool               `json:"lazyIsolated,omitempty"`
}

func (c *Ctx) snapshot() ([]byte, error) {
	data := map[string]any{}
	for _, f := range c.def.fields {
		v, err := generic(c.value().FieldByIndex(f.index))
		if err != nil {
			return nil, fmt.Errorf("live: %s.%s: %w", c.def.name, f.name, err)
		}
		data[f.name] = wrap(v)
	}
	if c.skip {
		for key, ch := range c.previous {
			if _, ok := c.children[key]; !ok {
				c.children[key] = ch
			}
		}
	}
	m := memo{ID: c.id, Name: c.def.name, Children: map[string][]string{}, Errors: map[string][]string{}}
	for key, ch := range c.children {
		m.Children[key] = []string{ch.tag, ch.id}
	}
	for name, messages := range c.Errors {
		m.Errors[name] = messages
	}
	if c.lazyState != nil {
		isolated := true
		m.LazyLoaded, m.LazyIsolated = c.lazyState, &isolated
	}
	raw, err := encode(map[string]any{"data": data, "memo": m})
	if err != nil {
		return nil, err
	}
	var all map[string]any
	if err := decode(raw, &all); err != nil {
		return nil, err
	}
	sum, err := c.engine.checksum(all)
	if err != nil {
		return nil, err
	}
	all["checksum"] = sum
	return encode(all)
}

// checksum signs everything but the list of children, which the browser script may change. It is
// made from our own encoding, because the script writes the snapshot anew.
func (e *Engine) checksum(snapshot map[string]any) (string, error) {
	signed := map[string]any{"data": snapshot["data"]}
	if m, ok := snapshot["memo"].(map[string]any); ok {
		without := map[string]any{}
		for k, v := range m {
			if k != "children" {
				without[k] = v
			}
		}
		signed["memo"] = without
	}
	raw, err := encode(signed)
	if err != nil {
		return "", err
	}
	mac := hmac.New(sha256.New, e.key)
	mac.Write(raw)
	return hex.EncodeToString(mac.Sum(nil)), nil
}

// ---- requests ----------------------------------------------------------------------------------

type call struct {
	Method string `json:"method"`
	Params []any  `json:"params"`
}

type update struct {
	Snapshot string         `json:"snapshot"`
	Updates  map[string]any `json:"-"`
	Calls    []call         `json:"calls"`
}

type statusError struct {
	code int
	text string
}

func (e statusError) Error() string { return e.text }

func refuse(code int, format string, args ...any) error {
	return statusError{code: code, text: fmt.Sprintf(format, args...)}
}

// ServeHTTP answers POST <Prefix>/update.
func (e *Engine) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	components, err := e.handle(w, r)
	if err != nil {
		code := http.StatusInternalServerError
		var status statusError
		if errors.As(err, &status) {
			code = status.code
		}
		if code >= 500 {
			slog.Error("Seite: Anfrage fehlgeschlagen", "err", err)
		} else {
			slog.Debug("Seite: Anfrage abgelehnt", "err", err)
		}
		http.Error(w, http.StatusText(code), code)
		return
	}
	body, err := encode(map[string]any{"components": components, "assets": map[string]any{}})
	if err != nil {
		slog.Error("Seite: Antwort nicht darstellbar", "err", err)
		http.Error(w, http.StatusText(500), 500)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.Write(body)
}

func (e *Engine) handle(w http.ResponseWriter, r *http.Request) ([]any, error) {
	if r.Header.Get("X-Livewire") == "" || !strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") {
		return nil, refuse(http.StatusNotFound, "keine Anfrage der Seite")
	}
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBody))
	if err != nil {
		return nil, refuse(http.StatusRequestEntityTooLarge, "Anfrage zu groß")
	}
	var body struct {
		Token      string `json:"_token"`
		Components []struct {
			Snapshot string          `json:"snapshot"`
			Updates  json.RawMessage `json:"updates"`
			Calls    []call          `json:"calls"`
		} `json:"components"`
	}
	if decode(raw, &body) != nil || len(body.Components) == 0 || len(body.Components) > maxComponents {
		return nil, refuse(http.StatusNotFound, "unlesbare Anfrage")
	}
	if e.CheckToken == nil || !e.CheckToken(r, body.Token) {
		return nil, refuse(419, "Sitzung abgelaufen") // the script offers to reload the page
	}
	out := make([]any, 0, len(body.Components))
	for _, p := range body.Components {
		u := update{Snapshot: p.Snapshot, Updates: map[string]any{}, Calls: p.Calls}
		// no changes arrive as [] or {}
		if len(p.Updates) > 0 && p.Updates[0] == '{' {
			if err := decode(p.Updates, &u.Updates); err != nil {
				return nil, refuse(http.StatusNotFound, "unlesbare Änderungen")
			}
		}
		if len(u.Calls) > maxCalls {
			return nil, refuse(http.StatusNotFound, "zu viele Aufrufe")
		}
		answer, err := e.update(r, u)
		if err != nil {
			return nil, err
		}
		out = append(out, answer)
	}
	return out, nil
}

func (e *Engine) restore(r *http.Request, encoded string) (*Ctx, error) {
	var snapshot map[string]any
	if decode([]byte(encoded), &snapshot) != nil {
		return nil, refuse(http.StatusNotFound, "unlesbarer Zustand")
	}
	sum, err := e.checksum(snapshot)
	given, _ := snapshot["checksum"].(string)
	if err != nil || !hmac.Equal([]byte(sum), []byte(given)) {
		return nil, refuse(http.StatusForbidden, "der Zustand wurde verändert")
	}
	raw, err := encode(snapshot["memo"])
	if err != nil {
		return nil, err
	}
	var m memo
	if json.Unmarshal(raw, &m) != nil {
		return nil, refuse(http.StatusNotFound, "unlesbarer Zustand")
	}
	d := e.defs[m.Name]
	if d == nil {
		return nil, refuse(419, "diese Seite gibt es in dieser Version nicht mehr") // an update of Core
	}
	c := e.newCtx(r, d, m.ID)
	c.lazyState = m.LazyLoaded
	for key, ch := range m.Children {
		// not signed, and they are written into the page
		if len(ch) == 2 && validTag.MatchString(ch[0]) && validID.MatchString(ch[1]) {
			c.previous[key] = child{tag: ch[0], id: ch[1]}
		}
	}
	for name, messages := range m.Errors {
		c.Errors[name] = messages
	}
	data, _ := snapshot["data"].(map[string]any)
	for _, f := range d.fields {
		v, ok := data[f.name]
		if !ok {
			return nil, refuse(419, "der Zustand stammt aus einer anderen Version")
		}
		target := c.value().FieldByIndex(f.index)
		value, err := coerce(unwrap(v), target.Type())
		if err != nil {
			return nil, refuse(419, "der Zustand stammt aus einer anderen Version")
		}
		target.Set(value)
	}
	return c, nil
}

var (
	validTag = regexp.MustCompile(`^[a-zA-Z][a-zA-Z0-9-]*$`)
	validID  = regexp.MustCompile(`^[a-zA-Z0-9-]+$`)
)

func (e *Engine) update(r *http.Request, u update) (any, error) {
	c, err := e.restore(r, u.Snapshot)
	if err != nil {
		return nil, err
	}
	if err := c.apply(u.Updates); err != nil {
		return nil, err
	}
	returns := make([]any, 0, len(u.Calls))
	for _, call := range u.Calls {
		c.result = nil
		if err := c.call(call.Method, call.Params); err != nil {
			return nil, err
		}
		returns = append(returns, c.result)
	}
	if len(returns) > 0 {
		c.effects["returns"] = returns
	}
	if !c.skip {
		html, err := c.render()
		if err != nil {
			return nil, err
		}
		c.effects["html"] = html
	}
	snapshot, err := c.snapshot()
	if err != nil {
		return nil, err
	}
	return map[string]any{"snapshot": string(snapshot), "effects": c.finalEffects()}, nil
}

func (c *Ctx) apply(updates map[string]any) error {
	if len(updates) == 0 {
		return nil
	}
	if c.lazyState != nil && !*c.lazyState {
		return refuse(http.StatusForbidden, "%s ist noch nicht geladen", c.def.name)
	}
	paths := make([]string, 0, len(updates))
	for path := range updates {
		paths = append(paths, path)
	}
	slices.Sort(paths) // a whole object before its parts
	for _, path := range paths {
		parts := strings.Split(path, ".")
		i := slices.IndexFunc(c.def.fields, func(f field) bool { return f.name == parts[0] })
		if i < 0 || c.def.fields[i].locked {
			return refuse(http.StatusForbidden, "%s.%s darf der Browser nicht ändern", c.def.name, path)
		}
		target := c.value().FieldByIndex(c.def.fields[i].index)
		current, err := generic(target)
		if err != nil {
			return err
		}
		changed, err := setPath(current, parts[1:], unwrap(updates[path]))
		if err != nil {
			return refuse(http.StatusUnprocessableEntity, "%s.%s: %v", c.def.name, path, err)
		}
		value, err := coerce(changed, target.Type())
		if err != nil {
			return refuse(http.StatusUnprocessableEntity, "%s.%s: %v", c.def.name, path, err)
		}
		target.Set(value)
	}
	if up, ok := c.comp.(Updater); ok {
		for _, path := range paths {
			if err := up.Updated(c, path); err != nil {
				return err
			}
		}
	}
	return nil
}

func (c *Ctx) call(method string, args Args) error {
	if c.lazyState != nil && !*c.lazyState && method != "__lazyLoad" {
		return refuse(http.StatusForbidden, "%s ist noch nicht geladen", c.def.name)
	}
	switch method {
	case "$refresh", "$commit", "$set", "$sync":
		return nil // the changes are in, rendering follows
	case "__lazyLoad":
		if c.lazyState == nil || *c.lazyState {
			return nil
		}
		loaded := true
		c.lazyState, c.loading = &loaded, true
		if m, ok := c.comp.(Mounter); ok {
			err := m.Mount(c)
			var to RedirectError
			if errors.As(err, &to) {
				c.Redirect(to.To, false)
				return nil
			}
			return err
		}
		return nil
	case "__dispatch":
		action, ok := c.def.listeners[args.String(0)]
		if !ok {
			return refuse(http.StatusNotFound, "%s hört nicht auf %q", c.def.name, args.String(0))
		}
		if action == "$refresh" {
			return nil
		}
		return c.def.actions[action](c.comp, c, Args{args.at(1)})
	}
	action, ok := c.def.actions[method]
	if !ok {
		return refuse(http.StatusNotFound, "%s kennt %q nicht", c.def.name, method)
	}
	return action(c.comp, c, args)
}

// Status sets the HTTP status an action or Mount answers with, e.g. 404 for a missing record.
func Status(code int, text string) error { return statusError{code: code, text: text} }

// StatusOf returns the HTTP status of an error, 500 without one.
func StatusOf(err error) int {
	var s statusError
	if errors.As(err, &s) {
		return s.code
	}
	return http.StatusInternalServerError
}
