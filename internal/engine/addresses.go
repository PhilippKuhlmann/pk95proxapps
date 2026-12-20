package engine

import (
	"context"
	"fmt"
	"regexp"
	"strings"
	"sync"
	"time"

	"pk95proxapps/internal/doc"
	"pk95proxapps/internal/netplan"
	"pk95proxapps/internal/proxmox"
	"pk95proxapps/internal/store"
)

// usedIPs says who has an address: "101 dns".
type usedIPs struct {
	owner map[string]string
	until time.Time
}

const (
	usedIPsFor  = 20 * time.Second
	atOnce      = 8  // requests to Proxmox for the configurations of the guests
	maxPings    = 16 // hosts asked while looking for a free address
	pingsAtOnce = 4
)

var (
	lxcNet   = regexp.MustCompile(`^net\d+$`)
	cloudNet = regexp.MustCompile(`^ipconfig\d+$`)
)

// usedIPs collects the addresses in the configurations of all guests and of the deployments that are
// running. fresh = not from the last seconds.
func (e *Engine) usedIPs(ctx context.Context, c *proxmox.Client, connection int64, fresh bool) (map[string]string, error) {
	e.used.Lock()
	known := e.used.byConnection[connection]
	e.used.Unlock()
	if !fresh && time.Now().Before(known.until) {
		return known.owner, nil
	}
	guests, err := c.Guests(ctx)
	if err != nil {
		return nil, err
	}
	configs := make([]doc.Doc, len(guests))
	var wg sync.WaitGroup
	slots := make(chan struct{}, atOnce)
	for i, g := range guests {
		if g.Template {
			continue
		}
		slots <- struct{}{}
		wg.Go(func() {
			defer func() { <-slots }()
			// a guest that cannot be read is left out
			if g.Type == "lxc" {
				configs[i], _ = c.LXCConfig(ctx, g.Node, g.VMID)
			} else {
				configs[i], _ = c.QEMUConfig(ctx, g.Node, g.VMID)
			}
		})
	}
	wg.Wait()
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	owner := map[string]string{}
	for i, g := range guests {
		keys := cloudNet
		if g.Type == "lxc" {
			keys = lxcNet
		}
		for key := range configs[i] {
			if !keys.MatchString(key) {
				continue
			}
			switch ip := proxmox.ParseKV(configs[i].Str(key))["ip"]; ip {
			case "", "dhcp", "manual", "auto":
			default:
				owner[bare(ip)] = strings.TrimSpace(fmt.Sprintf("%d %s", g.VMID, g.Name))
			}
		}
	}
	// deployments that are still being created are not in Proxmox yet
	reserved, err := e.Store.Reserved(ctx)
	if err != nil {
		return nil, err
	}
	for _, r := range reserved {
		if ip := bare(r.IP); r.ConnectionID == connection && ip != "" && owner[ip] == "" {
			owner[ip] = fmt.Sprintf("%d %s (in Arbeit)", r.VMID, r.Hostname)
		}
	}
	e.used.Lock()
	e.used.byConnection[connection] = usedIPs{owner, time.Now().Add(usedIPsFor)}
	e.used.Unlock()
	return owner, nil
}

// forgetIPs drops what is known about a connection: something changed.
func (e *Engine) forgetIPs(connection int64) {
	e.used.Lock()
	defer e.used.Unlock()
	delete(e.used.byConnection, connection)
}

func bare(ip string) string {
	ip, _, _ = strings.Cut(ip, "/")
	return strings.TrimSpace(ip)
}

// pattern is the VMID pattern that applies: that of the profile, else the one from the settings
// ("{o3}{o4:03}": 198.51.100.55 → 100055). "" = none.
func pattern(p *store.Profile, v store.Settings) string {
	if p != nil && strings.TrimSpace(p.VMIDPattern) != "" {
		return strings.TrimSpace(p.VMIDPattern)
	}
	return strings.TrimSpace(v.VMIDPattern)
}

// vlanOf is the VLAN for the pattern: that of the profile, else the one in the form.
func vlanOf(p *store.Profile, vlan int) int {
	if p != nil && p.VLAN != 0 {
		return p.VLAN
	}
	return vlan
}

// suggestIP finds a free address in the pool of a profile, "" when there is none.
func (e *Engine) suggestIP(ctx context.Context, c *proxmox.Client, connection int64, p *store.Profile, v store.Settings) (string, error) {
	used, err := e.usedIPs(ctx, c, connection, false)
	if err != nil {
		return "", err
	}
	guests, err := c.Guests(ctx)
	if err != nil {
		return "", err
	}
	taken := map[int]bool{}
	for _, g := range guests {
		taken[g.VMID] = true
	}
	network, ok := netplan.ParseNetwork(p.CIDR)
	if !ok {
		return "", nil
	}
	var free []string // candidates nobody asked yet
	asked := 0
	first := func() string {
		answers := make([]bool, len(free))
		var wg sync.WaitGroup
		for i, ip := range free {
			wg.Go(func() { answers[i] = e.Ping(ctx, ip) })
		}
		wg.Wait()
		for i, ip := range free {
			if !answers[i] {
				return ip
			}
		}
		free = free[:0]
		return ""
	}
	for ip := range network.Pool(p.PoolStart, p.PoolEnd) {
		if used[ip] != "" || ip == p.Gateway {
			continue
		}
		if vmid := netplan.VMID(pattern(p, v), ip, p.VLAN); vmid != 0 && taken[vmid] {
			continue
		}
		if asked >= maxPings {
			return ip, nil
		}
		free, asked = append(free, ip), asked+1
		if len(free) == pingsAtOnce || asked == 1 || asked == maxPings {
			if ip := first(); ip != "" {
				return ip, ctx.Err()
			}
		}
	}
	return first(), ctx.Err()
}

// suggestVMID derives the number from the address, or takes the first free one of the range.
func (e *Engine) suggestVMID(ctx context.Context, c *proxmox.Client, p *store.Profile, v store.Settings, ip string, vlan int) (int, error) {
	if ip != "" {
		if vmid := netplan.VMID(pattern(p, v), ip, vlanOf(p, vlan)); vmid != 0 {
			return vmid, nil
		}
	}
	guests, err := c.Guests(ctx)
	if err != nil {
		return 0, err
	}
	reserved, err := e.Store.Reserved(ctx)
	if err != nil {
		return 0, err
	}
	taken := map[int]bool{}
	for _, g := range guests {
		taken[g.VMID] = true
	}
	for _, r := range reserved {
		taken[r.VMID] = true
	}
	for vmid := max(v.VMIDMin, 100); vmid <= v.VMIDMax; vmid++ {
		if !taken[vmid] {
			return vmid, nil
		}
	}
	return c.NextVMID(ctx)
}

// vmidError says why a number does not fit the address, "" when it does or no pattern applies.
func vmidError(p *store.Profile, v store.Settings, ip string, vmid, vlan int) string {
	text := pattern(p, v)
	if text == "" {
		return ""
	}
	switch want := netplan.VMID(text, ip, vlanOf(p, vlan)); want {
	case vmid:
		return ""
	case 0:
		return fmt.Sprintf("Aus der IP %s ergibt das Muster %s keine gültige VMID.", ip, text)
	default:
		return fmt.Sprintf("Die VMID muss %d sein (passend zur IP %s).", want, ip)
	}
}
