package pages

import (
	"context"
	"net/url"
	"slices"
	"strconv"

	"github.com/a-h/templ"

	"pk95proxapps/internal/live"
)

// deployments are all the apps that were rolled out. Without a filter there are three parts: what runs right
// now, the apps whose container exists, and the history.
type deployments struct {
	*Host
	Status string `live:"status" url:"status" except:""`
	Number int64  `live:"page,locked" url:"page" except:"1"` // of the list

	running, live []deployment
	list          list
	polls         bool
	deploy        []step // in their order
	remove        []step
}

// list is one page of a long list.
type list struct {
	Items []deployment `json:"items"`
	Page  int64        `json:"page"`
	Pages int64        `json:"pages"`
	Total int64        `json:"total"`
}

// filters are the states to choose from and their names.
var filters = [][2]string{{"", "Übersicht"}, {"active", "Laufend"}, {"success", "Erfolgreich"}, {"failed", "Fehlgeschlagen"}, {"cancelled", "Abgebrochen"}, {"removed", "Entfernt"}}

func (p *deployments) Updated(_ *live.Ctx, field string) error {
	if field == "status" {
		p.Number = 1
		if !slices.ContainsFunc(filters, func(f [2]string) bool { return f[0] == p.Status }) {
			p.Status = ""
		}
	}
	return nil
}

func (p *deployments) goToPage(_ *live.Ctx, args live.Args) error {
	p.Number = max(1, args.Int(0))
	return nil
}

func (p *deployments) Render(c *live.Ctx) (templ.Component, error) {
	if err := p.load(c); err != nil {
		return nil, err
	}
	return deploymentsView(p), nil
}

func (p *deployments) load(ctx context.Context) error {
	query := url.Values{"page": {strconv.FormatInt(p.Number, 10)}}
	if p.Status != "" {
		query.Set("status", p.Status)
		var answer struct {
			List   list `json:"list"`
			Active bool `json:"active"`
		}
		err := p.read(ctx, "/api/deployments", query, &answer)
		p.list, p.polls = answer.List, answer.Active
		return err
	}
	var answer struct {
		Running []deployment `json:"running"`
		Live    []deployment `json:"live"`
		History list         `json:"history"`
	}
	if err := p.read(ctx, "/api/deployments", query, &answer); err != nil {
		return err
	}
	p.running, p.live, p.list, p.polls = answer.Running, answer.Live, answer.History, len(answer.Running) > 0
	if len(p.running) == 0 {
		return nil
	}
	var known struct {
		Deploy []step `json:"deploy"`
		Remove []step `json:"remove"`
	}
	err := p.read(ctx, "/api/steps", nil, &known)
	p.deploy, p.remove = known.Deploy, known.Remove
	return err
}

// progress is how far something that runs right now is.
func (p *deployments) progress(d *deployment) (label string, at, of, percent int) {
	order := p.deploy
	if d.Status == "removing" {
		order = p.remove
	}
	at = slices.IndexFunc(order, func(s step) bool { return s.Key == d.Step })
	switch {
	case d.Status == "queued":
		return "Wartet auf den Start", 0, 0, 4
	case at < 0:
		return d.Step, 0, 0, 4
	}
	return order[at].Label, at + 1, len(order), int((float64(at)+0.5)/float64(len(order))*100 + 0.5)
}
