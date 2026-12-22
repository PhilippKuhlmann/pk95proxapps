package pages

import (
	"net/http"

	"github.com/a-h/templ"

	"pk95proxapps/internal/live"
)

// settings are what new deployments start with, and the networks to choose from.
type settings struct {
	*Host
	Form   settingsForm `live:"form"`
	Loaded bool         `live:"loaded,locked"`

	profiles []profile
	key      string
}

type settingsForm struct {
	VMIDMin       num    `json:"vmid_min"`
	VMIDMax       num    `json:"vmid_max"`
	Pattern       string `json:"vmid_pattern"`
	Timezone      string `json:"timezone"`
	Tags          string `json:"default_tags"`
	AptUpgrade    bool   `json:"apt_upgrade"`
	DestroyOnFail bool   `json:"destroy_on_failure"`
	Keys          string `json:"authorized_keys"`
}

func (p *settings) Render(c *live.Ctx) (templ.Component, error) {
	var list struct {
		Profiles []profile `json:"profiles"`
	}
	if !p.Loaded {
		if err := p.read(c, "/api/settings", nil, &p.Form); err != nil {
			return nil, err
		}
		p.Loaded = true
	}
	if err := p.read(c, "/api/profiles", nil, &list); err != nil {
		return nil, err
	}
	p.profiles = list.Profiles
	var key struct {
		Public string `json:"public_key"`
	}
	if p.read(c, "/api/deployer-key", nil, &key) == nil { // without it the page says that it cannot be read
		p.key = key.Public
	}
	return settingsView(p), nil
}

func (p *settings) Updated(c *live.Ctx, field string) error {
	forget(c, field)
	return nil
}

func (p *settings) save(c *live.Ctx, _ live.Args) error {
	c.ClearErrors()
	f := p.Form
	res, err := p.send(c, request{Method: http.MethodPut, Path: "/api/settings", Done: "Einstellungen gespeichert.", Body: map[string]any{
		"vmid_min": f.VMIDMin.value(), "vmid_max": f.VMIDMax.value(), "vmid_pattern": f.Pattern, "timezone": f.Timezone, "default_tags": f.Tags,
		"apt_upgrade": f.AptUpgrade, "destroy_on_failure": f.DestroyOnFail, "authorized_keys": f.Keys,
	}})
	if res == nil || err != nil {
		return err
	}
	return res.into(&p.Form) // as it was stored: without what tags may not hold
}

func (p *settings) regenerateKey(c *live.Ctx, _ live.Args) error {
	_, err := p.send(c, request{Method: http.MethodPost, Path: "/api/deployer-key", Done: "Neues Deployer-Schlüsselpaar erzeugt. Ausgerollte Container bekommen es bei der nächsten Anmeldung."})
	return err
}

func (p *settings) deleteProfile(c *live.Ctx, args live.Args) error {
	res, err := p.do(c, http.MethodDelete, numbered("/api/profiles/%s", args.Int(0)), nil, nil)
	if err != nil || forbidden(c, res) {
		return err
	}
	if res.ok() || res.Status == http.StatusNotFound { // gone is gone, also when another tab was faster
		c.Notice("success", "Netzwerkprofil gelöscht.")
	} else {
		c.Notice("error", res.reason())
	}
	return nil
}

// ---- a network profile -------------------------------------------------------------------------

type profilePage struct {
	*Host
	ID     int64       `live:"profileId,locked"` // 0 = a new one
	Loaded bool        `live:"loaded,locked"`
	Form   profileForm `live:"form"`

	preview string
}

type profileForm struct {
	Name         string `json:"name"`
	Bridge       string `json:"bridge"`
	VLAN         num    `json:"vlan"`
	CIDR         string `json:"cidr"`
	Gateway      string `json:"gateway"`
	DNS          string `json:"dns"`
	SearchDomain string `json:"searchdomain"`
	PoolStart    string `json:"pool_start"`
	PoolEnd      string `json:"pool_end"`
	Pattern      string `json:"vmid_pattern"`
	Firewall     bool   `json:"firewall"`
	Default      bool   `json:"is_default"`
}

// vlan is the number for ProxApps, nil without one; what is none goes as it was typed.
func vlan(n num) any {
	if v := n.value(); v != "" {
		return v
	}
	return nil
}

func (p *profilePage) Render(c *live.Ctx) (templ.Component, error) {
	if p.ID != 0 && !p.Loaded {
		if err := p.read(c, numbered("/api/profiles/%s", p.ID), nil, &p.Form); err != nil {
			return nil, err
		}
		p.Loaded = true
	}
	if f := p.Form; f.Pattern != "" {
		p.preview = p.example(c)
	}
	return profileView(p), nil
}

// example is a VMID the pattern makes, "" when ProxApps does not answer: the form works without it.
func (p *profilePage) example(c *live.Ctx) string {
	f := p.Form
	res, err := p.do(c, http.MethodPost, "/api/profiles/preview", nil, map[string]any{"vmid_pattern": f.Pattern, "cidr": f.CIDR, "pool_start": f.PoolStart, "vlan": vlan(f.VLAN)})
	var answer struct {
		Text string `json:"text"`
	}
	if err != nil || !res.ok() || res.into(&answer) != nil {
		return ""
	}
	return answer.Text
}

func (p *profilePage) Updated(c *live.Ctx, field string) error {
	forget(c, field)
	return nil
}

func (p *profilePage) save(c *live.Ctx, _ live.Args) error {
	c.ClearErrors()
	f := p.Form
	r := request{Method: http.MethodPost, Path: "/api/profiles", Body: map[string]any{
		"name": f.Name, "bridge": f.Bridge, "vlan": vlan(f.VLAN), "cidr": f.CIDR, "gateway": f.Gateway, "dns": f.DNS, "searchdomain": f.SearchDomain,
		"pool_start": f.PoolStart, "pool_end": f.PoolEnd, "vmid_pattern": f.Pattern, "firewall": f.Firewall, "is_default": f.Default,
	}}
	if p.ID != 0 {
		r.Method, r.Path = http.MethodPut, numbered("/api/profiles/%s", p.ID)
	}
	res, err := p.send(c, r)
	if res == nil || err != nil {
		return err
	}
	p.Later(c.Request, "Netzwerkprofil „"+f.Name+"“ gespeichert.")
	c.Redirect("/settings", false)
	return nil
}
