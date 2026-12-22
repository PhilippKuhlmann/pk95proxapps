// Package proxmox is the client for the REST API of Proxmox VE, signed in with an API token.
package proxmox

import (
	"cmp"
	"context"
	"crypto/subtle"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"pk95proxapps/internal/doc"
)

// Error is an answer Proxmox refused, or no answer at all. The message is German and for the user.
type Error struct {
	Message string
	Status  int // HTTP status, 0 without an answer
	Errors  doc.Doc
	cause   error
}

func (e *Error) Error() string { return e.Message }
func (e *Error) Unwrap() error { return e.cause }

// Options describe a server.
type Options struct {
	URL, TokenID, TokenSecret string
	Verify                    bool   // check the certificate with the public CAs; otherwise the pin counts
	Pin                       string // "sha256//…"
	Timeout                   time.Duration
	PollInterval              time.Duration     // between two looks at a running task
	Transport                 http.RoundTripper // nil = the network; tests and the demo answer themselves
}

// Client talks to one server or cluster.
type Client struct {
	Base  string // https://host:port
	http  *http.Client
	token string
	poll  time.Duration
}

var validPin = regexp.MustCompile(`^sha256//[A-Za-z0-9+/]{43}=$`)

var errPin = errors.New("pin")

// New prepares a client, nothing is sent yet.
func New(o Options) (*Client, error) {
	base, err := NormalizeURL(o.URL)
	if err != nil {
		return nil, err
	}
	config := &tls.Config{}
	if !o.Verify {
		pin := strings.TrimSpace(o.Pin)
		if !validPin.MatchString(pin) {
			return nil, &Error{Message: "Kein gültiger TLS-Fingerabdruck hinterlegt."}
		}
		config.InsecureSkipVerify = true
		// runs in every handshake, also a resumed one, before a request is sent
		config.VerifyConnection = func(s tls.ConnectionState) error {
			if len(s.PeerCertificates) == 0 || subtle.ConstantTimeCompare([]byte(Pin(s.PeerCertificates[0])), []byte(pin)) != 1 {
				return errPin
			}
			return nil
		}
	}
	timeout := cmp.Or(o.Timeout, 30*time.Second)
	transport := o.Transport
	if transport == nil {
		t := http.DefaultTransport.(*http.Transport).Clone()
		t.TLSClientConfig = config
		t.DialContext = (&net.Dialer{Timeout: min(10*time.Second, timeout), KeepAlive: 30 * time.Second}).DialContext
		t.TLSHandshakeTimeout = min(10*time.Second, timeout)
		t.IdleConnTimeout = 15 * time.Second // clients are made anew for every request of a user
		t.MaxIdleConnsPerHost = 8
		transport = t
	}
	return &Client{
		Base:  base,
		token: "PVEAPIToken=" + strings.TrimSpace(o.TokenID) + "=" + strings.TrimSpace(o.TokenSecret),
		http: &http.Client{Timeout: timeout, Transport: transport,
			// the token must not travel to wherever an answer points
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }},
		poll: o.PollInterval,
	}, nil
}

// Params are the fields of a request. nil and "" are left out of a body, nil out of a query.
type Params map[string]any

func formValue(v any) string {
	if b, ok := v.(bool); ok && !b {
		return "0"
	}
	return doc.Text(v)
}

func (p Params) body() url.Values {
	out := url.Values{}
	for k, v := range p {
		if v != nil && v != "" {
			out.Set(k, formValue(v))
		}
	}
	return out
}

func (p Params) query() url.Values {
	out := url.Values{}
	for k, v := range p {
		if v != nil {
			out.Set(k, formValue(v))
		}
	}
	return out
}

// Do sends a request and decodes "data" of the answer into dst (nil = not needed). For POST and PUT the
// params are the body, else the query.
func (c *Client) Do(ctx context.Context, method, path string, p Params, dst any) error {
	target := c.Base + "/api2/json" + path
	var body io.Reader
	if method == http.MethodPost || method == http.MethodPut {
		body = strings.NewReader(p.body().Encode())
	} else if q := p.query(); len(q) > 0 {
		target += "?" + q.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, method, target, body)
	if err != nil {
		return &Error{Message: "Ungültige Adresse.", cause: err}
	}
	req.Header.Set("Authorization", c.token)
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return c.noAnswer(ctx, err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 64<<20))
	if err != nil {
		return c.noAnswer(ctx, err)
	}
	if resp.StatusCode == http.StatusUnauthorized {
		return &Error{Message: "Anmeldung fehlgeschlagen: Token-ID oder Secret ist falsch.", Status: 401}
	}
	if resp.StatusCode >= 300 {
		return refused(method, path, resp, raw)
	}
	if dst == nil {
		return nil
	}
	var answer struct {
		Data json.RawMessage `json:"data"`
	}
	if json.Unmarshal(raw, &answer) != nil {
		return &Error{Message: fmt.Sprintf("Proxmox-API %s %s: Die Antwort ist nicht lesbar.", method, path), Status: resp.StatusCode}
	}
	if len(answer.Data) == 0 || string(answer.Data) == "null" {
		return nil
	}
	if err := json.Unmarshal(answer.Data, dst); err != nil {
		return &Error{Message: fmt.Sprintf("Proxmox-API %s %s: Die Antwort ist nicht lesbar.", method, path), Status: resp.StatusCode, cause: err}
	}
	return nil
}

func (c *Client) noAnswer(ctx context.Context, err error) error {
	switch why := reason(err); {
	case errors.Is(err, errPin):
		return &Error{Message: "Der TLS-Fingerabdruck des Servers stimmt nicht mit dem gespeicherten überein.", cause: err}
	case errors.Is(ctx.Err(), context.Canceled):
		return ctx.Err()
	case why == "Zeitüberschreitung":
		return &Error{Message: "Zeitüberschreitung bei " + c.Base, cause: err}
	default:
		return &Error{Message: "Verbindung zu " + c.Base + " fehlgeschlagen: " + why, cause: err}
	}
}

func refused(method, path string, resp *http.Response, raw []byte) error {
	answer, _ := doc.Parse(raw)
	e := &Error{Status: resp.StatusCode, Errors: answer.Sub("errors")}
	// Proxmox puts its reason into the status line
	_, text, _ := strings.Cut(resp.Status, " ")
	text = cmp.Or(strings.TrimSpace(text), "Fehler")
	var details []string
	for k := range e.Errors {
		details = append(details, k+": "+strings.TrimSpace(e.Errors.Str(k)))
	}
	slices.Sort(details)
	if len(details) > 0 {
		text += ": " + strings.Join(details, "; ")
	} else if m := strings.TrimSpace(answer.Str("message")); m != "" {
		text += ": " + m
	}
	e.Message = fmt.Sprintf("Proxmox-API %s %s → %d %s", method, path, e.Status, text)
	return e
}

func (c *Client) get(ctx context.Context, path string, p Params, dst any) error {
	return c.Do(ctx, http.MethodGet, path, p, dst)
}

// ---- server and cluster ----------------------------------------------------------------------

// Version is the version of Proxmox VE, "9.1".
func (c *Client) Version(ctx context.Context) (string, error) {
	var d doc.Doc
	err := c.get(ctx, "/version", nil, &d)
	return d.Str("version"), err
}

type Node struct {
	Node   string   `json:"node"`
	Status string   `json:"status"`
	MaxCPU *float64 `json:"maxcpu"`
	CPU    *float64 `json:"cpu"`
	MaxMem *float64 `json:"maxmem"`
	Mem    *float64 `json:"mem"`
}

// Nodes are the servers of the cluster by name.
func (c *Client) Nodes(ctx context.Context) ([]Node, error) {
	var list []doc.Doc
	if err := c.get(ctx, "/nodes", nil, &list); err != nil {
		return nil, err
	}
	out := make([]Node, 0, len(list))
	for _, d := range list {
		out = append(out, Node{d.Str("node"), d.Str("status"), d.Float("maxcpu"), d.Float("cpu"), d.Float("maxmem"), d.Float("mem")})
	}
	slices.SortFunc(out, func(a, b Node) int { return strings.Compare(a.Node, b.Node) })
	return out, nil
}

type Guest struct {
	VMID             int
	Node, Type, Name string // Type: lxc or qemu
	Template         bool
}

// Guests are all containers and machines of the cluster.
func (c *Client) Guests(ctx context.Context) ([]Guest, error) {
	var list []doc.Doc
	if err := c.get(ctx, "/cluster/resources", Params{"type": "vm"}, &list); err != nil {
		return nil, err
	}
	out := make([]Guest, 0, len(list))
	for _, d := range list {
		out = append(out, Guest{d.Int("vmid"), d.Str("node"), d.Str("type"), d.Str("name"), d.Bool("template")})
	}
	return out, nil
}

// VMIDFree asks whether no guest has the number.
func (c *Client) VMIDFree(ctx context.Context, vmid int) (bool, error) {
	err := c.get(ctx, "/cluster/nextid", Params{"vmid": vmid}, nil)
	var refused *Error
	if errors.As(err, &refused) && refused.Status == http.StatusBadRequest {
		return false, nil
	}
	return err == nil, err
}

// NextVMID is the number Proxmox suggests.
func (c *Client) NextVMID(ctx context.Context) (int, error) {
	var raw json.RawMessage
	if err := c.get(ctx, "/cluster/nextid", nil, &raw); err != nil {
		return 0, err
	}
	return strconv.Atoi(strings.Trim(string(raw), `"`))
}

// PoolExists asks whether the token sees the pool.
func (c *Client) PoolExists(ctx context.Context, pool string) error {
	return c.get(ctx, "/pools/"+q(pool), nil, nil)
}

// ---- a node ----------------------------------------------------------------------------------

type Storage struct {
	Storage string   `json:"storage"`
	Type    string   `json:"type"`
	Avail   *float64 `json:"avail"`
	Total   *float64 `json:"total"`
}

// Storages are the active storages of a node for a kind of content ("rootdir", "vztmpl").
func (c *Client) Storages(ctx context.Context, node, content string) ([]Storage, error) {
	var list []doc.Doc
	if err := c.get(ctx, "/nodes/"+q(node)+"/storage", Params{"content": content, "enabled": 1}, &list); err != nil {
		return nil, err
	}
	out := make([]Storage, 0, len(list))
	for _, d := range list {
		if d.BoolOr("active", true) {
			out = append(out, Storage{d.Str("storage"), d.Str("type"), d.Float("avail"), d.Float("total")})
		}
	}
	slices.SortFunc(out, func(a, b Storage) int { return strings.Compare(a.Storage, b.Storage) })
	return out, nil
}

type Bridge struct {
	Iface     string  `json:"iface"`
	Comments  string  `json:"comments"`
	CIDR      *string `json:"cidr"`
	VLANAware bool    `json:"vlan_aware"`
}

func (c *Client) Bridges(ctx context.Context, node string) ([]Bridge, error) {
	var list []doc.Doc
	if err := c.get(ctx, "/nodes/"+q(node)+"/network", Params{"type": "any_bridge"}, &list); err != nil {
		return nil, err
	}
	out := make([]Bridge, 0, len(list))
	for _, d := range list {
		b := Bridge{Iface: d.Str("iface"), Comments: strings.TrimSpace(d.Str("comments")), VLANAware: d.Bool("bridge_vlan_aware")}
		if cidr := d.Str("cidr"); cidr != "" {
			b.CIDR = &cidr
		}
		out = append(out, b)
	}
	slices.SortFunc(out, func(a, b Bridge) int { return strings.Compare(a.Iface, b.Iface) })
	return out, nil
}

// TemplateFile is a container template on a storage.
type TemplateFile struct {
	VolID string
	Size  *float64
}

func (c *Client) TemplateFiles(ctx context.Context, node, storage string) ([]TemplateFile, error) {
	var list []doc.Doc
	if err := c.get(ctx, "/nodes/"+q(node)+"/storage/"+q(storage)+"/content", Params{"content": "vztmpl"}, &list); err != nil {
		return nil, err
	}
	out := make([]TemplateFile, 0, len(list))
	for _, d := range list {
		out = append(out, TemplateFile{d.Str("volid"), d.Float("size")})
	}
	return out, nil
}

// Appliances are the templates a node can download.
func (c *Client) Appliances(ctx context.Context, node string) ([]doc.Doc, error) {
	var list []doc.Doc
	err := c.get(ctx, "/nodes/"+q(node)+"/aplinfo", nil, &list)
	return list, err
}

// task sends a request whose answer is the id of a task.
func (c *Client) task(ctx context.Context, method, path string, p Params) (string, error) {
	var upid string
	err := c.Do(ctx, method, path, p, &upid)
	return upid, err
}

func (c *Client) DownloadTemplate(ctx context.Context, node, storage, template string) (string, error) {
	return c.task(ctx, http.MethodPost, "/nodes/"+q(node)+"/aplinfo", Params{"storage": storage, "template": template})
}

// ---- containers ------------------------------------------------------------------------------

func lxc(node string, vmid int) string { return "/nodes/" + q(node) + "/lxc/" + strconv.Itoa(vmid) }

func (c *Client) CreateLXC(ctx context.Context, node string, p Params) (string, error) {
	return c.task(ctx, http.MethodPost, "/nodes/"+q(node)+"/lxc", p)
}

func (c *Client) LXCConfig(ctx context.Context, node string, vmid int) (doc.Doc, error) {
	var d doc.Doc
	err := c.get(ctx, lxc(node, vmid)+"/config", nil, &d)
	return d, err
}

func (c *Client) SetLXCConfig(ctx context.Context, node string, vmid int, p Params) error {
	return c.Do(ctx, http.MethodPut, lxc(node, vmid)+"/config", p, nil)
}

func (c *Client) QEMUConfig(ctx context.Context, node string, vmid int) (doc.Doc, error) {
	var d doc.Doc
	err := c.get(ctx, "/nodes/"+q(node)+"/qemu/"+strconv.Itoa(vmid)+"/config", nil, &d)
	return d, err
}

func (c *Client) LXCStatus(ctx context.Context, node string, vmid int) (doc.Doc, error) {
	var d doc.Doc
	err := c.get(ctx, lxc(node, vmid)+"/status/current", nil, &d)
	return d, err
}

type Interface struct{ Name, Inet string }

func (c *Client) LXCInterfaces(ctx context.Context, node string, vmid int) ([]Interface, error) {
	var list []doc.Doc
	if err := c.get(ctx, lxc(node, vmid)+"/interfaces", nil, &list); err != nil {
		return nil, err
	}
	out := make([]Interface, 0, len(list))
	for _, d := range list {
		out = append(out, Interface{d.Str("name"), d.Str("inet")})
	}
	return out, nil
}

// Actions of a container.
var Actions = []string{"start", "shutdown", "stop", "reboot"}

func (c *Client) LXCAction(ctx context.Context, node string, vmid int, action string) (string, error) {
	if !slices.Contains(Actions, action) {
		return "", fmt.Errorf("unbekannte Aktion %q", action)
	}
	return c.task(ctx, http.MethodPost, lxc(node, vmid)+"/status/"+action, nil)
}

func (c *Client) DestroyLXC(ctx context.Context, node string, vmid int) (string, error) {
	return c.task(ctx, http.MethodDelete, lxc(node, vmid), Params{"purge": 1, "destroy-unreferenced-disks": 1, "force": 1})
}

func (c *Client) Snapshot(ctx context.Context, node string, vmid int, name, description string) (string, error) {
	return c.task(ctx, http.MethodPost, lxc(node, vmid)+"/snapshot", Params{"snapname": name, "description": description})
}

// Snapshots are the names of a container's snapshots.
func (c *Client) Snapshots(ctx context.Context, node string, vmid int) ([]string, error) {
	var list []doc.Doc
	if err := c.get(ctx, lxc(node, vmid)+"/snapshot", nil, &list); err != nil {
		return nil, err
	}
	var out []string
	for _, d := range list {
		out = append(out, d.Str("name"))
	}
	return out, nil
}

// Rollback also starts the container again.
func (c *Client) Rollback(ctx context.Context, node string, vmid int, name string) (string, error) {
	return c.task(ctx, http.MethodPost, lxc(node, vmid)+"/snapshot/"+q(name)+"/rollback", Params{"start": true})
}

func (c *Client) DeleteSnapshot(ctx context.Context, node string, vmid int, name string) (string, error) {
	return c.task(ctx, http.MethodDelete, lxc(node, vmid)+"/snapshot/"+q(name), nil)
}

// ---- tasks -----------------------------------------------------------------------------------

// Result is how a task ended.
type Result struct {
	OK   bool
	Exit string // "OK", or what Proxmox says
}

// Wait polls a task until it has ended and hands on new lines of its log. After timeout the result is
// "Zeitüberschreitung"; the end of ctx is an error.
func (c *Client) Wait(ctx context.Context, upid string, timeout time.Duration, onLine func(string)) (Result, error) {
	var node string
	if parts := strings.Split(upid, ":"); len(parts) > 1 {
		node = parts[1]
	}
	base := "/nodes/" + q(node) + "/tasks/" + q(upid)
	until := time.Now().Add(timeout)
	seen := 0
	for {
		var status doc.Doc
		if err := c.get(ctx, base+"/status", nil, &status); err != nil {
			// The task runs on: a look that failed on the way says nothing about it.
			if !passing(err) || time.Now().After(until) {
				return Result{}, err
			}
			select {
			case <-ctx.Done():
				return Result{}, ctx.Err()
			case <-time.After(c.poll):
			}
			continue
		}
		var lines []doc.Doc
		if err := c.get(ctx, base+"/log", Params{"start": seen, "limit": 500}, &lines); err == nil {
			for _, l := range lines {
				n, text := l.Int("n"), l.Str("t")
				if n <= seen {
					continue
				}
				seen = n
				if text != "" && text != "no content" && onLine != nil {
					onLine(text)
				}
			}
		}
		if status.Str("status") == "stopped" {
			exit := status.Str("exitstatus")
			return Result{OK: exit == "OK" || strings.HasPrefix(exit, "WARNINGS"), Exit: exit}, nil
		}
		if time.Now().After(until) {
			return Result{Exit: "Zeitüberschreitung"}, nil
		}
		select {
		case <-ctx.Done():
			return Result{}, ctx.Err()
		case <-time.After(c.poll):
		}
	}
}

// ---- helpers ---------------------------------------------------------------------------------

// passing says whether an error may go away by itself: no answer, or the server is busy or broke for a moment.
// A wrong certificate or a refusal stays.
func passing(err error) bool {
	var e *Error
	if !errors.As(err, &e) || errors.Is(err, errPin) {
		return false
	}
	return e.Status == 0 || e.Status == http.StatusTooManyRequests || e.Status >= 500
}

func q(v string) string { return url.PathEscape(v) }

// ParseKV reads property strings of Proxmox such as "name=eth0,bridge=vmbr0,ip=…".
func ParseKV(v string) map[string]string {
	out := map[string]string{}
	for part := range strings.SplitSeq(v, ",") {
		if k, value, ok := strings.Cut(part, "="); ok {
			out[strings.TrimSpace(k)] = strings.TrimSpace(value)
		}
	}
	return out
}
