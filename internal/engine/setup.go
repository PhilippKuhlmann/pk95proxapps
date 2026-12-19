package engine

import (
	"cmp"
	"context"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"pk95proxapps/internal/netplan"
	"pk95proxapps/internal/proxmox"
	"pk95proxapps/internal/store"
)

// ---- connections -----------------------------------------------------------------------------

// ConnectionInput is the form of a connection.
type ConnectionInput struct {
	Name, URL, TokenID string
	Secret             string // "" keeps the stored one, unless the address changes
	TLSMode            string
	Fingerprint, Pool  string
}

// InputOf are the stored values of a connection, without its secret.
func InputOf(c *store.Connection) ConnectionInput {
	return ConnectionInput{Name: c.Name, URL: c.URL, TokenID: c.TokenID, TLSMode: c.TLSMode, Fingerprint: c.Fingerprint, Pool: c.Pool}
}

// ServerInfo is what a connection was tested with.
type ServerInfo struct {
	ID      int64
	Version string
	Nodes   []string
}

// CertificateChanged says that the server no longer shows the certificate the user accepted.
type CertificateChanged struct{ Fetched string }

func (e *CertificateChanged) Error() string {
	return "Der Fingerabdruck hat sich geändert – der Server zeigt jetzt ein anderes Zertifikat. " +
		"Bitte den neuen Wert mit der Proxmox-Oberfläche vergleichen und erneut übernehmen."
}

var (
	tokenID  = regexp.MustCompile(`^[^@!\s]+@[A-Za-z0-9._-]+![A-Za-z][A-Za-z0-9._-]*$`)
	poolName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,39}$`)
)

// SaveConnection tests a connection and saves it. id 0 = a new one.
func (e *Engine) SaveConnection(ctx context.Context, id int64, in ConnectionInput) (*ServerInfo, error) {
	stored, oldSecret := &store.Connection{}, ""
	if id != 0 {
		var err error
		if stored, err = e.Store.Connection(ctx, id); err != nil {
			return nil, err
		}
		if oldSecret, err = e.Store.ConnectionSecret(stored); err != nil {
			e.Log.Warn("Das Token-Secret der Verbindung ist nicht lesbar", "connection", id)
		}
	}
	c := &store.Connection{ID: id, Name: strings.TrimSpace(in.Name), TokenID: strings.TrimSpace(in.TokenID), TLSMode: "pin",
		Pool: strings.TrimSpace(in.Pool)}
	if in.TLSMode == "verify" {
		c.TLSMode = "verify"
	}
	typed := strings.TrimSpace(in.Secret)
	secret := cmp.Or(typed, oldSecret)

	wrong := map[string]string{}
	if c.Name == "" {
		wrong["name"] = "Bitte einen Namen angeben."
	}
	var err error
	if c.URL, err = proxmox.NormalizeURL(in.URL); err != nil {
		wrong["url"] = "Bitte eine gültige Adresse angeben, z. B. https://pve.example.com:8006"
	}
	if !tokenID.MatchString(c.TokenID) {
		wrong["token_id"] = "Format: benutzer@realm!tokenname, z. B. pk95proxapps@pve!deploy"
	}
	if secret == "" {
		wrong["token_secret"] = "Bitte das Token-Secret angeben."
	} else if id != 0 && c.URL != "" && c.URL != stored.URL && typed == "" {
		// never send the stored secret to another server
		wrong["token_secret"] = "Die Adresse hat sich geändert – bitte das Token-Secret erneut eingeben."
	}
	if c.Pool != "" && !poolName.MatchString(c.Pool) {
		wrong["pool"] = "Ungültiger Poolname (Buchstaben, Ziffern, . _ -)."
	}
	accepted := proxmox.NormalizeFingerprint(in.Fingerprint)
	if c.TLSMode == "pin" && len(accepted) != 64 {
		wrong["fingerprint"] = "Bitte den SHA-256-Fingerabdruck abrufen und bestätigen."
	}
	if len(wrong) > 0 {
		return nil, invalid(wrong)
	}

	if c.TLSMode == "pin" { // it still has to be the one the user accepted
		cert, err := e.Inspect(ctx, c.URL)
		if err != nil {
			return nil, upstream(err)
		}
		if proxmox.NormalizeFingerprint(cert.Fingerprint) != accepted {
			return nil, &CertificateChanged{Fetched: cert.Fingerprint}
		}
		c.Fingerprint, c.Pin = cert.Fingerprint, cert.Pin
	}
	client, err := e.connect(proxmox.Options{URL: c.URL, TokenID: c.TokenID, TokenSecret: secret, Verify: c.TLSMode == "verify",
		Pin: c.Pin, Timeout: 10 * time.Second})
	if err != nil {
		return nil, upstream(err)
	}
	info := &ServerInfo{Nodes: []string{}}
	if info.Version, err = client.Version(ctx); err != nil {
		return nil, upstream(err)
	}
	nodes, err := client.Nodes(ctx)
	if err != nil {
		return nil, upstream(err)
	}
	for _, n := range nodes {
		info.Nodes = append(info.Nodes, n.Node)
	}
	if c.Pool != "" && client.PoolExists(ctx, c.Pool) != nil {
		return nil, invalid(map[string]string{
			"pool": fmt.Sprintf("Den Pool „%s“ gibt es nicht oder der Token darf ihn nicht sehen (Pool.Audit).", c.Pool)})
	}
	if err := e.Store.SaveConnection(ctx, c, secret); err != nil {
		return nil, err
	}
	e.forgetIPs(c.ID)
	info.ID = c.ID
	return info, nil
}

// DeleteConnection deletes a connection no deployment is using right now.
func (e *Engine) DeleteConnection(ctx context.Context, id int64) error {
	ok, err := e.Store.DeleteConnection(ctx, id)
	if err == nil && !ok {
		return &Conflict{"Die Verbindung wird gerade von einem laufenden Deployment genutzt."}
	}
	return err
}

// Fingerprint reads the certificate a server shows.
func (e *Engine) Fingerprint(ctx context.Context, url string) (proxmox.Certificate, error) {
	c, err := e.Inspect(ctx, url)
	return c, upstream(err)
}

// Overview is how a server is doing.
type Overview struct {
	OK      bool
	Error   string
	Version string
	Nodes   []proxmox.Node
	Guests  int
}

// Overview asks a server; that it does not answer is no error.
func (e *Engine) Overview(ctx context.Context, c *store.Connection) Overview {
	out := Overview{Nodes: []proxmox.Node{}}
	client, err := e.client(c, 8*time.Second)
	if err == nil {
		var errs [3]error
		var guests []proxmox.Guest
		var nodes []proxmox.Node
		var wg sync.WaitGroup
		wg.Go(func() { out.Version, errs[0] = client.Version(ctx) })
		wg.Go(func() { nodes, errs[1] = client.Nodes(ctx) })
		wg.Go(func() { guests, errs[2] = client.Guests(ctx) })
		wg.Wait()
		if err = cmp.Or(errs[0], errs[1], errs[2]); err == nil {
			out.OK, out.Nodes = true, nodes
			for _, g := range guests {
				if !g.Template {
					out.Guests++
				}
			}
			return out
		}
	}
	out.Version, out.Error = "", upstream(err).Error()
	return out
}

// ---- network profiles ------------------------------------------------------------------------

// ProfileInput is the form of a network profile.
type ProfileInput struct {
	Name, Bridge, VLAN, CIDR, Gateway, DNS, SearchDomain, PoolStart, PoolEnd, VMIDPattern string
	Firewall, Default                                                                     bool
}

const wrongPattern = "Ungültiges Muster. Erlaubt: {vlan}, {o1}…{o4}, {o4:03}, Ziffern."

// SaveProfile checks a profile and saves it. id 0 = a new one.
func (e *Engine) SaveProfile(ctx context.Context, id int64, in ProfileInput) (*store.Profile, error) {
	for _, v := range []*string{&in.Name, &in.Bridge, &in.VLAN, &in.CIDR, &in.Gateway, &in.DNS, &in.SearchDomain, &in.PoolStart,
		&in.PoolEnd, &in.VMIDPattern} {
		*v = strings.TrimSpace(*v)
	}
	p := &store.Profile{ID: id, Name: in.Name, Bridge: in.Bridge, Gateway: in.Gateway, SearchDomain: in.SearchDomain,
		PoolStart: in.PoolStart, PoolEnd: in.PoolEnd, VMIDPattern: in.VMIDPattern, Firewall: in.Firewall, Default: in.Default}
	wrong := map[string]string{}
	if p.Name == "" {
		wrong["name"] = "Bitte einen Namen angeben."
	}
	if !netplan.ValidBridge(p.Bridge) {
		wrong["bridge"] = "Bitte eine Bridge angeben, z. B. vmbr0."
	}
	if in.VLAN != "" {
		n, ok := whole(in.VLAN)
		if !ok || n < 1 || n > 4094 {
			wrong["vlan"] = wrongVLAN
		} else {
			p.VLAN = n
		}
	}
	network, known := netplan.ParseNetwork(in.CIDR)
	if known {
		p.CIDR = network.String()
	} else {
		wrong["cidr"] = "Netz in CIDR-Schreibweise, z. B. 192.0.2.0/24."
	}
	for _, f := range []struct{ name, ip string }{{"gateway", p.Gateway}, {"pool_start", p.PoolStart}, {"pool_end", p.PoolEnd}} {
		switch {
		case f.ip == "":
		case !netplan.IsIPv4(f.ip):
			wrong[f.name] = wrongIP
		case known && !network.Has(f.ip):
			wrong[f.name] = fmt.Sprintf("Liegt nicht im Netz %s.", network)
		}
	}
	if wrong["pool_start"] == "" && wrong["pool_end"] == "" && p.PoolStart != "" && p.PoolEnd != "" && netplan.After(p.PoolStart, p.PoolEnd) {
		wrong["pool_end"] = "Das Ende muss nach dem Anfang liegen."
	}
	if dns, ok := netplan.DNSList(in.DNS); ok {
		p.DNS = strings.Join(dns, " ")
	} else {
		wrong["dns"] = wrongDNS
	}
	if p.SearchDomain != "" && !netplan.ValidHostname(p.SearchDomain) {
		wrong["searchdomain"] = "Keine gültige Domain."
	}
	if p.VMIDPattern != "" {
		sample := "198.51.100.10"
		if known {
			sample = network.First()
		}
		if netplan.VMID(p.VMIDPattern, sample, max(p.VLAN, 1)) == 0 {
			wrong["vmid_pattern"] = wrongPattern
		}
	}
	if len(wrong) > 0 {
		return nil, invalid(wrong)
	}
	return p, e.Store.SaveProfile(ctx, p)
}

// PreviewPattern shows what a pattern gives for an address of the network, "" without a pattern.
func PreviewPattern(text, cidr, poolStart, vlan string) string {
	if text = strings.TrimSpace(text); text == "" {
		return ""
	}
	ip := "198.51.100.89"
	if n, ok := netplan.ParseNetwork(cidr); ok {
		ip = n.First()
		if start := strings.TrimSpace(poolStart); netplan.IsIPv4(start) {
			ip = start
		}
	}
	id, err := strconv.Atoi(strings.TrimSpace(vlan))
	where := ip
	if err != nil || id < 0 {
		id = 0
	} else if id != 0 {
		where += fmt.Sprintf(" in VLAN %d", id)
	}
	if vmid := netplan.VMID(text, ip, id); vmid != 0 {
		return fmt.Sprintf("%s → VMID %d", where, vmid)
	}
	return "Ergibt mit " + where + " keine gültige VMID."
}

// ---- settings --------------------------------------------------------------------------------

// General is the settings page, Updating the form on the page of the updates.
type General struct {
	VMIDMin, VMIDMax             string
	VMIDPattern, Timezone        string
	DefaultTags                  string
	AptUpgrade, DestroyOnFailure bool
	AuthorizedKeys               string
}

type Updating struct {
	Enabled      bool
	Time         string
	Snapshot     bool
	AutoRollback bool
	Keep         string
}

// GeneralOf and UpdatingOf are the stored values as the forms show them.
func GeneralOf(v store.Settings) General {
	return General{strconv.Itoa(v.VMIDMin), strconv.Itoa(v.VMIDMax), v.VMIDPattern, v.Timezone, v.DefaultTags, v.AptUpgrade,
		v.DestroyOnFailure, v.AuthorizedKeys}
}

func UpdatingOf(v store.Settings) Updating {
	return Updating{v.AutoUpdateEnabled, v.AutoUpdateTime, v.SnapshotBeforeUpdate, v.AutoRollback, strconv.Itoa(v.KeepSnapshots)}
}

var (
	notInTags = regexp.MustCompile(`[^a-z0-9_;,\s+.-]`)
	clock     = regexp.MustCompile(`^([01]\d|2[0-3]):[0-5]\d$`)
)

// SaveSettings checks and saves the forms that are there (nil = not sent).
func (e *Engine) SaveSettings(ctx context.Context, g *General, u *Updating) (store.Settings, error) {
	v, err := e.Store.Settings(ctx)
	if err != nil {
		return v, err
	}
	wrong := map[string]string{}
	var keys []string
	if g != nil {
		low, ok := whole(g.VMIDMin)
		if !ok || low < 100 {
			wrong["vmid_min"] = "Mindestens 100."
		}
		top, isNumber := whole(g.VMIDMax)
		if !isNumber || ok && top < low || top > 999999999 {
			wrong["vmid_max"] = "Muss ≥ Minimum und ≤ 999999999 sein."
		}
		v.VMIDMin, v.VMIDMax, v.VMIDPattern = low, top, strings.TrimSpace(g.VMIDPattern)
		if v.VMIDPattern != "" && netplan.VMID(v.VMIDPattern, "198.51.100.55", 250) == 0 {
			wrong["vmid_pattern"] = wrongPattern
		}
		v.Timezone = cmp.Or(strings.TrimSpace(g.Timezone), "Europe/Berlin")
		if _, err := time.LoadLocation(v.Timezone); err != nil || v.Timezone == "Local" {
			wrong["timezone"] = "Unbekannte Zeitzone."
		}
		if !netplan.ValidSSHKeys(g.AuthorizedKeys, false) {
			wrong["authorized_keys"] = wrongKeys
		}
		v.DefaultTags = notInTags.ReplaceAllString(strings.ToLower(g.DefaultTags), "")
		v.AptUpgrade, v.DestroyOnFailure, v.AuthorizedKeys = g.AptUpgrade, g.DestroyOnFailure, g.AuthorizedKeys
		keys = append(keys, "vmid_min", "vmid_max", "vmid_pattern", "timezone", "default_tags", "apt_upgrade", "destroy_on_failure", "authorized_keys")
	}
	if u != nil {
		if !clock.MatchString(u.Time) {
			wrong["auto_update_time"] = "Uhrzeit im Format HH:MM, z. B. 03:00."
		}
		keep, ok := whole(u.Keep)
		if !ok || keep < 1 || keep > 20 {
			wrong["keep_snapshots"] = "Zwischen 1 und 20."
		}
		v.AutoUpdateEnabled, v.AutoUpdateTime, v.SnapshotBeforeUpdate, v.AutoRollback, v.KeepSnapshots = u.Enabled, u.Time, u.Snapshot, u.AutoRollback, keep
		keys = append(keys, "auto_update_enabled", "auto_update_time", "snapshot_before_update", "auto_rollback", "keep_snapshots")
	}
	if len(wrong) > 0 {
		return v, invalid(wrong)
	}
	return v, e.Store.SaveSettings(ctx, v, keys...)
}
