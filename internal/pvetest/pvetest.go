// Package pvetest is a small Proxmox cluster for tests: nothing leaves the program.
package pvetest

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
)

// Request is what a test sees of a call.
type Request struct {
	Method, Host, Path string // Path without /api2/json, decoded
	Query, Body        url.Values
	Header             http.Header
	RawBody            string
}

// Answer is an answer that is more than "data".
type Answer struct {
	Status int
	Body   string
	Err    error // no answer at all
}

// Handler answers a call; the result becomes "data", unless it is an Answer.
type Handler func(Request) any

type M = map[string]any

// Cluster answers for the host pve.test: node pve1 is online, pve2 is not, and there are the guests 101
// "dns" (container, 192.0.2.20), 102 "vm" (machine, 192.0.2.21) and the template 900.
type Cluster struct {
	mu     sync.Mutex
	routes map[string]any
	calls  []Request
}

func New() *Cluster {
	return &Cluster{routes: map[string]any{
		"GET /version": M{"version": "9.0.3", "release": "9.0"},
		"GET /nodes": []M{
			{"node": "pve2", "status": "offline", "maxcpu": 4, "cpu": 0, "maxmem": 1, "mem": 0},
			{"node": "pve1", "status": "online", "maxcpu": 8, "cpu": 0.1, "maxmem": 2, "mem": 1}},
		"GET /nodes/pve1/storage?content=rootdir": []M{
			{"storage": "local-lvm", "type": "lvmthin", "active": 1, "avail": 10, "total": 20}, {"storage": "broken", "type": "dir", "active": 0}},
		"GET /nodes/pve1/storage?content=vztmpl": []M{{"storage": "local", "type": "dir", "active": 1}},
		"GET /nodes/pve1/network":                []M{{"iface": "vmbr1", "comments": "LAN\n", "bridge_vlan_aware": 1}, {"iface": "vmbr0", "cidr": "192.0.2.10/24"}},
		"GET /cluster/resources": []M{
			{"vmid": 101, "node": "pve1", "type": "lxc", "name": "dns", "status": "running", "template": 0},
			{"vmid": 102, "node": "pve1", "type": "qemu", "name": "vm", "status": "running"},
			{"vmid": 900, "node": "pve1", "type": "lxc", "name": "tpl", "template": 1}},
		"GET /nodes/pve1/lxc/101/config":  M{"hostname": "dns", "net0": "name=eth0,bridge=vmbr0,ip=192.0.2.20/24,gw=192.0.2.1", "net1": "name=eth1,bridge=vmbr0,ip=dhcp"},
		"GET /nodes/pve1/qemu/102/config": M{"ipconfig0": "ip=192.0.2.21/24,gw=192.0.2.1"},
		"GET /cluster/nextid": Handler(func(r Request) any {
			switch id := r.Query.Get("vmid"); id {
			case "":
				return "103"
			case "101", "102", "900":
				return Answer{Status: 400, Body: `{"data":null,"errors":{"vmid":"VM ` + id + ` already exists"}}`}
			default:
				return id
			}
		}),
	}}
}

// Set changes what a call gets: "GET /version", with "?content=…" for one kind of storage.
func (c *Cluster) Set(route string, v any) {
	if f, ok := v.(func(Request) any); ok {
		v = Handler(f)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.routes[route] = v
}

// Task makes a call start a task that has already ended with exit; it logs lines.
func (c *Cluster) Task(route, upid, exit string, lines ...string) {
	c.Set(route, upid)
	log := []M{}
	for i, l := range lines {
		log = append(log, M{"n": i + 1, "t": l})
	}
	node := strings.Split(upid, ":")[1]
	c.Set("GET /nodes/"+node+"/tasks/"+upid+"/status", M{"status": "stopped", "exitstatus": exit})
	c.Set("GET /nodes/"+node+"/tasks/"+upid+"/log", log)
}

// Calls are the calls so far that start with prefix: "POST /nodes".
func (c *Cluster) Calls(prefix string) []Request {
	c.mu.Lock()
	defer c.mu.Unlock()
	var out []Request
	for _, r := range c.calls {
		if strings.HasPrefix(r.Method+" "+r.Path, prefix) {
			out = append(out, r)
		}
	}
	return out
}

// RoundTrip makes the cluster the network of a client.
func (c *Cluster) RoundTrip(req *http.Request) (*http.Response, error) {
	r := Request{Method: req.Method, Host: req.URL.Host, Path: strings.TrimPrefix(req.URL.Path, "/api2/json"), Query: req.URL.Query(), Header: req.Header}
	if req.Body != nil {
		raw, err := io.ReadAll(req.Body)
		if err != nil {
			return nil, err
		}
		r.RawBody = string(raw)
		r.Body, _ = url.ParseQuery(r.RawBody)
	}
	key := r.Method + " " + r.Path
	c.mu.Lock()
	c.calls = append(c.calls, r)
	v, found := c.routes[key+"?content="+r.Query.Get("content")]
	if !found {
		v, found = c.routes[key]
	}
	if all, ok := c.routes["*"]; ok {
		v, found = all, true
	}
	c.mu.Unlock()
	if req.Context().Err() != nil {
		return nil, req.Context().Err()
	}
	if f, ok := v.(Handler); ok {
		v = f(r) // without the lock: it may change routes
	}
	answer := Answer{Status: 501, Body: `{"data":null}`}
	if a, ok := v.(Answer); ok {
		answer = a
	} else if found && req.URL.Hostname() == "pve.test" {
		raw, err := json.Marshal(M{"data": v})
		if err != nil {
			return nil, err
		}
		answer = Answer{Status: 200, Body: string(raw)}
	}
	if answer.Err != nil {
		return nil, answer.Err
	}
	return &http.Response{StatusCode: answer.Status, Status: fmt.Sprintf("%d %s", answer.Status, http.StatusText(answer.Status)),
		Header: http.Header{}, Body: io.NopCloser(bytes.NewBufferString(answer.Body)), Request: req}, nil
}
