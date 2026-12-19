package pages

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/a-h/templ"

	"pk95proxapps/internal/format"
	"pk95proxapps/internal/live"
)

// statusEvent tells the box with the live state that something happened to the container.
const statusEvent = "ct-status-refresh"

// single is one deployment: its steps, the log as it grows, the container and its updates.
type single struct {
	*Host
	ID          int64 `live:"deploymentId,locked"`
	Opened      bool  `live:"opened,locked"` // the log so far is on the page
	LastLog     int64 `live:"lastLogId,locked"`
	Working     bool  `live:"working,locked"`     // the container is starting, stopping or rolling back
	ShowSecrets bool  `live:"showSecrets,locked"` // only this flag is kept, never the passwords

	d       details
	product *product  // nil when the catalog no longer has it
	lines   []logLine // when the page opens
	secrets struct {
		Root     string `json:"root_password"`
		Password string `json:"password"`
	}
}

// details is a deployment with all that is only shown on its own page.
type details struct {
	deployment
	Spec   spec `json:"spec"`
	Result struct {
		URL              string `json:"url"`
		User             string `json:"user"`
		Notes            string `json:"notes"`
		ContainerRemoved bool   `json:"container_removed"`
		RemovalError     string `json:"removal_error"`
	} `json:"result"`
	Secrets struct {
		Root     bool `json:"root_password"`
		Password bool `json:"password"`
	} `json:"secrets"`
	CanManage    bool   `json:"can_manage"`
	Steps        []step `json:"steps"`
	RemoveSteps  []step `json:"remove_steps"`
	Runs         []run  `json:"update_runs"`
	UpdateActive bool   `json:"update_active"`   // a rollback counts too
	RollingBack  bool   `json:"rollback_active"` // the run itself keeps its status until it is done
	Running      string `json:"action_running"`  // start, shutdown, stop or reboot, else ""
}

// spec is what was asked for.
type spec struct {
	Cores         text            `json:"cores"`
	Memory        text            `json:"memory"`
	Swap          text            `json:"swap"`
	Disk          text            `json:"disk"`
	RootFS        string          `json:"rootfs_storage"`
	Template      string          `json:"template"`
	Unprivileged  bool            `json:"unprivileged"`
	Nesting       bool            `json:"nesting"`
	Onboot        bool            `json:"onboot"`
	AptUpgrade    bool            `json:"apt_upgrade"`
	DestroyOnFail bool            `json:"destroy_on_failure"`
	Tags          string          `json:"tags"`
	Params        map[string]text `json:"params"`
	Net           struct {
		Mode         string `json:"mode"`
		Prefix       text   `json:"prefix"`
		Bridge       string `json:"bridge"`
		VLAN         text   `json:"vlan"`
		Gateway      string `json:"gateway"`
		Firewall     bool   `json:"firewall"`
		DNS          string `json:"dns"`
		SearchDomain string `json:"searchdomain"`
	} `json:"net"`
}

// options are the switches of the container in words.
func (s *spec) options() string {
	words := []string{"privilegiert"}
	if s.Unprivileged {
		words[0] = "unprivilegiert"
	}
	for _, o := range []struct {
		on   bool
		word string
	}{{s.Nesting, "Nesting"}, {s.Onboot, "Autostart"}, {s.AptUpgrade, "apt upgrade"}, {s.DestroyOnFail, "bei Fehler entfernen"}} {
		if o.on {
			words = append(words, o.word)
		}
	}
	return strings.Join(words, " · ")
}

// logLine is a line of the log, in the form the script of the page takes.
type logLine struct {
	ID      int64  `json:"id"`
	Level   string `json:"level"`
	Message string `json:"message"`
	Time    string `json:"time"`
}

// readLog returns the lines after the last one on the page, all of them at first.
func (p *single) readLog(ctx context.Context) []logLine {
	var answer struct {
		Lines []struct {
			ID      int64  `json:"id"`
			Level   string `json:"level"`
			Message string `json:"message"`
			At      int64  `json:"at"`
		} `json:"lines"`
		Last int64 `json:"last_id"`
	}
	var query url.Values
	if p.Opened {
		query = url.Values{"after": {strconv.FormatInt(p.LastLog, 10)}}
	}
	if p.read(ctx, numbered("/api/deployments/%s/logs", p.ID), query, &answer) != nil {
		return nil // the page shows the deployment without it, the next poll asks again
	}
	lines := make([]logLine, len(answer.Lines))
	for i, l := range answer.Lines {
		lines[i] = logLine{l.ID, l.Level, l.Message, format.Clock(format.Millis(l.At))}
	}
	p.LastLog = max(p.LastLog, answer.Last)
	return lines
}

func (p *single) Render(c *live.Ctx) (templ.Component, error) {
	if err := p.read(c, numbered("/api/deployments/%s", p.ID), nil, &p.d); err != nil {
		return nil, err
	}
	working := p.d.Running != "" || p.d.RollingBack
	if p.Working && !working {
		c.Dispatch(statusEvent, nil) // it is done: ask Proxmox again
	}
	p.Working = working
	p.lines = []logLine{}
	if !p.Opened {
		if first := p.readLog(c); first != nil {
			p.lines = first
		}
		p.Opened = true
	}
	var found product
	switch err := p.read(c, address("/api/apps/%s", p.d.AppID), nil, &found); {
	case err == nil:
		p.product = &found
	case !notFound(err):
		return nil, err
	}
	if p.ShowSecrets {
		if err := p.read(c, numbered("/api/deployments/%s/secrets", p.ID), nil, &p.secrets); err != nil {
			return nil, err
		}
	}
	return singleView(c, p), nil
}

// polls while something happens.
func (p *single) polls() bool { return p.d.Active || p.d.UpdateActive || p.Working }

// removal are the steps of taking the container away, none while nobody asked for it.
func (p *single) removal() []step {
	if p.d.Status != "removing" && p.d.Status != "removed" && p.d.Result.RemovalError == "" {
		return nil
	}
	return p.d.RemoveSteps
}

// given are the settings of the app in the order of its form, with their labels.
func (p *single) given() [][2]string {
	left := maps.Clone(p.d.Spec.Params)
	var out [][2]string
	if p.product != nil {
		for _, q := range p.product.Parameters {
			if v, ok := left[q.Key]; ok {
				out = append(out, [2]string{q.Label, string(v)})
				delete(left, q.Key)
			}
		}
	}
	for _, key := range slices.Sorted(maps.Keys(left)) {
		out = append(out, [2]string{key, string(left[key])})
	}
	return out
}

// ---- actions -----------------------------------------------------------------------------------

func (p *single) refreshLive(c *live.Ctx, _ live.Args) error {
	if lines := p.readLog(c); len(lines) > 0 {
		c.Dispatch("log-lines", map[string]any{"lines": lines})
	}
	return nil
}

// ask sends something about this deployment; what it changes in the log comes along.
func (p *single) ask(c *live.Ctx, what, done string, body any) error {
	if _, err := p.send(c, request{Method: http.MethodPost, Path: numbered("/api/deployments/%s/", p.ID) + what, Body: body, Done: done}); err != nil {
		return err
	}
	return p.refreshLive(c, nil)
}

func (p *single) cancel(c *live.Ctx, _ live.Args) error {
	res, err := p.send(c, request{Method: http.MethodPost, Path: numbered("/api/deployments/%s/cancel", p.ID)})
	if res == nil || err != nil {
		return err
	}
	var answer struct {
		Cancelled bool `json:"cancelled"`
	}
	if err := res.into(&answer); err != nil {
		return err
	}
	if answer.Cancelled {
		c.Notice("success", "Deployment abgebrochen.")
	} else {
		c.Notice("success", "Abbruch angefordert.")
	}
	return p.refreshLive(c, nil)
}

// What a press does, in words: once it is done and while Proxmox still works on it.
var actionsRunning = map[string]string{"start": "wird gestartet", "shutdown": "wird heruntergefahren", "stop": "wird gestoppt", "reboot": "wird neu gestartet"}

var actionsDone = map[string]string{"start": "gestartet", "shutdown": "wird heruntergefahren", "stop": "gestoppt", "reboot": "neu gestartet"}

func (p *single) action(c *live.Ctx, args live.Args) error {
	name := args.String(0)
	done, ok := actionsDone[name]
	if !ok {
		c.Notice("error", "Aktion nicht möglich.")
		return nil
	}
	if err := p.known(c); err != nil {
		return explain(c, err)
	}
	res, err := p.send(c, request{Method: http.MethodPost, Path: numbered("/api/deployments/%s/action", p.ID), Body: map[string]string{"action": name}})
	if err != nil {
		return err
	}
	if res != nil && res.Status == http.StatusAccepted { // takes longer: the page follows it, the log tells the end
		c.Notice("success", fmt.Sprintf("Container %d %s …", p.d.VMID, actionsRunning[name]))
	} else if res != nil {
		c.Notice("success", fmt.Sprintf("Container %d %s.", p.d.VMID, done))
	}
	c.Dispatch(statusEvent, nil)
	return p.refreshLive(c, nil)
}

// known reads the deployment for the words of a message.
func (p *single) known(c *live.Ctx) error {
	return p.read(c, numbered("/api/deployments/%s", p.ID), nil, &p.d)
}

func (p *single) destroyContainer(c *live.Ctx, _ live.Args) error {
	if err := p.known(c); err != nil {
		return explain(c, err)
	}
	return p.ask(c, "remove", fmt.Sprintf("Container %d wird entfernt …", p.d.VMID), nil)
}

func (p *single) deleteEntry(c *live.Ctx, _ live.Args) error {
	if err := p.known(c); err != nil {
		return explain(c, err)
	}
	res, err := p.send(c, request{Method: http.MethodDelete, Path: numbered("/api/deployments/%s", p.ID)})
	if res == nil || err != nil {
		return err
	}
	p.Later(c.Request, "Eintrag für "+p.d.Hostname+" gelöscht (der Container selbst bleibt unberührt).")
	c.Redirect("/deployments", false)
	return nil
}

func (p *single) toggleReveal(*live.Ctx, live.Args) error {
	p.ShowSecrets = !p.ShowSecrets
	return nil
}

func (p *single) checkUpdates(c *live.Ctx, _ live.Args) error {
	return p.ask(c, "check", "Prüfung gestartet – das Ergebnis erscheint gleich.", nil)
}

func (p *single) startUpdate(c *live.Ctx, _ live.Args) error {
	return p.ask(c, "update", "Update eingeplant.", nil)
}

func (p *single) rollback(c *live.Ctx, args live.Args) error {
	if err := p.known(c); err != nil {
		return explain(c, err)
	}
	id := args.Int(0)
	done := "Rollback eingeplant."
	for _, r := range p.d.Runs {
		if r.ID == id && r.Snapshot != "" {
			done = "Rollback auf " + r.Snapshot + " eingeplant."
		}
	}
	return p.ask(c, "rollback", done, map[string]int64{"run_id": id})
}

// ---- live state --------------------------------------------------------------------------------

// containerStatus is what Proxmox says about the container. It loads by itself, as Proxmox may be slow.
type containerStatus struct {
	*Host
	ID int64 `live:"deploymentId,locked"`
}

type state struct {
	Status string   `json:"status"` // "" while there is no container to ask about
	Error  string   `json:"error"`
	Uptime *int64   `json:"uptime"`
	CPU    *float64 `json:"cpu"`
	CPUs   *float64 `json:"cpus"`
	Mem    *float64 `json:"mem"`
	MaxMem *float64 `json:"maxmem"`
}

func (p *containerStatus) Placeholder(*live.Ctx) templ.Component { return statusWaits() }

func (p *containerStatus) Render(c *live.Ctx) (templ.Component, error) {
	var s state
	if err := p.read(c, numbered("/api/deployments/%s/status", p.ID), nil, &s); err != nil {
		return nil, err
	}
	return statusView(&s), nil
}
