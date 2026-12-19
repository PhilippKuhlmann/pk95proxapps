package pages

import (
	"context"
	"fmt"
	"net/http"
	"time"

	"github.com/a-h/templ"

	"pk95proxapps/internal/live"
)

// updates are the pending updates of the containers and when ProxApps installs them by itself.
type updates struct {
	*Host
	Form      updateForm `live:"form"`
	Loaded    bool       `live:"loaded,locked"`
	PollUntil int64      `live:"pollUntil,locked"` // the result of a check comes within this time (Unix)

	list struct {
		Deployments []managed `json:"deployments"`
		Active      bool      `json:"active"`
		Pending     int       `json:"pending"`
		Timezone    string    `json:"timezone"`
	}
}

type managed struct {
	deployment
	Last *run `json:"last_run"`
}

type updateForm struct {
	Enabled  bool   `json:"auto_update_enabled"`
	Time     string `json:"auto_update_time"`
	Snapshot bool   `json:"snapshot_before_update"`
	Rollback bool   `json:"auto_rollback"`
	Keep     num    `json:"keep_snapshots"`
}

func (p *updates) Render(c *live.Ctx) (templ.Component, error) {
	if err := p.load(c); err != nil {
		return nil, err
	}
	return updatesView(p), nil
}

func (p *updates) load(ctx context.Context) error {
	if err := p.read(ctx, "/api/updates", nil, &p.list); err != nil {
		return err
	}
	if p.Loaded {
		return nil
	}
	err := p.read(ctx, "/api/settings", nil, &p.Form)
	p.Loaded = err == nil
	return err
}

func (p *updates) polls() bool { return p.list.Active || p.PollUntil > p.Now().Unix() }

func (p *updates) Updated(c *live.Ctx, field string) error {
	forget(c, field)
	return nil
}

func (p *updates) expect(d time.Duration) { p.PollUntil = p.Now().Add(d).Unix() }

func (p *updates) checkAll(c *live.Ctx, _ live.Args) error {
	res, err := p.send(c, request{Method: http.MethodPost, Path: "/api/updates/check", Done: "Prüfung gestartet – die Ergebnisse erscheinen gleich."})
	if res != nil {
		p.expect(3 * time.Minute)
	}
	return err
}

func (p *updates) checkOne(c *live.Ctx, args live.Args) error {
	res, err := p.send(c, request{Method: http.MethodPost, Path: numbered("/api/deployments/%s/check", args.Int(0))})
	if res != nil {
		p.expect(2 * time.Minute)
	}
	return err
}

func (p *updates) update(c *live.Ctx, args live.Args) error {
	id, name := args.Int(0), "den Container"
	if err := p.load(c); err != nil {
		return err
	}
	for _, d := range p.list.Deployments {
		if d.ID == id {
			name = d.Hostname
		}
	}
	_, err := p.send(c, request{Method: http.MethodPost, Path: numbered("/api/deployments/%s/update", id), Done: "Update für " + name + " eingeplant."})
	return err
}

func (p *updates) updateAll(c *live.Ctx, _ live.Args) error {
	res, err := p.send(c, request{Method: http.MethodPost, Path: "/api/updates"})
	if res == nil || err != nil {
		return err
	}
	var answer struct {
		Queued int `json:"queued"`
	}
	if err := res.into(&answer); err != nil {
		return err
	}
	if answer.Queued == 0 {
		c.Notice("error", "Keine Container mit ausstehenden Updates gefunden – bitte zuerst prüfen.")
	} else {
		c.Notice("success", fmt.Sprintf("%d Update(s) eingeplant.", answer.Queued))
	}
	return nil
}

func (p *updates) saveSettings(c *live.Ctx, _ live.Args) error {
	c.ClearErrors()
	f := p.Form
	_, err := p.send(c, request{Method: http.MethodPut, Path: "/api/settings", Done: "Update-Einstellungen gespeichert.", Body: map[string]any{
		"auto_update_enabled": f.Enabled, "auto_update_time": f.Time, "snapshot_before_update": f.Snapshot, "auto_rollback": f.Rollback, "keep_snapshots": f.Keep.value(),
	}})
	return err
}
