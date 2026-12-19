// Package engine holds what PK95 ProxApps does: the rules of its forms, deployments, updates and the
// containers. The own interface and the API for PK95 Core both use it, so they behave the same.
package engine

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"os/exec"
	"sync"
	"time"

	"pk95proxapps/internal/catalog"
	"pk95proxapps/internal/config"
	"pk95proxapps/internal/jobs"
	"pk95proxapps/internal/netplan"
	"pk95proxapps/internal/proxmox"
	"pk95proxapps/internal/remote"
	"pk95proxapps/internal/store"
)

// Invalid is input that was refused. Fields has the text for each field.
type Invalid struct {
	Message string
	Fields  map[string]string
}

func (e *Invalid) Error() string { return e.Message }

const checkFields = "Bitte die rot markierten Felder prüfen."

func invalid(fields map[string]string) error {
	if len(fields) == 0 {
		return nil
	}
	return &Invalid{Message: checkFields, Fields: fields}
}

// Conflict says that something is not possible right now.
type Conflict struct{ Message string }

func (e *Conflict) Error() string { return e.Message }

// Upstream says that Proxmox or a container gave an error or no answer.
type Upstream struct {
	Message string
	Fields  map[string]string // what was wrong with the input besides
	cause   error
}

func (e *Upstream) Error() string { return e.Message }
func (e *Upstream) Unwrap() error { return e.cause }

// FromProxmox marks an error of the client for Proxmox as such.
func FromProxmox(err error) error { return upstream(err) }

// upstream marks an error of the client; others stay what they are.
func upstream(err error) error {
	var known *Upstream
	if errors.As(err, &known) {
		return err
	}
	var p *proxmox.Error
	if errors.As(err, &p) {
		return &Upstream{Message: p.Message, cause: err}
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return &Upstream{Message: "Zeitüberschreitung bei der Abfrage von Proxmox", cause: err}
	}
	return err
}

type Engine struct {
	Store   *store.Store
	Jobs    *jobs.Queue
	Catalog *catalog.Catalog
	Config  *config.Config
	Key     *DeployerKey
	Log     *slog.Logger

	// What goes out of the program; tests and the demo answer themselves.
	Transport http.RoundTripper                                                  // to Proxmox, nil = the network
	Inspect   func(ctx context.Context, url string) (proxmox.Certificate, error) // certificate of a server
	Ping      func(ctx context.Context, ip string) bool                          // whether a host answers
	HTTP      *http.Client                                                       // to Core and for the versions of the apps
	SSH       func(ctx context.Context, t remote.Target) (remote.Machine, error) // to the containers
	Probe     *http.Client                                                       // whether an app answers
	Dial      func(ctx context.Context, address string) error                    // whether a port is open

	Base string // script that prepares a new container, unless the configuration names another one

	used struct {
		sync.Mutex
		byConnection map[int64]usedIPs
	}
	context struct {
		sync.Mutex
		value CoreContext
		until time.Time
	}
	acting struct { // what a container is doing for the user right now, by deployment
		sync.Mutex
		name map[int64]string
	}
	background sync.WaitGroup
}

// New prepares the engine; its jobs run only after Jobs.Start.
func New(s *store.Store, q *jobs.Queue, c *catalog.Catalog, cfg *config.Config, log *slog.Logger) *Engine {
	e := &Engine{Store: s, Jobs: q, Catalog: c, Config: cfg, Key: &DeployerKey{Path: cfg.SSHKey}, Log: log,
		Inspect: proxmox.Inspect, Ping: ping,
		HTTP: &http.Client{Timeout: 10 * time.Second}, SSH: remote.Connect, Probe: probe(), Dial: dial}
	e.used.byConnection, e.acting.name = map[int64]usedIPs{}, map[int64]string{}
	e.handlers()
	return e
}

// Wait waits for work that outlived its request.
func (e *Engine) Wait() { e.background.Wait() }

// client talks to the server of a connection.
func (e *Engine) client(c *store.Connection, timeout time.Duration) (*proxmox.Client, error) {
	secret, err := e.Store.ConnectionSecret(c)
	if err != nil {
		return nil, &Upstream{Message: "Das Token-Secret der Verbindung ist nicht lesbar.", cause: err}
	}
	return e.connect(proxmox.Options{URL: c.URL, TokenID: c.TokenID, TokenSecret: secret, Verify: c.TLSMode == "verify", Pin: c.Pin, Timeout: timeout})
}

func (e *Engine) connect(o proxmox.Options) (*proxmox.Client, error) {
	o.PollInterval, o.Transport = e.Config.PollInterval, e.Transport
	return proxmox.New(o)
}

// connection finds a connection, nil when there is none.
func (e *Engine) connection(ctx context.Context, id int64) (*store.Connection, error) {
	if id == 0 {
		return nil, nil
	}
	c, err := e.Store.Connection(ctx, id)
	if errors.Is(err, store.ErrNotFound) {
		return nil, nil
	}
	return c, err
}

func (e *Engine) profile(ctx context.Context, id int64) (*store.Profile, error) {
	if id == 0 {
		return nil, nil
	}
	p, err := e.Store.Profile(ctx, id)
	if errors.Is(err, store.ErrNotFound) {
		return nil, nil
	}
	return p, err
}

// ping says whether the address answers an ICMP echo, false when there is no "ping".
func ping(ctx context.Context, ip string) bool {
	if !netplan.IsIPv4(ip) {
		return false
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	return exec.CommandContext(ctx, "ping", "-c", "1", "-W", "1", ip).Run() == nil
}
