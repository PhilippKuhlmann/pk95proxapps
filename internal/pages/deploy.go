package pages

import (
	"cmp"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/a-h/templ"

	"pk95proxapps/internal/format"
	"pk95proxapps/internal/live"
)

// deploy is the form that rolls an app out. What follows from a connection, a profile or an address is
// decided by ProxApps: the page sends the values and shows what comes back.
type deploy struct {
	*Host
	AppID    string  `live:"appId,locked"`
	From     int64   `live:"from,locked"` // deployment the values come from
	Loaded   bool    `live:"loaded,locked"`
	Cloned   int64   `live:"clonedFrom,locked"`
	Advanced bool    `live:"showAdvanced"`
	V        values  `live:"v"`
	Nodes    []node  `live:"nodes,locked"`
	Options  options `live:"options,locked"`
	Checks   checks  `live:"checks,locked"`
	Problem  string  `live:"problem,locked"` // why Proxmox gave nothing
	Pattern  string  `live:"pattern,locked"` // the VMID follows from the IP this way

	product product
	lists   struct {
		Connections []connection `json:"connections"`
		Profiles    []profile    `json:"profiles"`
		PublicKey   string       `json:"public_key"`
		Ports       []port       `json:"ports"`
	}
}

// values are the fields of the form. Passwords are not among them: they only go along when it is sent.
type values struct {
	Connection      num            `json:"connection_id"`
	Node            string         `json:"node"`
	Hostname        string         `json:"hostname"`
	VMID            num            `json:"vmid"`
	Cores           num            `json:"cores"`
	Memory          num            `json:"memory"`
	Swap            num            `json:"swap"`
	Disk            num            `json:"disk"`
	RootFS          string         `json:"rootfs_storage"`
	TemplateStorage string         `json:"template_storage"`
	Template        string         `json:"template"`
	Profile         num            `json:"profile_id"`
	NetMode         string         `json:"net_mode"`
	IP              string         `json:"ip"`
	Prefix          num            `json:"prefix"`
	Gateway         string         `json:"gateway"`
	Bridge          string         `json:"bridge"`
	VLAN            num            `json:"vlan"`
	DNS             string         `json:"dns"`
	SearchDomain    string         `json:"searchdomain"`
	Firewall        bool           `json:"firewall"`
	Unprivileged    bool           `json:"unprivileged"`
	Nesting         bool           `json:"nesting"`
	Onboot          bool           `json:"onboot"`
	Tags            string         `json:"tags"`
	SSHKeys         string         `json:"ssh_keys"`
	AptUpgrade      bool           `json:"apt_upgrade"`
	DestroyOnFail   bool           `json:"destroy_on_failure"`
	Params          map[string]any `json:"params"`
}

func (v *values) static() bool { return v.NetMode == "static" }

// fields are the values by their names. A chosen connection or profile is a number, none is null.
func (v *values) fields() map[string]any {
	raw, _ := json.Marshal(v) // only texts, switches and what came from JSON
	var out map[string]any
	json.Unmarshal(raw, &out)
	out["connection_id"], out["profile_id"] = v.Connection.whole(), v.Profile.whole()
	if v.Params == nil {
		out["params"] = map[string]any{}
	}
	return out
}

// options are what a node of Proxmox offers.
type options struct {
	RootFS    []storage            `json:"rootdir"`
	Templates []storage            `json:"vztmpl"`
	Bridges   []bridge             `json:"bridges"`
	In        map[string]templates `json:"templates"` // by storage
}

type storage struct {
	Name  string  `json:"storage"`
	Type  string  `json:"type"`
	Avail float64 `json:"avail"`
}

func (s *storage) label() string {
	free := ""
	if s.Avail > 0 {
		free = " – " + format.Number(s.Avail/(1<<30), 0) + " GB frei"
	}
	return s.Name + " (" + cmp.Or(s.Type, "?") + ")" + free
}

type bridge struct {
	Name     string `json:"iface"`
	Comments string `json:"comments"`
	VLAN     bool   `json:"vlan_aware"`
}

func (b *bridge) label() string {
	label := b.Name
	if b.Comments != "" {
		label += " – " + b.Comments
	}
	if b.VLAN {
		label += " (VLAN-fähig)"
	}
	return label
}

// templates are the ones a storage has and the ones Proxmox can fetch.
type templates struct {
	Local []struct {
		ID   string  `json:"volid"`
		Name string  `json:"name"`
		Size float64 `json:"size"`
	} `json:"local"`
	Download []struct {
		Name string `json:"name"`
	} `json:"downloadable"`
}

const fetched = "download:" // before the name of a template that is not there yet

func (t *templates) has(id string) bool {
	for _, l := range t.Local {
		if l.ID == id {
			return true
		}
	}
	for _, d := range t.Download {
		if fetched+d.Name == id {
			return true
		}
	}
	return id == ""
}

// checks tell whether VMID and address are free, nil when nobody asked.
type checks struct {
	VMID *check `json:"vmid"`
	IP   *check `json:"ip"`
}

type check struct {
	OK  bool   `json:"ok"`
	Msg string `json:"msg"`
}

type port struct {
	Port  text   `json:"port"`
	Proto string `json:"proto"`
	Label string `json:"label"`
}

// onClosed are the fields below "Erweitert".
var onClosed = []string{"unprivileged", "nesting", "onboot", "tags", "root_password", "ssh_keys", "apt_upgrade", "destroy_on_failure"}

// asked are the fields from which others follow.
var asked = []string{"connection_id", "node", "profile_id", "net_mode", "ip", "vmid"}

// field is the name on the page of a field of ProxApps.
func field(name string) string {
	if key, ok := strings.CutPrefix(name, "param_"); ok {
		return "v.params." + key
	}
	return "v." + name
}

func (p *deploy) Render(c *live.Ctx) (templ.Component, error) {
	if err := p.read(c, address("/api/apps/%s", p.AppID), nil, &p.product); notFound(err) {
		return nil, live.Status(http.StatusNotFound, "App nicht gefunden")
	} else if err != nil {
		return nil, err
	}
	if err := p.read(c, address("/api/apps/%s/form/lists", p.AppID), nil, &p.lists); err != nil {
		return nil, err
	}
	if !p.Loaded {
		body := map[string]any{}
		if p.From > 0 {
			body["from"] = p.From
		}
		if err := p.fill(c, body); err != nil {
			return nil, err
		}
		p.Loaded = true
	}
	return deployView(c, p), nil
}

// fill lets ProxApps complete the form.
func (p *deploy) fill(c *live.Ctx, body map[string]any) error {
	res, err := p.do(c, http.MethodPost, address("/api/apps/%s/form", p.AppID), nil, body)
	if err != nil {
		return err
	}
	if !res.ok() {
		return live.Status(res.Status, res.reason())
	}
	var answer struct {
		Values  values            `json:"values"`
		Cloned  int64             `json:"cloned_from"`
		Nodes   *[]node           `json:"nodes"`
		Options *options          `json:"options"`
		Checks  checks            `json:"checks"`
		Fields  map[string]string `json:"fields"`
		Problem string            `json:"problem"`
		Pattern string            `json:"vmid_pattern"`
	}
	if err := res.into(&answer); err != nil {
		return err
	}
	before, after := p.V.fields(), answer.Values.fields()
	for name, v := range after {
		if name != "params" && fmt.Sprint(before[name]) != fmt.Sprint(v) {
			c.ClearErrors(field(name))
		}
	}
	p.V, p.Checks, p.Problem, p.Pattern = answer.Values, answer.Checks, answer.Problem, answer.Pattern
	if answer.Cloned != 0 {
		p.Cloned = answer.Cloned
	}
	if answer.Nodes != nil {
		p.Nodes = *answer.Nodes
	}
	if answer.Options != nil {
		p.Options = *answer.Options
	}
	for name, message := range answer.Fields {
		c.ClearErrors(field(name))
		c.Errors.Add(field(name), message)
	}
	return nil
}

// complete is fill for a form that is on the page.
func (p *deploy) complete(c *live.Ctx, key, value string) error {
	return p.fill(c, map[string]any{"values": p.V.fields(), key: value})
}

func (p *deploy) Updated(c *live.Ctx, path string) error {
	forget(c, path)
	name, ok := strings.CutPrefix(path, "v.")
	switch {
	case !ok:
		return nil
	case name == "template_storage":
		if t := p.templates(); !t.has(p.V.Template) {
			p.V.Template = ""
		}
		return nil
	case name == "connection_id": // nothing of the old one may be chosen when the new one does not answer
		p.Nodes, p.Options = nil, options{}
	case name == "node":
		p.Options = options{}
	case !slices.Contains(asked, name):
		return nil
	}
	return p.complete(c, "changed", name)
}

func (p *deploy) loadNodes(c *live.Ctx, _ live.Args) error { return p.complete(c, "action", "reload") }

func (p *deploy) suggestIP(c *live.Ctx, _ live.Args) error {
	return p.complete(c, "action", "suggest_ip")
}

func (p *deploy) suggestVMID(c *live.Ctx, _ live.Args) error {
	return p.complete(c, "action", "suggest_vmid")
}

func (p *deploy) setNetMode(c *live.Ctx, args live.Args) error {
	p.V.NetMode = "static"
	if args.String(0) == "dhcp" {
		p.V.NetMode = "dhcp"
	}
	return p.Updated(c, "v.net_mode")
}

func (p *deploy) resetResources(c *live.Ctx, _ live.Args) error {
	var found product
	if err := p.read(c, address("/api/apps/%s", p.AppID), nil, &found); err != nil {
		return explain(c, err)
	}
	for _, r := range resources {
		if want := r.want(&found.Resources); want != "" {
			*r.value(&p.V) = num(want)
		}
		c.ClearErrors("v." + r.key)
	}
	return nil
}

// resource is a size the container gets.
type resource struct {
	key, label, unit, min string
	value                 func(*values) *num
	want                  func(*needs) text // what the app should have
}

var resources = []resource{
	{"cores", "CPU-Kerne", "", "1", func(v *values) *num { return &v.Cores }, func(n *needs) text { return n.Cores }},
	{"memory", "Arbeitsspeicher", "MB", "64", func(v *values) *num { return &v.Memory }, func(n *needs) text { return n.Memory }},
	{"swap", "Swap", "MB", "0", func(v *values) *num { return &v.Swap }, func(n *needs) text { return n.Swap }},
	{"disk", "Disk", "GB", "1", func(v *values) *num { return &v.Disk }, func(n *needs) text { return n.Disk }},
}

func (p *deploy) changed(r resource) bool {
	return string(*r.value(&p.V)) != string(r.want(&p.product.Resources))
}

func (p *deploy) adapted() bool { return slices.ContainsFunc(resources, p.changed) }

// submit rolls the app out. Passwords are an argument: they go to ProxApps and never into the page.
func (p *deploy) submit(c *live.Ctx, args live.Args) error {
	c.ClearErrors()
	all, params := p.V.fields(), maps.Clone(p.V.Params)
	if params == nil {
		params = map[string]any{}
	}
	for name, v := range typed(args) {
		secret, ok := v.(string)
		if key, isParam := strings.CutPrefix(name, "params."); ok && isParam {
			params[key] = secret
		} else if ok && name == "root_password" {
			all[name] = secret
		}
	}
	all["params"] = params
	res, err := p.send(c, request{Method: http.MethodPost, Path: "/api/deployments", Body: map[string]any{"app_id": p.AppID, "values": all}, Banner: "_form", Field: field})
	if err != nil {
		return err
	}
	if res == nil {
		if slices.ContainsFunc(onClosed, func(name string) bool { return c.Errors.Has("v." + name) }) {
			p.Advanced = true
		}
		return nil
	}
	var made struct {
		ID int64 `json:"id"`
	}
	if err := res.into(&made); err != nil {
		return err
	}
	c.Redirect(deploymentURL(made.ID), false)
	return nil
}

// ---- what the page shows -----------------------------------------------------------------------

func (p *deploy) templates() templates { return p.Options.In[p.V.TemplateStorage] }

func (p *deploy) templateLabel() string {
	t := p.V.Template
	if t == "" {
		return "Automatisch (neueste vorhandene)"
	}
	if name, ok := strings.CutPrefix(t, fetched); ok {
		return "Herunterladen: " + name
	}
	return t[strings.LastIndexAny(t, ":/")+1:]
}

func (p *deploy) connection() *connection {
	for i, c := range p.lists.Connections {
		if strconv.FormatInt(c.ID, 10) == string(p.V.Connection) {
			return &p.lists.Connections[i]
		}
	}
	return nil
}

func (p *deploy) profile() *profile {
	for i, n := range p.lists.Profiles {
		if strconv.FormatInt(n.ID, 10) == string(p.V.Profile) {
			return &p.lists.Profiles[i]
		}
	}
	return nil
}

func (n *node) label() string {
	label := n.Name
	if !n.online() {
		label += " (offline)"
	}
	if n.MaxCPU > 0 {
		label += " · " + format.Number(n.MaxCPU, 0) + " CPU"
	}
	if n.MaxMem > 0 {
		used := 0.0
		if n.Mem != nil {
			used = *n.Mem
		}
		label += " · RAM " + format.Number(used/n.MaxMem*100, 0) + " % belegt"
	}
	return label
}

// ports are the ports of the app with what stands in the form now.
func (p *deploy) ports() []port {
	pairs := []string{"{ip}", cmp.Or(p.V.IP, "<IP>"), "{hostname}", p.V.Hostname, "{vmid}", string(p.V.VMID)}
	for key, v := range p.V.Params {
		var shown text
		raw, _ := json.Marshal(v) // came from JSON
		shown.UnmarshalJSON(raw)
		pairs = append(pairs, "{"+key+"}", string(shown))
	}
	fill := strings.NewReplacer(pairs...)
	out := slices.Clone(p.lists.Ports)
	for i := range out {
		out[i].Port = text(fill.Replace(string(out[i].Port)))
		out[i].Proto = cmp.Or(out[i].Proto, "tcp")
	}
	return out
}

// origin is the line below the title when the values come from another deployment.
func (p *deploy) origin() templ.Component {
	if p.Cloned == 0 {
		return nil
	}
	return clonedFrom(p)
}
