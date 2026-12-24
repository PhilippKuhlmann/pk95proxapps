package pages

import (
	"net/url"
	"strings"

	"github.com/a-h/templ"

	"pk95proxapps/internal/live"
)

// start shows the connections, the newest deployments and the catalog.
type start struct {
	*Host
	counts      map[string]int
	profiles    int
	connections []connection
	recent      []deployment
	apps        []product
	shelfErrors []string // files of the catalog that could not be read
}

// shelf is the catalog as the app gives it.
type shelf struct {
	Apps   []product `json:"apps"`
	Errors []struct {
		File  string `json:"file"`
		Error string `json:"error"`
	} `json:"errors"`
}

func (p *start) Render(c *live.Ctx) (templ.Component, error) {
	var summary struct {
		Deployments map[string]int `json:"deployments"`
		Profiles    int            `json:"profiles"`
	}
	var apps shelf
	var newest struct {
		List list `json:"list"`
	}
	var err error
	if p.connections, err = p.readConnections(c); err != nil {
		return nil, err
	}
	if err := p.read(c, "/api/summary", nil, &summary); err != nil {
		return nil, err
	}
	if err := p.read(c, "/api/apps", nil, &apps); err != nil {
		return nil, err
	}
	if err := p.read(c, "/api/deployments", url.Values{"limit": {"8"}}, &newest); err != nil {
		return nil, err
	}
	p.counts, p.profiles, p.apps, p.recent = summary.Deployments, summary.Profiles, apps.Apps, newest.List.Items
	p.shelfErrors = nil
	for _, e := range apps.Errors {
		p.shelfErrors = append(p.shelfErrors, e.File)
	}
	return startView(c, p), nil
}

// connectionStatus is one connection with its servers. It loads by itself: a server that does not answer
// would hold up the page.
type connectionStatus struct {
	*Host
	ID   int64  `live:"connectionId,locked"`
	Name string `live:"name,locked"`
	URL  string `live:"url,locked"`
}

// server is what Proxmox said.
type server struct {
	OK      bool   `json:"ok"`
	Error   string `json:"error"`
	Version string `json:"version"`
	Nodes   []node `json:"nodes"`
	Guests  int    `json:"guests"`
}

func (p *connectionStatus) Placeholder(*live.Ctx) templ.Component { return connectionWaits() }

func (p *connectionStatus) Render(c *live.Ctx) (templ.Component, error) {
	var s server
	if err := p.read(c, numbered("/api/connections/%s/status", p.ID), nil, &s); err != nil {
		return nil, err
	}
	return connectionView(p, &s), nil
}

// catalog are the apps ProxApps can roll out.
type catalog struct {
	*Host
	Search string `live:"search" url:"q" except:""`

	shelf shelf
}

func (p *catalog) Render(c *live.Ctx) (templ.Component, error) {
	if err := p.read(c, "/api/apps", nil, &p.shelf); err != nil {
		return nil, err
	}
	return catalogView(p), nil
}

// found are the apps the search leaves.
func (p *catalog) found() []product {
	q := strings.ToLower(strings.TrimSpace(p.Search))
	if q == "" {
		return p.shelf.Apps
	}
	var out []product
	for _, a := range p.shelf.Apps {
		if strings.Contains(strings.ToLower(a.Name+" "+a.Summary+" "+a.Category+" "+strings.Join(a.Tags, " ")), q) {
			out = append(out, a)
		}
	}
	return out
}
