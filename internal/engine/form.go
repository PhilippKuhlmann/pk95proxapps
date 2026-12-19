package engine

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"fmt"
	"math/big"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"pk95proxapps/internal/catalog"
	"pk95proxapps/internal/doc"
	"pk95proxapps/internal/netplan"
	"pk95proxapps/internal/proxmox"
	"pk95proxapps/internal/store"
)

// Form holds the values of the deploy form the way they stand in its fields: numbers are text, just as
// typed.
type Form struct {
	ConnectionID int64 // 0 = none
	Node         string
	Hostname     string
	VMID         string

	Cores, Memory, Swap, Disk                string
	RootFSStorage, TemplateStorage, Template string

	ProfileID                     int64  // 0 = by hand
	NetMode                       string // static or dhcp
	IP, Prefix, Gateway           string
	Bridge, VLAN                  string
	DNS, SearchDomain             string
	Firewall                      bool
	Unprivileged, Nesting, OnBoot bool
	Tags, SSHKeys                 string
	AptUpgrade, DestroyOnFailure  bool
	Subdomain                     string
	Proxy                         bool              // Core creates a proxy entry
	Params                        map[string]string // a switch is "1" or "0"

	RootPassword string // like the secret params never given back
}

type field struct {
	name string
	text *string
	flag *bool
	id   *int64
}

// fields are the values in the order of the API.
func (f *Form) fields() []field {
	return []field{
		{name: "connection_id", id: &f.ConnectionID}, {name: "node", text: &f.Node}, {name: "hostname", text: &f.Hostname},
		{name: "vmid", text: &f.VMID}, {name: "cores", text: &f.Cores}, {name: "memory", text: &f.Memory}, {name: "swap", text: &f.Swap},
		{name: "disk", text: &f.Disk}, {name: "rootfs_storage", text: &f.RootFSStorage}, {name: "template_storage", text: &f.TemplateStorage},
		{name: "template", text: &f.Template}, {name: "profile_id", id: &f.ProfileID}, {name: "net_mode", text: &f.NetMode},
		{name: "ip", text: &f.IP}, {name: "prefix", text: &f.Prefix}, {name: "gateway", text: &f.Gateway}, {name: "bridge", text: &f.Bridge},
		{name: "vlan", text: &f.VLAN}, {name: "dns", text: &f.DNS}, {name: "searchdomain", text: &f.SearchDomain},
		{name: "firewall", flag: &f.Firewall}, {name: "unprivileged", flag: &f.Unprivileged}, {name: "nesting", flag: &f.Nesting},
		{name: "onboot", flag: &f.OnBoot}, {name: "tags", text: &f.Tags}, {name: "ssh_keys", text: &f.SSHKeys},
		{name: "apt_upgrade", flag: &f.AptUpgrade}, {name: "destroy_on_failure", flag: &f.DestroyOnFailure},
		{name: "subdomain", text: &f.Subdomain}, {name: "proxy", flag: &f.Proxy},
	}
}

// ReadForm takes the values of a request; unknown ones are left out.
func ReadForm(app *catalog.App, values doc.Doc) *Form {
	f := &Form{NetMode: "static", Params: map[string]string{}, RootPassword: values.Str("root_password")}
	for _, v := range f.fields() {
		switch {
		case values[v.name] == nil:
		case v.id != nil:
			if n, ok := whole(values.Str(v.name)); ok && n > 0 {
				*v.id = int64(n)
			}
		case v.flag != nil:
			*v.flag = checked(values[v.name])
		default:
			*v.text = values.Str(v.name)
		}
	}
	params := values.Sub("params")
	for _, p := range app.Params {
		f.Params[p.Key] = params.Str(p.Key)
		if p.Type == "boolean" {
			f.Params[p.Key] = flagText(checked(params[p.Key]))
		}
	}
	return f
}

// Values is the answer of the API: without passwords, switches as such.
func (f *Form) Values(app *catalog.App) doc.Doc {
	out := doc.Doc{}
	for _, v := range f.fields() {
		switch {
		case v.id != nil && *v.id == 0:
			out[v.name] = nil
		case v.id != nil:
			out[v.name] = *v.id
		case v.flag != nil:
			out[v.name] = *v.flag
		default:
			out[v.name] = *v.text
		}
	}
	params := doc.Doc{}
	for _, p := range app.Params {
		switch {
		case p.Secret():
		case p.Type == "boolean":
			params[p.Key] = f.Params[p.Key] == "1"
		default:
			params[p.Key] = f.Params[p.Key]
		}
	}
	out["params"] = params
	return out
}

func flagText(v bool) string {
	if v {
		return "1"
	}
	return "0"
}

// checked reads a switch.
func checked(v any) bool {
	if b, ok := v.(bool); ok {
		return b
	}
	return slices.Contains([]string{"1", "on", "true", "yes"}, doc.Text(v))
}

var wholeNumber = regexp.MustCompile(`^[+-]?\d{1,18}$`)

// whole reads a whole number as typed.
func whole(v string) (int, bool) {
	v = strings.TrimSpace(v)
	if !wholeNumber.MatchString(v) {
		return 0, false
	}
	n, err := strconv.Atoi(v)
	return n, err == nil
}

// optionalID writes 0 as null.
func optionalID(id int64) any {
	if id == 0 {
		return nil
	}
	return id
}

// newForm is an empty form, or with from the copy of an earlier deployment of the same app.
func (e *Engine) newForm(ctx context.Context, app *catalog.App, from *store.Deployment) (*Form, error) {
	v, err := e.Store.Settings(ctx)
	if err != nil {
		return nil, err
	}
	f := &Form{
		Hostname: app.Hostname, Cores: strconv.Itoa(app.Resources.Cores), Memory: strconv.Itoa(app.Resources.Memory),
		Swap: strconv.Itoa(app.Resources.Swap), Disk: strconv.Itoa(app.Resources.Disk),
		NetMode: "dhcp", Prefix: "24", Bridge: "vmbr0",
		Unprivileged: app.Unprivileged, Nesting: app.Nesting, OnBoot: app.OnBoot, Tags: v.DefaultTags, SSHKeys: v.AuthorizedKeys,
		AptUpgrade: v.AptUpgrade, DestroyOnFailure: v.DestroyOnFailure, Params: map[string]string{},
	}
	connections, err := e.Store.Connections(ctx)
	if err != nil {
		return nil, err
	}
	if len(connections) > 0 {
		f.ConnectionID = connections[0].ID
	}
	profiles, err := e.Store.Profiles(ctx)
	if err != nil {
		return nil, err
	}
	if len(profiles) > 0 {
		f.ProfileID = profiles[0].ID
		f.take(profiles[0])
	}
	for _, p := range app.Params {
		switch {
		case p.Secret():
			f.Params[p.Key] = ""
		case p.Type == "boolean":
			f.Params[p.Key] = flagText(checked(p.Default))
		default:
			f.Params[p.Key] = doc.Text(p.Default)
		}
	}
	if len(app.Proxy) > 0 {
		f.Proxy, f.Subdomain = true, app.Hostname
		if app.Proxy["subdomain"] != nil {
			f.Subdomain = app.Proxy.Str("subdomain")
		}
	}
	if from == nil || from.AppID != app.ID {
		return f, nil
	}

	spec, net := from.Spec, from.Spec.Sub("net")
	for _, v := range f.fields() {
		source, name := spec, v.name
		switch name {
		case "connection_id", "profile_id":
			continue
		case "net_mode", "ip", "prefix", "gateway", "bridge", "vlan", "dns", "searchdomain", "firewall":
			source, name = net, strings.TrimPrefix(name, "net_")
			if source[name] == nil { // what is missing there does not come from the profile
				if v.flag != nil {
					*v.flag = false
				} else {
					*v.text = map[string]string{"mode": "static", "prefix": "24", "bridge": "vmbr0"}[name]
				}
				continue
			}
		}
		switch {
		case !source.Has(name):
		case v.flag != nil:
			*v.flag = source.Bool(name)
		default:
			*v.text = source.Str(name)
		}
	}
	f.ConnectionID, f.ProfileID = from.ConnectionID, int64(spec.Int("profile_id"))
	for _, p := range app.Params {
		if params := from.Params(); params.Has(p.Key) && !p.Secret() {
			f.Params[p.Key] = params.Str(p.Key)
		}
	}
	return f, nil
}

// take fills in the network of a profile.
func (f *Form) take(p *store.Profile) {
	f.NetMode, f.Prefix, f.Gateway, f.DNS, f.SearchDomain, f.Firewall = "static", strconv.Itoa(p.Prefix()), p.Gateway, p.DNS, p.SearchDomain, p.Firewall
	if p.Bridge != "" {
		f.Bridge = p.Bridge
	}
	f.VLAN = ""
	if p.VLAN != 0 {
		f.VLAN = strconv.Itoa(p.VLAN)
	}
	f.IP = ""
}

// ---- checking --------------------------------------------------------------------------------

var limits = []struct {
	name     string
	low, top int
}{{"cores", 1, 512}, {"memory", 64, 4_194_304}, {"swap", 0, 4_194_304}, {"disk", 1, 65_536}}

var subdomain = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?(\.[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?)*$`)

const (
	wrongKeys = "Mindestens eine Zeile ist kein gültiger öffentlicher SSH-Schlüssel."
	wrongDNS  = "DNS-Server als IP-Adressen, durch Leerzeichen getrennt."
	wrongVLAN = "VLAN-ID 1–4094 oder leer."
	wrongIP   = "Keine gültige IPv4-Adresse."
)

// plan is what a checked form turns into.
type plan struct {
	connection *store.Connection
	spec       doc.Doc
	secrets    store.Secrets
	vmid       int
}

// check compares the form with the rules and with Proxmox. The error is Proxmox not answering or a
// broken database; what was wrong with the fields is there all the same.
func (e *Engine) check(ctx context.Context, app *catalog.App, f *Form) (*plan, map[string]string, error) {
	wrong := map[string]string{}
	settings, err := e.Store.Settings(ctx)
	if err != nil {
		return nil, wrong, err
	}
	trimmed := *f // spaces around a pasted value are no reason to refuse it
	for _, v := range trimmed.fields() {
		if v.text != nil && v.name != "ssh_keys" {
			*v.text = strings.TrimSpace(*v.text)
		}
	}
	f = &trimmed
	numbers := map[string]int{}
	typed := map[string]string{"cores": f.Cores, "memory": f.Memory, "swap": f.Swap, "disk": f.Disk}
	for _, l := range limits {
		n, ok := whole(typed[l.name])
		if !ok || n < l.low || n > l.top {
			wrong[l.name] = fmt.Sprintf("Wert zwischen %d und %d.", l.low, l.top)
		}
		numbers[l.name] = n
	}
	hostname := strings.ToLower(f.Hostname)
	if !netplan.ValidHostname(hostname) {
		wrong["hostname"] = "Gültiger Hostname: Buchstaben, Ziffern und Bindestriche."
	}
	vmid, ok := whole(f.VMID)
	if !ok || vmid < 100 || vmid > 999_999_999 {
		wrong["vmid"] = "VMID zwischen 100 und 999999999."
	}
	if f.RootPassword != "" && utf8.RuneCountInString(f.RootPassword) < 5 {
		wrong["root_password"] = "Mindestens 5 Zeichen (oder leer lassen: nur SSH-Schlüssel)."
	}
	if !netplan.ValidSSHKeys(f.SSHKeys, true) {
		wrong["ssh_keys"] = wrongKeys
	}

	// network
	static := f.NetMode != "dhcp"
	if !netplan.ValidBridge(f.Bridge) {
		wrong["bridge"] = "Bitte eine Bridge wählen."
	}
	vlan := 0
	if f.VLAN != "" {
		if vlan, ok = whole(f.VLAN); !ok || vlan < 1 || vlan > 4094 {
			wrong["vlan"] = wrongVLAN
		}
	}
	prefix, ok := whole(f.Prefix)
	if static {
		if !netplan.IsIPv4(f.IP) {
			wrong["ip"] = "Bitte eine gültige IPv4-Adresse angeben."
		}
		if !ok || prefix < 1 || prefix > 32 {
			wrong["prefix"] = "Präfix 1–32."
		}
		if f.Gateway != "" {
			if !netplan.IsIPv4(f.Gateway) {
				wrong["gateway"] = wrongIP
			} else if wrong["ip"] == "" && wrong["prefix"] == "" {
				if n, _ := netplan.ParseNetwork(fmt.Sprintf("%s/%d", f.IP, prefix)); !n.Has(f.Gateway) {
					wrong["gateway"] = fmt.Sprintf("Das Gateway liegt nicht im Netz %s.", n)
				} else if f.Gateway == f.IP {
					wrong["ip"] = "IP und Gateway sind identisch."
				}
			}
		}
	} else if !ok {
		prefix = 24
	}
	profile, err := e.profile(ctx, f.ProfileID)
	if err != nil {
		return nil, wrong, err
	}
	if static && profile != nil && wrong["ip"] == "" {
		if why := netplan.CheckHost(f.IP, profile.CIDR, profile.Gateway); why != "" {
			wrong["ip"] = why
		}
	}
	dns, ok := netplan.DNSList(f.DNS)
	if !ok {
		wrong["dns"] = wrongDNS
	}
	if f.SearchDomain != "" && !netplan.ValidHostname(f.SearchDomain) {
		wrong["searchdomain"] = "Keine gültige Domain."
	}

	params, secrets := checkParams(app, f, wrong)

	connection, err := e.connection(ctx, f.ConnectionID)
	if err != nil {
		return nil, wrong, err
	}
	var unreachable error
	if connection == nil {
		wrong["connection_id"] = "Bitte eine Proxmox-Verbindung wählen."
	} else if unreachable = e.checkServer(ctx, connection, f, vmid, static, wrong); unreachable != nil {
		var p *proxmox.Error
		if !errors.As(unreachable, &p) && !errors.Is(unreachable, context.DeadlineExceeded) {
			return nil, wrong, unreachable
		}
	}
	if static && wrong["ip"] == "" && wrong["vmid"] == "" && wrong["vlan"] == "" {
		if why := vmidError(profile, settings, f.IP, vmid, vlan); why != "" {
			wrong["vmid"] = why
		}
	}

	// the domain for PK95 Core: only apps with a target for the proxy
	proxy, domain, name := false, "", ""
	if len(app.Proxy) > 0 {
		proxy, name = f.Proxy, strings.ToLower(strings.TrimSpace(f.Subdomain))
	}
	if proxy && name != "" {
		if !subdomain.MatchString(name) {
			wrong["subdomain"] = "Nur Kleinbuchstaben, Ziffern, Punkte und Bindestriche."
		} else {
			domain = DomainFor(name, e.CoreContext(ctx).BaseDomain)
			key := app.Proxy.Str("domain_param")
			if v, known := params[key]; known && domain != "" && strings.TrimSpace(doc.Text(v)) == "" {
				params[key] = "https://" + domain
			}
		}
	}

	net := doc.Doc{"mode": "dhcp", "ip": nil, "prefix": prefix, "gateway": nil, "bridge": f.Bridge, "vlan": nil,
		"dns": strings.Join(dns, " "), "searchdomain": f.SearchDomain, "firewall": f.Firewall}
	if static {
		net["mode"], net["ip"], net["gateway"] = "static", f.IP, f.Gateway
	}
	if vlan != 0 {
		net["vlan"] = vlan
	}
	p := &plan{connection: connection, vmid: vmid, secrets: store.Secrets{RootPassword: f.RootPassword, Params: secrets}}
	p.spec = doc.Doc{
		"app_id": app.ID, "node": f.Node, "vmid": vmid, "hostname": hostname,
		"cores": numbers["cores"], "memory": numbers["memory"], "swap": numbers["swap"], "disk": numbers["disk"],
		"rootfs_storage": f.RootFSStorage, "template_storage": f.TemplateStorage, "template": f.Template,
		"profile_id": optionalID(f.ProfileID), "net": net,
		"unprivileged": f.Unprivileged, "nesting": f.Nesting, "onboot": f.OnBoot, "tags": f.Tags, "ssh_keys": f.SSHKeys,
		"apt_upgrade": f.AptUpgrade, "destroy_on_failure": f.DestroyOnFailure, "timezone": settings.Timezone, "pool": nil,
		"params": params, "subdomain": name, "proxy": proxy, "domain": domain,
	}
	if connection != nil && connection.Pool != "" {
		p.spec["pool"] = connection.Pool
	}
	return p, wrong, unreachable
}

// checkParams checks what the app asks for; passwords are kept apart.
func checkParams(app *catalog.App, f *Form, wrong map[string]string) (doc.Doc, map[string]string) {
	params, secrets := doc.Doc{}, map[string]string{}
	for _, p := range app.Params {
		name, v := "param_"+p.Key, f.Params[p.Key]
		if p.Type == "boolean" {
			v = flagText(checked(v))
		}
		if p.Secret() && v == "" && p.Generate {
			v = password()
		}
		if v == "" && p.Required {
			wrong[name] = "Pflichtfeld."
		} else if v != "" {
			if p.Type == "number" {
				n, ok := whole(v)
				if !ok || p.Min != nil && n < *p.Min || p.Max != nil && n > *p.Max {
					wrong[name] = numberRange(p.Min, p.Max)
				} else {
					v = strconv.Itoa(n)
				}
			}
			if utf8.RuneCountInString(v) < p.MinLength {
				wrong[name] = fmt.Sprintf("Mindestens %d Zeichen.", p.MinLength)
			}
			if !p.Matches(v) {
				wrong[name] = "Ungültiges Format."
			}
			if p.Type == "select" && len(p.Options) > 0 && !slices.ContainsFunc(p.Options, func(o catalog.Option) bool { return o.Value == v }) {
				wrong[name] = "Ungültige Auswahl."
			}
		}
		if p.Secret() {
			secrets[p.Key] = v
		} else {
			params[p.Key] = v
		}
	}
	return params, secrets
}

// 1.x wrote "None" for a limit the app does not have.
func numberRange(low, top *int) string {
	switch {
	case low != nil && top != nil:
		return fmt.Sprintf("Zahl zwischen %d und %d.", *low, *top)
	case low != nil:
		return fmt.Sprintf("Zahl ab %d.", *low)
	case top != nil:
		return fmt.Sprintf("Zahl bis %d.", *top)
	}
	return "Bitte eine ganze Zahl angeben."
}

// checkServer checks what only Proxmox knows.
func (e *Engine) checkServer(ctx context.Context, connection *store.Connection, f *Form, vmid int, static bool, wrong map[string]string) error {
	c, err := e.client(connection, clientTimeout)
	if err != nil {
		return err
	}
	nodes, err := c.Nodes(ctx)
	if err != nil {
		return err
	}
	switch i := slices.IndexFunc(nodes, func(n proxmox.Node) bool { return n.Node == f.Node }); {
	case i < 0:
		wrong["node"] = "Bitte einen Node wählen."
	case nodes[i].Status != "online":
		wrong["node"] = "Der Node ist nicht online."
	default:
		rootdir, err := c.Storages(ctx, f.Node, "rootdir")
		if err != nil {
			return err
		}
		vztmpl, err := c.Storages(ctx, f.Node, "vztmpl")
		if err != nil {
			return err
		}
		bridges, err := c.Bridges(ctx, f.Node)
		if err != nil {
			return err
		}
		if !hasStorage(rootdir, f.RootFSStorage) {
			wrong["rootfs_storage"] = "Speicher unterstützt keine Container-Disks."
		}
		if !hasStorage(vztmpl, f.TemplateStorage) {
			wrong["template_storage"] = "Speicher unterstützt keine Vorlagen."
		}
		if wrong["bridge"] == "" && !slices.ContainsFunc(bridges, func(b proxmox.Bridge) bool { return b.Iface == f.Bridge }) {
			wrong["bridge"] = fmt.Sprintf("Bridge %s gibt es auf %s nicht.", f.Bridge, f.Node)
		}
	}
	if wrong["vmid"] == "" {
		free, err := e.vmidFree(ctx, c, vmid)
		if err != nil {
			return err
		}
		if !free {
			wrong["vmid"] = fmt.Sprintf("Die VMID %d ist bereits vergeben.", vmid)
		}
	}
	if static && wrong["ip"] == "" {
		used, err := e.usedIPs(ctx, c, connection.ID, true)
		if err != nil {
			return err
		}
		if owner := used[f.IP]; owner != "" {
			wrong["ip"] = fmt.Sprintf("Bereits vergeben an %s.", owner)
		}
	}
	return nil
}

func hasStorage(list []proxmox.Storage, name string) bool {
	return slices.ContainsFunc(list, func(s proxmox.Storage) bool { return s.Storage == name })
}

// vmidFree asks our own deployments and Proxmox.
func (e *Engine) vmidFree(ctx context.Context, c *proxmox.Client, vmid int) (bool, error) {
	if busy, err := e.Store.VMIDBusy(ctx, vmid); busy || err != nil {
		return false, err
	}
	return c.VMIDFree(ctx, vmid)
}

// Deploy checks the form and queues the deployment.
func (e *Engine) Deploy(ctx context.Context, app *catalog.App, f *Form) (int64, error) {
	p, wrong, err := e.check(ctx, app, f)
	if err != nil {
		var up *Upstream
		if errors.As(upstream(err), &up) {
			up.Fields = wrong
			return 0, up
		}
		return 0, err
	}
	if len(wrong) > 0 {
		return 0, invalid(wrong)
	}
	net := p.spec.Sub("net")
	d := &store.Deployment{AppID: app.ID, AppName: app.Name, ConnectionID: p.connection.ID, Node: f.Node, VMID: p.vmid,
		Hostname: p.spec.Str("hostname"), IP: net.Str("ip"), Spec: p.spec}
	line := fmt.Sprintf("Deployment von %s als CT %d auf %s eingeplant.", app.Name, p.vmid, f.Node)
	err = e.Store.CreateDeployment(ctx, d, p.secrets, line, func(tx *sql.Tx) error {
		// somebody else may have sent the same number while Proxmox was asked
		var same int
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM deployments WHERE vmid = ? AND status IN ('queued', 'running', 'removing')`,
			p.vmid).Scan(&same); err != nil {
			return err
		}
		if same > 1 {
			return invalid(map[string]string{"vmid": fmt.Sprintf("Die VMID %d ist bereits vergeben.", p.vmid)})
		}
		return e.Jobs.AddTx(ctx, tx, "RunDeployment", doc.Doc{"deploymentId": d.ID})
	})
	if err != nil {
		return 0, err
	}
	e.forgetIPs(d.ConnectionID) // the next form shall not offer this address
	e.Jobs.Wake()
	return d.ID, nil
}

// password generates one of 20 letters and digits.
func password() string {
	const alphabet = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789"
	for {
		out := make([]byte, 20)
		for i := range out {
			n, err := rand.Int(rand.Reader, big.NewInt(int64(len(alphabet))))
			if err != nil {
				panic(err) // the system gives no random numbers
			}
			out[i] = alphabet[n.Int64()]
		}
		if v := string(out); strings.ContainsAny(v, alphabet[:26]) && strings.ContainsAny(v, alphabet[26:52]) && strings.ContainsAny(v, alphabet[52:]) {
			return v
		}
	}
}
