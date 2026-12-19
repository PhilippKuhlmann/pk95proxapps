package pages

import (
	"cmp"
	"context"
	"fmt"
	"net/http"
	"strings"

	"github.com/a-h/templ"

	"pk95proxapps/internal/live"
)

// connection leads to a server or a cluster of Proxmox.
type connection struct {
	ID          int64  `json:"id"`
	Name        string `json:"name"`
	URL         string `json:"url"`
	TokenID     string `json:"token_id"`
	HasSecret   bool   `json:"has_secret"`
	TLSMode     string `json:"tls_mode"`
	Fingerprint string `json:"fingerprint"`
	Pool        string `json:"pool"`
	Deployments int    `json:"deployments"`
	Active      int    `json:"active_deployments"`
}

func (h *Host) readConnections(ctx context.Context) ([]connection, error) {
	var answer struct {
		Connections []connection `json:"connections"`
	}
	err := h.read(ctx, "/api/connections", nil, &answer)
	return answer.Connections, err
}

type connections struct {
	*Host
	list []connection
}

func (p *connections) Render(c *live.Ctx) (templ.Component, error) {
	var err error
	if p.list, err = p.readConnections(c); err != nil {
		return nil, err
	}
	return connectionsView(p), nil
}

func (p *connections) test(c *live.Ctx, args live.Args) error {
	var s server
	if err := p.read(c, numbered("/api/connections/%s/status", args.Int(0)), nil, &s); err != nil {
		return explain(c, err)
	}
	if !s.OK {
		c.Notice("error", s.Error)
	} else {
		c.Notice("success", fmt.Sprintf("Verbindung OK – Proxmox VE %s, %d Node(s), %d Gäste.", s.Version, len(s.Nodes), s.Guests))
	}
	return nil
}

func (p *connections) delete(c *live.Ctx, args live.Args) error {
	var found connection
	if err := p.read(c, numbered("/api/connections/%s", args.Int(0)), nil, &found); err != nil {
		return explain(c, err)
	}
	_, err := p.send(c, request{Method: http.MethodDelete, Path: numbered("/api/connections/%s", found.ID), Done: "Verbindung „" + found.Name + "“ gelöscht."})
	return err
}

// ---- form --------------------------------------------------------------------------------------

type connectionPage struct {
	*Host
	ID          int64          `live:"connectionId,locked"` // 0 = a new one
	Loaded      bool           `live:"loaded,locked"`
	Form        connectionForm `live:"form"`
	HasSecret   bool           `live:"hasSecret,locked"`
	Fingerprint string         `live:"fingerprint,locked"` // the certificate the user accepted
	Fetched     string         `live:"fetched,locked"`     // what the server shows now, not accepted yet
	FetchError  string         `live:"fetchError,locked"`
}

type connectionForm struct {
	Name    string `json:"name"`
	URL     string `json:"url"`
	TokenID string `json:"token_id"`
	TLSMode string `json:"tls_mode"`
	Pool    string `json:"pool"`
}

func (p *connectionPage) Render(c *live.Ctx) (templ.Component, error) {
	if p.ID != 0 && !p.Loaded {
		var found connection
		if err := p.read(c, numbered("/api/connections/%s", p.ID), nil, &found); err != nil {
			return nil, err
		}
		p.Form = connectionForm{found.Name, found.URL, found.TokenID, found.TLSMode, found.Pool}
		p.HasSecret, p.Fingerprint, p.Loaded = found.HasSecret, found.Fingerprint, true
	}
	return connectionFormView(p), nil
}

func (p *connectionPage) Updated(c *live.Ctx, field string) error {
	forget(c, field)
	if field == "form.url" { // another server has another certificate
		p.Fetched = ""
	}
	return nil
}

func (p *connectionPage) setTLS(_ *live.Ctx, args live.Args) error {
	p.Form.TLSMode = "pin"
	if args.String(0) == "verify" {
		p.Form.TLSMode = "verify"
	}
	return nil
}

func (p *connectionPage) fetchFingerprint(c *live.Ctx, _ live.Args) error {
	p.Fetched, p.FetchError = "", ""
	c.ClearErrors("form.url", "fingerprint")
	res, err := p.do(c, http.MethodPost, "/api/connections/fingerprint", nil, map[string]string{"url": p.Form.URL})
	if err != nil {
		return err
	}
	if forbidden(c, res) {
		return nil
	}
	if !res.ok() {
		p.FetchError = res.reason()
		return nil
	}
	var answer struct {
		URL         string `json:"url"`
		Fingerprint string `json:"fingerprint"`
	}
	if err := res.into(&answer); err != nil {
		return err
	}
	p.Form.URL, p.Fetched = cmp.Or(answer.URL, p.Form.URL), answer.Fingerprint
	return nil
}

func (p *connectionPage) accept(c *live.Ctx, _ live.Args) error {
	if p.Fetched != "" {
		p.Fingerprint, p.Fetched = p.Fetched, ""
		c.ClearErrors("fingerprint")
	}
	return nil
}

func (p *connectionPage) discard(*live.Ctx, live.Args) error {
	p.Fetched = ""
	return nil
}

// save sends the form. The secret of the token is an argument: it goes to ProxApps and never into the page.
func (p *connectionPage) save(c *live.Ctx, args live.Args) error {
	c.ClearErrors()
	secret, _ := typed(args)["token_secret"].(string)
	f := p.Form
	r := request{Method: http.MethodPost, Path: "/api/connections", Banner: "_form", Body: map[string]any{
		"name": f.Name, "url": f.URL, "token_id": f.TokenID, "token_secret": secret, "tls_mode": f.TLSMode, "fingerprint": p.Fingerprint, "pool": f.Pool,
	}}
	if p.ID != 0 {
		r.Method, r.Path = http.MethodPut, numbered("/api/connections/%s", p.ID)
	}
	r.Field = func(name string) string {
		if name == "fingerprint" {
			return name
		}
		return "form." + name
	}
	r.Refused = func(res *response) {
		var body struct {
			Fetched string `json:"fetched"`
		}
		if res.Status == http.StatusConflict && res.into(&body) == nil && body.Fetched != "" {
			p.Fingerprint, p.Fetched = "", body.Fetched
		}
	}
	res, err := p.send(c, r)
	if res == nil || err != nil {
		return err
	}
	var done struct {
		Version string   `json:"version"`
		Nodes   []string `json:"nodes"`
	}
	if err := res.into(&done); err != nil {
		return err
	}
	p.Later(c.Request, "Verbindung gespeichert – Proxmox VE "+cmp.Or(done.Version, "?")+", Nodes: "+strings.Join(done.Nodes, ", ")+".")
	c.Redirect("/connections", false)
	return nil
}
