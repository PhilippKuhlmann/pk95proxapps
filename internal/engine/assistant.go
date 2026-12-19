package engine

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"pk95proxapps/internal/catalog"
	"pk95proxapps/internal/netplan"
	"pk95proxapps/internal/proxmox"
	"pk95proxapps/internal/store"
)

// Options are what a node offers.
type Options struct {
	RootDir   []proxmox.Storage    `json:"rootdir"`
	VZTmpl    []proxmox.Storage    `json:"vztmpl"`
	Bridges   []proxmox.Bridge     `json:"bridges"`
	Templates map[string]Templates `json:"templates"` // by storage
}

func noOptions() *Options {
	return &Options{RootDir: []proxmox.Storage{}, VZTmpl: []proxmox.Storage{}, Bridges: []proxmox.Bridge{}, Templates: map[string]Templates{}}
}

// Check is the badge next to a field.
type Check struct {
	OK  bool   `json:"ok"`
	Msg string `json:"msg"`
}

// Assistant fills in the deploy form: what follows from a connection, a node, a profile or an address.
// It keeps nothing.
type Assistant struct {
	Form       *Form
	ClonedFrom int64             // the deployment the form is a copy of
	Nodes      []proxmox.Node    // nil = not read again
	Options    *Options          // nil = not read again
	VMID, IP   *Check            // badges
	Fields     map[string]string // errors
	Problem    string            // why Proxmox gave nothing
	Pattern    string            // the VMID pattern that holds, "" = none

	e        *Engine
	app      *catalog.App
	settings store.Settings
}

const clientTimeout = 15 * time.Second

func (e *Engine) assistant(ctx context.Context, app *catalog.App, f *Form) (*Assistant, error) {
	settings, err := e.Store.Settings(ctx)
	return &Assistant{Form: f, Fields: map[string]string{}, e: e, app: app, settings: settings}, err
}

// NewForm starts a form; with from as the copy of a deployment of the same app, an unknown one is ignored.
func (e *Engine) NewForm(ctx context.Context, app *catalog.App, from int64) (*Assistant, error) {
	var source *store.Deployment
	if from != 0 {
		d, err := e.Store.Deployment(ctx, from)
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			return nil, err
		}
		if err == nil && d.AppID == app.ID {
			source = d
		}
	}
	f, err := e.newForm(ctx, app, source)
	if err != nil {
		return nil, err
	}
	a, err := e.assistant(ctx, app, f)
	if err != nil {
		return nil, err
	}
	if source != nil {
		a.ClonedFrom = source.ID
	}
	return a, a.done(ctx, a.loadNodes(ctx, true))
}

// Changed follows up the change of a field.
func (e *Engine) Changed(ctx context.Context, app *catalog.App, f *Form, field string) (*Assistant, error) {
	a, err := e.assistant(ctx, app, f)
	if err != nil {
		return nil, err
	}
	switch field {
	case "connection_id":
		err = a.loadNodes(ctx, false)
	case "node":
		err = a.loadOptions(ctx, false)
	case "profile_id":
		err = a.applyProfile(ctx)
	case "net_mode":
		if f.NetMode != "dhcp" {
			f.NetMode = "static"
		}
		var p *store.Profile
		if p, err = a.profile(ctx); err != nil {
			break
		}
		if p != nil && f.IP == "" {
			err = a.suggestIP(ctx)
		} else {
			err = a.check(ctx)
		}
	case "ip":
		err = a.ipChanged(ctx)
	default:
		err = a.check(ctx)
	}
	return a, a.done(ctx, err)
}

// Form actions.
const (
	Reload      = "reload" // nodes and storages again, what is chosen stays
	SuggestIP   = "suggest_ip"
	SuggestVMID = "suggest_vmid"
)

// FormAction does what a button of the form says.
func (e *Engine) FormAction(ctx context.Context, app *catalog.App, f *Form, action string) (*Assistant, error) {
	a, err := e.assistant(ctx, app, f)
	if err != nil {
		return nil, err
	}
	switch action {
	case Reload:
		err = a.loadNodes(ctx, true)
	case SuggestIP:
		err = a.suggestIP(ctx)
	case SuggestVMID:
		err = a.suggestVMID(ctx)
	default:
		return nil, &Invalid{Message: "Aktion nicht möglich."}
	}
	return a, a.done(ctx, err)
}

// done keeps only errors that are not the fault of Proxmox and adds the pattern.
func (a *Assistant) done(ctx context.Context, err error) error {
	if err != nil {
		return err
	}
	p, err := a.profile(ctx)
	if a.Form.NetMode == "static" {
		a.Pattern = pattern(p, a.settings)
	}
	return err
}

// problem notes why Proxmox gave nothing; the form stays usable.
func (a *Assistant) problem(err error) error {
	var up *Upstream
	if errors.As(upstream(err), &up) {
		a.Problem = up.Message
		return nil
	}
	return err
}

// profile counts only for a static address.
func (a *Assistant) profile(ctx context.Context) (*store.Profile, error) {
	if a.Form.NetMode != "static" {
		return nil, nil
	}
	return a.e.profile(ctx, a.Form.ProfileID)
}

// client is nil when no connection is chosen.
func (a *Assistant) client(ctx context.Context) (*proxmox.Client, error) {
	c, err := a.e.connection(ctx, a.Form.ConnectionID)
	if c == nil || err != nil {
		return nil, err
	}
	return a.e.client(c, clientTimeout)
}

func (a *Assistant) vlan() int {
	n, _ := whole(a.Form.VLAN)
	return n
}

// staticIP is the address in the form when it is one and counts.
func (a *Assistant) staticIP() string {
	if ip := strings.TrimSpace(a.Form.IP); a.Form.NetMode == "static" && netplan.IsIPv4(ip) {
		return ip
	}
	return ""
}

func (a *Assistant) loadNodes(ctx context.Context, keep bool) error {
	a.Nodes, a.Options, a.Problem = []proxmox.Node{}, noOptions(), ""
	c, err := a.client(ctx)
	if err != nil {
		return a.problem(err)
	}
	if c == nil {
		return nil
	}
	nodes, err := c.Nodes(ctx)
	if err != nil {
		return a.problem(err)
	}
	a.Nodes = nodes
	is := func(name string) bool {
		return slices.ContainsFunc(nodes, func(n proxmox.Node) bool { return n.Node == name })
	}
	if f := a.Form; !keep || !is(f.Node) {
		f.Node = ""
		if len(nodes) > 0 {
			f.Node = nodes[max(0, slices.IndexFunc(nodes, func(n proxmox.Node) bool { return n.Status == "online" }))].Node
		}
	}
	if a.Form.Node == "" {
		return nil
	}
	return a.loadOptions(ctx, keep)
}

func (a *Assistant) loadOptions(ctx context.Context, keep bool) error {
	f := a.Form
	a.Problem = ""
	c, err := a.client(ctx)
	if err != nil {
		return a.problem(err)
	}
	if c == nil || f.Node == "" {
		return nil
	}
	o, err := a.options(ctx, c, f.Node)
	if err != nil {
		return a.problem(err)
	}
	a.Options = o
	if !hasStorage(o.RootDir, f.RootFSStorage) {
		f.RootFSStorage = prefer(o.RootDir, func(s proxmox.Storage) bool { return s.Type == "zfspool" || s.Type == "lvmthin" })
	}
	if !hasStorage(o.VZTmpl, f.TemplateStorage) {
		f.TemplateStorage = prefer(o.VZTmpl, func(s proxmox.Storage) bool { return s.Storage == "local" })
	}
	if len(o.Bridges) > 0 && !slices.ContainsFunc(o.Bridges, func(b proxmox.Bridge) bool { return b.Iface == f.Bridge }) {
		f.Bridge = o.Bridges[0].Iface
	}
	if !o.Templates[f.TemplateStorage].has(f.Template) {
		f.Template = ""
	}
	if !keep || f.VMID == "" && f.IP == "" {
		return a.suggest(ctx)
	}
	return a.check(ctx)
}

func prefer(list []proxmox.Storage, first func(proxmox.Storage) bool) string {
	if len(list) == 0 {
		return ""
	}
	return list[max(0, slices.IndexFunc(list, first))].Storage
}

// options asks a node for everything at once.
func (a *Assistant) options(ctx context.Context, c *proxmox.Client, node string) (*Options, error) {
	o := noOptions()
	var errs [3]error
	var downloadable []DownloadableTemplate
	var wg sync.WaitGroup
	wg.Go(func() { o.RootDir, errs[0] = c.Storages(ctx, node, "rootdir") })
	wg.Go(func() { o.VZTmpl, errs[1] = c.Storages(ctx, node, "vztmpl") })
	wg.Go(func() { o.Bridges, errs[2] = c.Bridges(ctx, node) })
	wg.Go(func() { downloadable = appliances(ctx, c, node, a.app.Template) })
	wg.Wait()
	for _, err := range errs {
		if err != nil {
			return nil, err
		}
	}
	found := make([]Templates, len(o.VZTmpl))
	for i, s := range o.VZTmpl {
		wg.Go(func() { found[i] = templates(ctx, c, node, s.Storage, a.app.Template, downloadable) })
	}
	wg.Wait()
	for i, s := range o.VZTmpl {
		o.Templates[s.Storage] = found[i]
	}
	return o, nil
}

func (a *Assistant) applyProfile(ctx context.Context) error {
	p, err := a.e.profile(ctx, a.Form.ProfileID)
	if err != nil {
		return err
	}
	if p == nil {
		return a.check(ctx) // by hand: the values stay
	}
	a.Form.take(p)
	return a.suggest(ctx)
}

// suggest fills in both: the address from the pool of the profile, the VMID from the pattern or the range.
func (a *Assistant) suggest(ctx context.Context) error {
	c, err := a.client(ctx)
	if err != nil {
		return a.problem(err)
	}
	if c == nil {
		return nil
	}
	p, err := a.profile(ctx)
	if err != nil {
		return err
	}
	err = func() error {
		if p != nil {
			if a.Form.IP, err = a.e.suggestIP(ctx, c, a.Form.ConnectionID, p, a.settings); err != nil {
				return err
			}
		}
		return a.fillVMID(ctx, c, p, a.staticIP())
	}()
	if err != nil {
		if err = a.problem(err); err != nil {
			return err
		}
	}
	return a.check(ctx)
}

func (a *Assistant) fillVMID(ctx context.Context, c *proxmox.Client, p *store.Profile, ip string) error {
	vmid, err := a.e.suggestVMID(ctx, c, p, a.settings, ip, a.vlan())
	if err == nil {
		a.Form.VMID = strconv.Itoa(vmid)
	}
	return err
}

// suggestIP is "Nächste freie IP".
func (a *Assistant) suggestIP(ctx context.Context) error {
	p, err := a.profile(ctx)
	if err != nil {
		return err
	}
	if p == nil {
		a.Fields["ip"] = "Für einen IP-Vorschlag bitte ein Netzwerkprofil wählen."
		return a.check(ctx)
	}
	c, err := a.client(ctx)
	if err != nil {
		return a.problem(err)
	}
	if c == nil {
		return nil
	}
	ip, err := a.e.suggestIP(ctx, c, a.Form.ConnectionID, p, a.settings)
	if err == nil && ip == "" {
		a.Fields["ip"] = "Im Pool des Profils ist keine Adresse mehr frei."
		return a.check(ctx)
	}
	if err == nil {
		a.Form.IP = ip
		if pattern(p, a.settings) != "" {
			err = a.fillVMID(ctx, c, p, ip)
		}
	}
	if err != nil {
		if err = a.problem(err); err != nil {
			return err
		}
	}
	return a.check(ctx)
}

// suggestVMID is "Vorschlag" next to the VMID.
func (a *Assistant) suggestVMID(ctx context.Context) error {
	c, err := a.client(ctx)
	if err != nil {
		return a.problem(err)
	}
	if c == nil {
		return nil
	}
	p, err := a.profile(ctx)
	if err != nil {
		return err
	}
	if err := a.fillVMID(ctx, c, p, a.staticIP()); err != nil {
		if err = a.problem(err); err != nil {
			return err
		}
	}
	return a.check(ctx)
}

// ipChanged derives the VMID (198.51.100.55 → 100055), also while Proxmox does not answer.
func (a *Assistant) ipChanged(ctx context.Context) error {
	p, err := a.profile(ctx)
	if err != nil {
		return err
	}
	ip := a.staticIP()
	if text := pattern(p, a.settings); ip != "" && text != "" {
		if vmid := netplan.VMID(text, ip, vlanOf(p, a.vlan())); vmid != 0 {
			a.Form.VMID = strconv.Itoa(vmid)
		} else if c, err := a.client(ctx); err == nil && c != nil {
			_ = a.fillVMID(ctx, c, p, ip) // the typed one stays when that fails
		}
	}
	return a.check(ctx)
}

// check sets the badges; while Proxmox does not answer there are none.
func (a *Assistant) check(ctx context.Context) error {
	a.VMID, a.IP = nil, nil
	c, err := a.client(ctx)
	if c == nil || err != nil {
		return nil
	}
	f := a.Form
	if text := strings.TrimSpace(f.VMID); text != "" {
		if n, ok := whole(text); !ok || n < 100 || n > 999_999_999 {
			a.VMID = &Check{false, "VMID zwischen 100 und 999999999."}
		} else {
			free, err := a.e.vmidFree(ctx, c, n)
			if err != nil {
				return nil
			}
			a.VMID = &Check{false, "bereits vergeben"}
			if free {
				a.VMID = &Check{true, "frei"}
			}
		}
	}
	ip := strings.TrimSpace(f.IP)
	if f.NetMode != "static" || ip == "" {
		return nil
	}
	if !netplan.IsIPv4(ip) {
		a.IP = &Check{false, "keine gültige IPv4-Adresse"}
		return nil
	}
	used, err := a.e.usedIPs(ctx, c, f.ConnectionID, false)
	switch {
	case err != nil:
	case used[ip] != "":
		a.IP = &Check{false, "vergeben an " + used[ip]}
	case a.e.Ping(ctx, ip):
		a.IP = &Check{false, "antwortet auf Ping – vermutlich belegt"}
	default:
		a.IP = &Check{true, "frei"}
	}
	return nil
}
