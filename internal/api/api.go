// Package api is what PK95 Core calls: the app protocol under /core and the API for its pages under /api.
// The contract is docs/proxapps-api.md in the repository of PK95 Core.
package api

import (
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"pk95proxapps/internal/catalog"
	"pk95proxapps/internal/demo"
	"pk95proxapps/internal/doc"
	"pk95proxapps/internal/engine"
	"pk95proxapps/internal/store"
)

type API struct {
	*engine.Engine
}

func New(e *engine.Engine) *API { return &API{e} }

const (
	slow      = 25 * time.Second // calls that ask Proxmox
	live      = 10 * time.Second // the state of a container or a server
	maxBody   = 1 << 20
	perPage   = 50
	firstLogs = 5000
	nextLogs  = 2000
)

// M is an answer.
type M = map[string]any

// answer is a status and a body; nil = none.
type answer struct {
	status int
	body   any
}

type handler func(ctx context.Context, r *http.Request) (answer, error)

func ok(body any) (answer, error) { return answer{http.StatusOK, body}, nil }

// done answers with a status alone, unless something failed.
func done(status int, err error) (answer, error) { return answer{status: status}, err }

// Handler answers everything under /api/. Who may call it is up to the caller.
func (a *API) Handler() http.Handler {
	mux := http.NewServeMux()
	route := func(pattern string, limit time.Duration, h handler) {
		mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) { a.serve(w, r, limit, h) })
	}
	route("GET /api/summary", slow, a.summary)
	route("GET /api/steps", slow, a.steps)

	route("GET /api/apps", slow, a.apps)
	route("GET /api/apps/{id}", slow, a.app)
	mux.HandleFunc("GET /api/apps/{id}/icon", a.Icon)
	route("POST /api/apps/{id}/form", slow, a.form)
	route("GET /api/apps/{id}/form/lists", slow, a.lists)

	route("POST /api/deployments", slow, a.deploy)
	route("GET /api/deployments", slow, a.deployments)
	route("GET /api/deployments/{id}", slow, a.deployment)
	route("DELETE /api/deployments/{id}", slow, func(ctx context.Context, r *http.Request) (answer, error) {
		return done(http.StatusNoContent, a.DeleteEntry(ctx, number(r, "id")))
	})
	route("GET /api/deployments/{id}/logs", slow, a.logs)
	route("GET /api/deployments/{id}/status", live, a.status)
	mux.HandleFunc("GET /api/deployments/{id}/secrets", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		a.serve(w, r, slow, a.secrets)
	})
	route("POST /api/deployments/{id}/cancel", slow, func(ctx context.Context, r *http.Request) (answer, error) {
		now, err := a.Cancel(ctx, number(r, "id"))
		return answer{http.StatusOK, M{"cancelled": now}}, err
	})
	route("POST /api/deployments/{id}/action", slow, a.action)
	route("POST /api/deployments/{id}/remove", slow, func(ctx context.Context, r *http.Request) (answer, error) {
		return done(http.StatusAccepted, a.Remove(ctx, number(r, "id")))
	})
	route("POST /api/deployments/{id}/check", slow, func(ctx context.Context, r *http.Request) (answer, error) {
		return done(http.StatusAccepted, a.checkOne(ctx, number(r, "id")))
	})
	route("POST /api/deployments/{id}/update", slow, a.update)
	route("POST /api/deployments/{id}/rollback", slow, a.rollback)

	route("GET /api/updates", slow, a.updates)
	route("POST /api/updates/check", slow, func(ctx context.Context, _ *http.Request) (answer, error) {
		return done(http.StatusAccepted, a.Check(ctx, 0))
	})
	route("POST /api/updates", slow, func(ctx context.Context, _ *http.Request) (answer, error) {
		n, err := a.UpdateAll(ctx)
		return answer{http.StatusAccepted, M{"queued": n}}, err
	})

	route("GET /api/connections", slow, a.connections)
	route("POST /api/connections", slow, a.saveConnection)
	route("POST /api/connections/fingerprint", slow, a.fingerprint)
	route("GET /api/connections/{id}", slow, a.connection)
	route("PUT /api/connections/{id}", slow, a.saveConnection)
	route("DELETE /api/connections/{id}", slow, func(ctx context.Context, r *http.Request) (answer, error) {
		return done(http.StatusNoContent, a.DeleteConnection(ctx, number(r, "id")))
	})
	route("GET /api/connections/{id}/status", live, a.connectionStatus)

	route("GET /api/profiles", slow, a.profiles)
	route("POST /api/profiles", slow, a.saveProfile)
	route("POST /api/profiles/preview", slow, a.preview)
	route("GET /api/profiles/{id}", slow, a.profile)
	route("PUT /api/profiles/{id}", slow, a.saveProfile)
	route("DELETE /api/profiles/{id}", slow, func(ctx context.Context, r *http.Request) (answer, error) {
		return done(http.StatusNoContent, a.Store.DeleteProfile(ctx, number(r, "id")))
	})

	route("GET /api/settings", slow, a.settings)
	route("PUT /api/settings", slow, a.saveSettings)
	route("GET /api/deployer-key", slow, a.deployerKey)
	route("POST /api/deployer-key", slow, func(ctx context.Context, r *http.Request) (answer, error) {
		if err := a.Key.Regenerate(); err != nil {
			return answer{}, err
		}
		return a.deployerKey(ctx, r)
	})
	mux.HandleFunc("/api/", func(w http.ResponseWriter, _ *http.Request) { refuse(w, http.StatusNotFound, "Nicht gefunden") })
	if a.Config.Demo {
		return readOnly(mux)
	}
	return mux
}

// computes are the calls that only answer although they are no GET.
var computes = []string{"POST /api/apps/{id}/form", "POST /api/profiles/preview"}

// readOnly is the API of the demo: whatever could change something is refused, also what comes later.
func readOnly(mux *http.ServeMux) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, pattern := mux.Handler(r)
		if r.Method == http.MethodGet || r.Method == http.MethodHead || slices.Contains(computes, pattern) {
			mux.ServeHTTP(w, r)
			return
		}
		refuse(w, http.StatusForbidden, demo.Message)
	})
}

// Core answers PK95 Core: /core/* and, with the service token, /api/*. Outside of Core mode nothing of it
// exists.
func (a *API) Core() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /core/health", func(w http.ResponseWriter, r *http.Request) {
		if !a.Config.Core {
			refuse(w, http.StatusNotFound, "Nicht gefunden")
			return
		}
		if err := a.Store.DB.PingContext(r.Context()); err != nil {
			a.Log.Error("Datenbank nicht erreichbar", "error", err)
			refuse(w, http.StatusInternalServerError, "Datenbank nicht erreichbar")
			return
		}
		reply(w, http.StatusOK, M{"ok": true})
	})
	mux.Handle("GET /core/manifest", a.token(func(w http.ResponseWriter, _ *http.Request) { reply(w, http.StatusOK, a.manifest()) }))
	// before PK95 Core backs up the volume: write the WAL into the database file
	mux.Handle("POST /core/backup/prepare", a.token(func(w http.ResponseWriter, r *http.Request) {
		if _, err := a.Store.DB.ExecContext(r.Context(), `PRAGMA wal_checkpoint(TRUNCATE)`); err != nil {
			a.Log.Error("Backup nicht vorbereitet", "error", err)
			refuse(w, http.StatusInternalServerError, "Die Datenbank lässt sich gerade nicht sichern.")
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	mux.Handle("/api/", a.token(a.Handler().ServeHTTP))
	mux.HandleFunc("/core/", func(w http.ResponseWriter, _ *http.Request) { refuse(w, http.StatusNotFound, "Nicht gefunden") })
	return mux
}

// token lets only PK95 Core through.
func (a *API) token(next http.HandlerFunc) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !a.Config.Core {
			refuse(w, http.StatusNotFound, "Diese Instanz läuft nicht unter PK95 Core")
			return
		}
		sent, bearer := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		if !bearer || a.Config.CoreToken == "" || subtle.ConstantTimeCompare([]byte(sent), []byte(a.Config.CoreToken)) != 1 {
			refuse(w, http.StatusUnauthorized, "Ungültiger Service-Token")
			return
		}
		next(w, r)
	})
}

func (a *API) manifest() M {
	item := func(key, label, icon string) M { return M{"key": key, "label": label, "icon": icon} }
	return M{"id": "proxapps", "name": "PK95 ProxApps", "version": a.Config.Version, "protocol": 1, "icon": "server",
		"menu": []M{item("dashboard", "Start", "home"), item("apps", "App-Katalog", "apps"), item("deployments", "Deployments", "rocket"),
			item("updates", "Updates", "refresh"), item("connections", "Proxmox-Verbindungen", "server"), item("settings", "Einstellungen", "cog")},
		"capabilities": []string{"events", "backup"},
		"events": []string{"deployment.succeeded", "deployment.failed", "deployment.cancelled", "deployment.removed", "update.succeeded",
			"update.failed"},
	}
}

// ---- answers and errors ----------------------------------------------------------------------

func reply(w http.ResponseWriter, status int, body any) {
	if body == nil {
		w.WriteHeader(status)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(body) // the caller is gone
}

func refuse(w http.ResponseWriter, status int, text string) { reply(w, status, M{"error": text}) }

// badRequest is a body nobody can read.
type badRequest struct{ text string }

func (e badRequest) Error() string { return e.text }

func (a *API) serve(w http.ResponseWriter, r *http.Request, limit time.Duration, h handler) {
	ctx, cancel := context.WithTimeout(r.Context(), limit)
	defer cancel()
	if r.Body != nil {
		r.Body = http.MaxBytesReader(w, r.Body, maxBody)
	}
	out, err := h(ctx, r)
	if err == nil {
		reply(w, out.status, out.body)
		return
	}
	var (
		bad     badRequest
		wrong   *engine.Invalid
		busy    *engine.Conflict
		changed *engine.CertificateChanged
		up      *engine.Upstream
	)
	fields := func(f map[string]string) map[string]string {
		if f == nil {
			return map[string]string{}
		}
		return f
	}
	switch err = engine.FromProxmox(err); {
	case errors.As(err, &bad):
		refuse(w, http.StatusBadRequest, bad.text)
	case errors.As(err, &wrong):
		reply(w, http.StatusUnprocessableEntity, M{"error": wrong.Message, "fields": fields(wrong.Fields)})
	case errors.As(err, &changed):
		reply(w, http.StatusConflict, M{"error": changed.Error(), "fields": M{"fingerprint": changed.Error()}, "fetched": changed.Fetched})
	case errors.As(err, &busy):
		refuse(w, http.StatusConflict, busy.Message)
	case errors.Is(err, store.ErrNotFound), errors.Is(err, fs.ErrNotExist):
		refuse(w, http.StatusNotFound, "Nicht gefunden")
	case errors.As(err, &up):
		reply(w, http.StatusBadGateway, M{"error": up.Message, "fields": fields(up.Fields)})
	case r.Context().Err() != nil: // nobody is waiting any more
	default:
		a.Log.Error("Anfrage fehlgeschlagen", "method", r.Method, "path", r.URL.Path, "error", err)
		refuse(w, http.StatusInternalServerError, "Interner Fehler")
	}
}

// body reads the JSON object of a request. The text of the error never repeats what was sent.
func body(r *http.Request) (doc.Doc, error) {
	raw, err := io.ReadAll(r.Body)
	if err != nil {
		return nil, badRequest{"Die Anfrage ist zu groß oder unvollständig."}
	}
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 {
		return doc.Doc{}, nil
	}
	d, err := doc.Parse(raw)
	if err != nil || raw[0] != '{' {
		return nil, badRequest{"Die Anfrage ist kein gültiges JSON-Objekt."}
	}
	return d, nil
}

// number is a number in the path, 0 (which no record has) for anything else.
func number(r *http.Request, name string) int64 {
	n, _ := strconv.ParseInt(r.PathValue(name), 10, 64)
	return n
}

// millis writes a time, null when there is none.
func millis(t store.Time) any {
	if t.IsZero() {
		return nil
	}
	return t.UnixMilli()
}

// ---- overview and catalog --------------------------------------------------------------------

func (a *API) summary(ctx context.Context, _ *http.Request) (answer, error) {
	states, err := a.Store.CountByState(ctx)
	if err != nil {
		return answer{}, err
	}
	counts := map[string]int{store.Queued: 0, store.Running: 0, store.Removing: 0, store.Success: 0, store.Failed: 0, store.Cancelled: 0, store.Removed: 0}
	maps.Copy(counts, states)
	connections, err := a.Store.Connections(ctx)
	if err != nil {
		return answer{}, err
	}
	profiles, err := a.Store.Profiles(ctx)
	if err != nil {
		return answer{}, err
	}
	managed, err := a.Store.ManagedDeployments(ctx)
	if err != nil {
		return answer{}, err
	}
	return ok(M{"deployments": counts, "connections": len(connections), "profiles": len(profiles), "apps": len(a.Catalog.All()),
		"updates": pending(managed)})
}

func pending(list []*store.Deployment) int {
	n := 0
	for _, d := range list {
		if engine.HasUpdates(d) {
			n++
		}
	}
	return n
}

func (a *API) steps(context.Context, *http.Request) (answer, error) {
	return ok(M{"deploy": engine.DeploySteps, "remove": engine.RemoveSteps, "update": engine.UpdateSteps})
}

func (a *API) apps(ctx context.Context, _ *http.Request) (answer, error) {
	counts, err := a.Store.CountByApp(ctx)
	if err != nil {
		return answer{}, err
	}
	list := []M{}
	for _, p := range a.Catalog.All() {
		list = append(list, appOut(p, counts[p.ID]))
	}
	problems := a.Catalog.Problems()
	if problems == nil {
		problems = []catalog.Problem{}
	}
	return ok(M{"apps": list, "errors": problems})
}

func appOut(p *catalog.App, deployed int) M {
	return M{"id": p.ID, "name": p.Name, "summary": p.Summary, "category": p.Category, "version": p.Version, "website": p.Website,
		"tags": p.Tags, "has_icon": p.Icon != "", "resources": p.Resources, "deployed": deployed, "template": p.Template}
}

// product finds the app of a request.
func (a *API) product(r *http.Request) (*catalog.App, error) {
	if p := a.Catalog.Get(r.PathValue("id")); p != nil {
		return p, nil
	}
	return nil, store.ErrNotFound
}

func (a *API) app(ctx context.Context, r *http.Request) (answer, error) {
	p, err := a.product(r)
	if err != nil {
		return answer{}, err
	}
	counts, err := a.Store.CountByApp(ctx)
	if err != nil {
		return answer{}, err
	}
	out := appOut(p, counts[p.ID])
	params := []M{}
	for _, x := range p.Params {
		params = append(params, M{"key": x.Key, "label": x.Label, "type": x.Type, "required": x.Required, "help": x.Help, "generate": x.Generate,
			"min_length": x.MinLength, "pattern": x.Pattern, "min": x.Min, "max": x.Max, "options": append([]catalog.Option{}, x.Options...)})
	}
	maps.Copy(out, M{"description": p.Description, "source": p.Source, "hostname": p.Hostname, "has_app_update": p.UpdateScript != "",
		"proxy": len(p.Proxy) > 0, "parameters": params})
	return ok(out)
}

// Icon is the picture of an app; the own interface shows it as well.
func (a *API) Icon(w http.ResponseWriter, r *http.Request) {
	raw, kind, err := a.Catalog.IconFile(r.PathValue("id"))
	if err != nil {
		refuse(w, http.StatusNotFound, "Kein Icon")
		return
	}
	h := w.Header()
	h.Set("Content-Type", kind)
	h.Set("Cache-Control", "public, max-age=3600")
	h.Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; sandbox") // an SVG must not run scripts
	h.Set("X-Content-Type-Options", "nosniff")
	_, _ = w.Write(raw)
}

// ---- deploy form -----------------------------------------------------------------------------

func (a *API) form(ctx context.Context, r *http.Request) (answer, error) {
	p, err := a.product(r)
	if err != nil {
		return answer{}, err
	}
	in, err := body(r)
	if err != nil {
		return answer{}, err
	}
	var f *engine.Assistant
	if in["values"] == nil {
		f, err = a.NewForm(ctx, p, int64(in.Int("from")))
	} else {
		form := engine.ReadForm(p, in.Sub("values").With(doc.Doc{"root_password": nil}))
		if action := in.Str("action"); action != "" {
			f, err = a.FormAction(ctx, p, form, action)
		} else {
			f, err = a.Changed(ctx, p, form, in.Str("changed"))
		}
	}
	if err != nil {
		return answer{}, err
	}
	out := M{"values": f.Form.Values(p), "checks": M{"vmid": f.VMID, "ip": f.IP}, "fields": f.Fields, "problem": f.Problem, "vmid_pattern": nil}
	if f.Pattern != "" {
		out["vmid_pattern"] = f.Pattern
	}
	if f.ClonedFrom != 0 {
		out["cloned_from"] = f.ClonedFrom
	}
	if f.Nodes != nil {
		out["nodes"] = f.Nodes
	}
	if f.Options != nil {
		out["options"] = f.Options
	}
	return ok(out)
}

func (a *API) lists(ctx context.Context, r *http.Request) (answer, error) {
	p, err := a.product(r)
	if err != nil {
		return answer{}, err
	}
	connections, err := a.Store.Connections(ctx)
	if err != nil {
		return answer{}, err
	}
	profiles, err := a.profileList(ctx)
	if err != nil {
		return answer{}, err
	}
	list := []M{}
	for _, c := range connections {
		list = append(list, M{"id": c.ID, "name": c.Name, "url": c.URL})
	}
	return ok(M{"connections": list, "profiles": profiles, "public_key": a.publicKey(), "ports": p.Ports})
}

func (a *API) deploy(ctx context.Context, r *http.Request) (answer, error) {
	in, err := body(r)
	if err != nil {
		return answer{}, err
	}
	p := a.Catalog.Get(in.Str("app_id"))
	if p == nil {
		return answer{}, store.ErrNotFound
	}
	id, err := a.Deploy(ctx, p, engine.ReadForm(p, in.Sub("values")))
	return answer{http.StatusCreated, M{"id": id}}, err
}

// ---- connections, profiles, settings ---------------------------------------------------------

func connectionOut(c *store.Connection) M {
	return M{"id": c.ID, "name": c.Name, "url": c.URL, "token_id": c.TokenID, "has_secret": c.HasSecret(), "tls_mode": c.TLSMode,
		"fingerprint": c.Fingerprint, "pool": c.Pool, "deployments": c.Deployments, "active_deployments": c.ActiveDeployments}
}

func (a *API) connections(ctx context.Context, _ *http.Request) (answer, error) {
	found, err := a.Store.Connections(ctx)
	if err != nil {
		return answer{}, err
	}
	list := []M{}
	for _, c := range found {
		list = append(list, connectionOut(c))
	}
	return ok(M{"connections": list})
}

func (a *API) connection(ctx context.Context, r *http.Request) (answer, error) {
	c, err := a.Store.Connection(ctx, number(r, "id"))
	if err != nil {
		return answer{}, err
	}
	return ok(connectionOut(c))
}

// sent overwrites the texts that are in the request.
func sent(in doc.Doc, fields map[string]*string) {
	for k, p := range fields {
		if in.Has(k) {
			*p = in.Str(k)
		}
	}
}

func flags(in doc.Doc, fields map[string]*bool) {
	for k, p := range fields {
		if in.Has(k) {
			*p = in.Bool(k)
		}
	}
}

func (a *API) saveConnection(ctx context.Context, r *http.Request) (answer, error) {
	in, err := body(r)
	if err != nil {
		return answer{}, err
	}
	id, form := number(r, "id"), engine.ConnectionInput{TLSMode: "pin"}
	if r.Method == http.MethodPut {
		c, err := a.Store.Connection(ctx, id)
		if err != nil {
			return answer{}, err
		}
		form = engine.InputOf(c)
	}
	sent(in, map[string]*string{"name": &form.Name, "url": &form.URL, "token_id": &form.TokenID, "token_secret": &form.Secret,
		"tls_mode": &form.TLSMode, "fingerprint": &form.Fingerprint, "pool": &form.Pool})
	info, err := a.SaveConnection(ctx, id, form)
	if err != nil {
		return answer{}, err
	}
	return ok(M{"id": info.ID, "version": info.Version, "nodes": info.Nodes})
}

func (a *API) fingerprint(ctx context.Context, r *http.Request) (answer, error) {
	in, err := body(r)
	if err != nil {
		return answer{}, err
	}
	c, err := a.Fingerprint(ctx, in.Str("url"))
	return answer{http.StatusOK, M{"url": c.URL, "fingerprint": c.Fingerprint}}, err
}

func (a *API) connectionStatus(ctx context.Context, r *http.Request) (answer, error) {
	c, err := a.Store.Connection(ctx, number(r, "id"))
	if err != nil {
		return answer{}, err
	}
	o := a.Overview(ctx, c)
	out := M{"ok": o.OK, "error": nil, "version": nil, "nodes": o.Nodes, "guests": o.Guests}
	if o.OK {
		out["version"] = o.Version
	} else {
		out["error"] = o.Error
	}
	return ok(out)
}

func profileOut(p *store.Profile) M {
	out := M{"id": p.ID, "name": p.Name, "bridge": p.Bridge, "vlan": nil, "cidr": p.CIDR, "prefix": p.Prefix(), "gateway": p.Gateway, "dns": p.DNS,
		"searchdomain": p.SearchDomain, "pool_start": p.PoolStart, "pool_end": p.PoolEnd, "vmid_pattern": p.VMIDPattern, "firewall": p.Firewall,
		"is_default": p.Default}
	if p.VLAN != 0 {
		out["vlan"] = p.VLAN
	}
	return out
}

func (a *API) profileList(ctx context.Context) ([]M, error) {
	found, err := a.Store.Profiles(ctx)
	list := []M{}
	for _, p := range found {
		list = append(list, profileOut(p))
	}
	return list, err
}

func (a *API) profiles(ctx context.Context, _ *http.Request) (answer, error) {
	list, err := a.profileList(ctx)
	return answer{http.StatusOK, M{"profiles": list}}, err
}

func (a *API) profile(ctx context.Context, r *http.Request) (answer, error) {
	p, err := a.Store.Profile(ctx, number(r, "id"))
	if err != nil {
		return answer{}, err
	}
	return ok(profileOut(p))
}

func (a *API) saveProfile(ctx context.Context, r *http.Request) (answer, error) {
	in, err := body(r)
	if err != nil {
		return answer{}, err
	}
	id := number(r, "id")
	if r.Method == http.MethodPut {
		if _, err := a.Store.Profile(ctx, id); err != nil {
			return answer{}, err
		}
	}
	p, err := a.SaveProfile(ctx, id, engine.ProfileInput{Name: in.Str("name"), Bridge: in.Str("bridge"), VLAN: in.Str("vlan"), CIDR: in.Str("cidr"),
		Gateway: in.Str("gateway"), DNS: in.Str("dns"), SearchDomain: in.Str("searchdomain"), PoolStart: in.Str("pool_start"), PoolEnd: in.Str("pool_end"),
		VMIDPattern: in.Str("vmid_pattern"), Firewall: in.Bool("firewall"), Default: in.Bool("is_default")})
	if err != nil {
		return answer{}, err
	}
	return ok(M{"id": p.ID})
}

func (a *API) preview(_ context.Context, r *http.Request) (answer, error) {
	in, err := body(r)
	if err != nil {
		return answer{}, err
	}
	return ok(M{"text": engine.PreviewPattern(in.Str("vmid_pattern"), in.Str("cidr"), in.Str("pool_start"), in.Str("vlan"))})
}

func (a *API) settings(ctx context.Context, _ *http.Request) (answer, error) {
	v, err := a.Store.Settings(ctx)
	return answer{http.StatusOK, v}, err
}

func (a *API) saveSettings(ctx context.Context, r *http.Request) (answer, error) {
	in, err := body(r)
	if err != nil {
		return answer{}, err
	}
	now, err := a.Store.Settings(ctx)
	if err != nil {
		return answer{}, err
	}
	g, u := engine.GeneralOf(now), engine.UpdatingOf(now)
	general := map[string]*string{"vmid_min": &g.VMIDMin, "vmid_max": &g.VMIDMax, "vmid_pattern": &g.VMIDPattern, "timezone": &g.Timezone,
		"default_tags": &g.DefaultTags, "authorized_keys": &g.AuthorizedKeys}
	generalFlags := map[string]*bool{"apt_upgrade": &g.AptUpgrade, "destroy_on_failure": &g.DestroyOnFailure}
	updating := map[string]*string{"auto_update_time": &u.Time, "keep_snapshots": &u.Keep}
	updatingFlags := map[string]*bool{"auto_update_enabled": &u.Enabled, "snapshot_before_update": &u.Snapshot, "auto_rollback": &u.AutoRollback}
	sent(in, general)
	sent(in, updating)
	flags(in, generalFlags)
	flags(in, updatingFlags)
	// a form that was not sent is not checked either: what 1.x stored stays
	gp, up := &g, &u
	if !anyOf(in, general) && !anyOf(in, generalFlags) {
		gp = nil
	}
	if !anyOf(in, updating) && !anyOf(in, updatingFlags) {
		up = nil
	}
	if _, err := a.SaveSettings(ctx, gp, up); err != nil {
		return answer{}, err
	}
	return a.settings(ctx, r)
}

func anyOf[T any](in doc.Doc, fields map[string]T) bool {
	for k := range fields {
		if in.Has(k) {
			return true
		}
	}
	return false
}

// publicKey is "" when it cannot be read; the log says why.
func (a *API) publicKey() string {
	key, err := a.Key.Public()
	if err != nil {
		a.Log.Error("Deployer-Schlüssel nicht lesbar", "error", err)
	}
	return key
}

func (a *API) deployerKey(context.Context, *http.Request) (answer, error) {
	return ok(M{"public_key": a.publicKey()})
}
