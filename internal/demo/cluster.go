package demo

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"pk95proxapps/internal/store"
)

const gib = 1 << 30

type m = map[string]any

// cluster is the API of the Proxmox cluster "Musterstadt": the nodes pve1 and pve2, some guests of others and
// a container for every app in the database that was rolled out. Only looking is possible.
type cluster struct{ store *store.Store }

// guest is a container or a machine of the cluster.
type guest struct {
	vmid             int
	name, kind, node string
	running          bool
	ip               string
	app              *store.Deployment // nil = not from ProxApps
}

// others are the guests ProxApps did not create.
var others = []guest{
	{100, "srv-dc01", "lxc", "pve1", true, "192.168.10.10", nil},
	{101, "srv-file01", "lxc", "pve1", true, "192.168.10.12", nil},
	{102, "pk95", "lxc", "pve1", true, "192.168.10.5", nil},
	{110, "backup", "lxc", "pve2", true, "192.168.10.21", nil},
	{111, "homeassistant", "qemu", "pve2", true, "192.168.10.60", nil},
	{112, "win-test", "qemu", "pve2", false, "192.168.10.30", nil},
	{113, "monitoring", "lxc", "pve2", true, "192.168.10.31", nil},
	{9000, "debian-13-vorlage", "qemu", "pve1", false, "", nil},
}

func answer(r *http.Request, status int, body any) *http.Response {
	raw, _ := json.Marshal(body) // only what stands here
	return &http.Response{StatusCode: status, Status: strconv.Itoa(status) + " " + http.StatusText(status), Proto: "HTTP/1.1", ProtoMajor: 1, ProtoMinor: 1,
		Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(string(raw))), ContentLength: int64(len(raw)), Request: r}
}

func (c *cluster) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.Body != nil {
		r.Body.Close()
	}
	path, ok := strings.CutPrefix(r.URL.Path, "/api2/json/")
	if !ok || r.Method != http.MethodGet {
		return answer(r, http.StatusNotImplemented, m{"data": nil, "message": errClosed.Error()}), nil
	}
	guests, err := c.guests(r.Context())
	if err != nil {
		return nil, err
	}
	status, data := look(guests, strings.Split(path, "/"), r.URL.Query().Get)
	if status != http.StatusOK {
		return answer(r, status, m{"data": nil, "message": data}), nil
	}
	return answer(r, status, m{"data": data}), nil
}

func (c *cluster) guests(ctx context.Context) ([]guest, error) {
	out := slices.Clone(others)
	rolledOut, _, err := c.store.Deployments(ctx, store.Success, 1, 0)
	if err != nil {
		return nil, err
	}
	for _, d := range rolledOut {
		out = append(out, guest{d.VMID, d.Hostname, "lxc", d.Node, true, d.IP, d})
	}
	slices.SortFunc(out, func(a, b guest) int { return a.vmid - b.vmid })
	return out, nil
}

// look answers a question: the data, or the message of an error.
func look(guests []guest, p []string, query func(string) string) (int, any) {
	none := func() (int, any) { return http.StatusNotImplemented, errClosed.Error() }
	switch path := strings.Join(p, "/"); {
	case path == "version":
		return 200, m{"version": "9.1.2", "release": "9.1", "repoid": "0c2d5a1b"}
	case path == "nodes":
		return 200, []m{
			{"node": "pve1", "status": "online", "type": "node", "id": "node/pve1", "cpu": 0.14, "maxcpu": 16, "mem": 64 * gib * 46 / 100, "maxmem": 64 * gib,
				"disk": 24 * gib, "maxdisk": 94 * gib, "uptime": 38*86400 + 7211, "level": ""},
			{"node": "pve2", "status": "online", "type": "node", "id": "node/pve2", "cpu": 0.09, "maxcpu": 12, "mem": 48 * gib * 41 / 100, "maxmem": 48 * gib,
				"disk": 19 * gib, "maxdisk": 94 * gib, "uptime": 38*86400 + 6544, "level": ""}}
	case path == "cluster/resources":
		out := []m{}
		for _, g := range guests {
			template := 0
			if g.vmid == 9000 {
				template = 1
			}
			out = append(out, m{"id": g.kind + "/" + strconv.Itoa(g.vmid), "vmid": g.vmid, "type": g.kind, "node": g.node, "name": g.name, "status": g.state(),
				"template": template, "maxmem": 2 * gib, "maxcpu": 2})
		}
		return 200, out
	case path == "cluster/nextid":
		used := func(id int) bool { return slices.ContainsFunc(guests, func(g guest) bool { return g.vmid == id }) }
		if asked := query("vmid"); asked != "" {
			id, _ := strconv.Atoi(asked)
			if used(id) {
				return 400, "VM " + asked + " already exists"
			}
			return 200, id
		}
		id := 200
		for used(id) {
			id++
		}
		return 200, id
	case len(p) < 3 || p[0] != "nodes":
		return none()
	}
	switch p := p[2:]; {
	case len(p) == 1 && p[0] == "storage" && query("content") == "vztmpl":
		return 200, []m{{"storage": "local", "type": "dir", "active": 1, "avail": 71 * gib, "total": 94 * gib},
			{"storage": "nas01-pve", "type": "nfs", "active": 1, "avail": 2210 * gib, "total": 3600 * gib}}
	case len(p) == 1 && p[0] == "storage":
		return 200, []m{{"storage": "local-zfs", "type": "zfspool", "active": 1, "avail": 612 * gib, "total": 860 * gib},
			{"storage": "nvme-thin", "type": "lvmthin", "active": 1, "avail": 1340 * gib, "total": 1800 * gib}}
	case len(p) == 1 && p[0] == "network":
		return 200, []m{{"iface": "vmbr0", "type": "bridge", "comments": "LAN 192.168.10.0/24", "cidr": "192.168.10.3/24", "bridge_vlan_aware": 1},
			{"iface": "vmbr1", "type": "bridge", "comments": "Storage (10 GbE)", "cidr": nil, "bridge_vlan_aware": 0}}
	case len(p) == 3 && p[0] == "storage" && p[2] == "content":
		return 200, []m{{"volid": p[1] + ":vztmpl/" + template, "size": 131498342, "content": "vztmpl", "format": "tzst"}}
	case len(p) == 1 && p[0] == "aplinfo":
		return 200, []m{{"template": "debian-13-standard_13.2-1_amd64.tar.zst", "os": "debian-13", "section": "system", "version": "13.2-1", "package": "debian-13-standard"}}
	case len(p) >= 3 && (p[0] == "lxc" || p[0] == "qemu"):
		id, _ := strconv.Atoi(p[1])
		if i := slices.IndexFunc(guests, func(g guest) bool { return g.vmid == id }); i >= 0 {
			if data := guests[i].look(strings.Join(p[2:], "/")); data != nil {
				return 200, data
			}
			return none()
		}
		return 500, "Configuration file '" + p[0] + "/" + p[1] + ".conf' does not exist"
	}
	return none()
}

func (g guest) state() string {
	if g.running {
		return "running"
	}
	return "stopped"
}

// look is what Proxmox tells about the guest, nil = not in the demo.
func (g guest) look(what string) any {
	memory := 2048
	if g.app != nil {
		memory = g.app.Spec.Int("memory")
	}
	memory <<= 20
	switch what {
	case "config":
		ip := "ip=dhcp"
		if g.ip != "" {
			ip = "ip=" + g.ip + "/24"
		}
		return m{"hostname": g.name, "name": g.name, "arch": "amd64", "ostype": "debian", "net0": "name=eth0,bridge=vmbr0,firewall=0," + ip + ",gw=192.168.10.1,type=veth", "onboot": 1}
	case "status/current":
		out := m{"vmid": g.vmid, "name": g.name, "status": g.state(), "uptime": 0, "cpu": 0, "cpus": 2, "mem": 0, "maxmem": memory}
		if g.running {
			out["uptime"], out["cpu"] = 3*86400+g.vmid*97, 0.01+float64(g.vmid%7)/100
			out["mem"] = int(float64(memory) * (0.18 + float64(g.vmid%5)/20))
		}
		return out
	case "interfaces":
		return []m{{"name": "lo", "inet": "127.0.0.1/8"}, {"name": "eth0", "inet": g.ip + "/24"}}
	}
	return nil
}
