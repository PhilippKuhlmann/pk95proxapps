// Package pages holds the pages of PK95 ProxApps: the catalog, the form that rolls an app out as a container
// on Proxmox, the deployments with their updates, the connections and the settings.
package pages

import (
	"encoding/json"
	"fmt"
	"net/url"
	"strconv"

	"pk95proxapps/internal/format"
	"pk95proxapps/internal/live"
	"pk95proxapps/internal/ui"
)

// Register adds the components of the pages.
func Register(h *Host) {
	live.Register(h.Live, "dashboard", func() *start { return &start{Host: h} }, live.Options[*start]{})
	live.Register(h.Live, "connection-status", func() *connectionStatus { return &connectionStatus{Host: h} }, live.Options[*connectionStatus]{Defer: true})
	live.Register(h.Live, "apps", func() *catalog { return &catalog{Host: h} }, live.Options[*catalog]{})
	live.Register(h.Live, "deploy", func() *deploy { return &deploy{Host: h} }, live.Options[*deploy]{Actions: map[string]func(*deploy, *live.Ctx, live.Args) error{
		"loadNodes": (*deploy).loadNodes, "suggestIp": (*deploy).suggestIP, "suggestVmid": (*deploy).suggestVMID,
		"resetResources": (*deploy).resetResources, "setNetMode": (*deploy).setNetMode, "submit": (*deploy).submit,
	}})
	live.Register(h.Live, "deployments", func() *deployments { return &deployments{Host: h, Number: 1} }, live.Options[*deployments]{Actions: map[string]func(*deployments, *live.Ctx, live.Args) error{
		"goToPage": (*deployments).goToPage,
	}})
	live.Register(h.Live, "deployment", func() *single { return &single{Host: h} }, live.Options[*single]{Actions: map[string]func(*single, *live.Ctx, live.Args) error{
		"refreshLive": (*single).refreshLive, "cancel": (*single).cancel, "action": (*single).action, "destroyContainer": (*single).destroyContainer,
		"deleteEntry": (*single).deleteEntry, "toggleReveal": (*single).toggleReveal,
		"checkUpdates": (*single).checkUpdates, "startUpdate": (*single).startUpdate, "rollback": (*single).rollback,
	}})
	live.Register(h.Live, "container-status", func() *containerStatus { return &containerStatus{Host: h} }, live.Options[*containerStatus]{Defer: true, Listeners: map[string]string{statusEvent: "$refresh"}})
	live.Register(h.Live, "updates", func() *updates { return &updates{Host: h} }, live.Options[*updates]{Actions: map[string]func(*updates, *live.Ctx, live.Args) error{
		"checkAll": (*updates).checkAll, "checkOne": (*updates).checkOne, "update": (*updates).update, "updateAll": (*updates).updateAll,
		"saveSettings": (*updates).saveSettings,
	}})
	live.Register(h.Live, "connections", func() *connections { return &connections{Host: h} }, live.Options[*connections]{Actions: map[string]func(*connections, *live.Ctx, live.Args) error{
		"test": (*connections).test, "delete": (*connections).delete,
	}})
	live.Register(h.Live, "connection-form", func() *connectionPage {
		return &connectionPage{Host: h, Form: connectionForm{TLSMode: "pin"}}
	}, live.Options[*connectionPage]{Actions: map[string]func(*connectionPage, *live.Ctx, live.Args) error{
		"setTls": (*connectionPage).setTLS, "fetchFingerprint": (*connectionPage).fetchFingerprint, "accept": (*connectionPage).accept,
		"discard": (*connectionPage).discard, "save": (*connectionPage).save,
	}})
	live.Register(h.Live, "settings", func() *settings { return &settings{Host: h} }, live.Options[*settings]{Actions: map[string]func(*settings, *live.Ctx, live.Args) error{
		"save": (*settings).save, "regenerateKey": (*settings).regenerateKey, "deleteProfile": (*settings).deleteProfile,
	}})
	live.Register(h.Live, "profile-form", func() *profilePage {
		return &profilePage{Host: h, Form: profileForm{Bridge: "vmbr0"}}
	}, live.Options[*profilePage]{Actions: map[string]func(*profilePage, *live.Ctx, live.Args) error{"save": (*profilePage).save}})
}

// ---- where the pages are -----------------------------------------------------------------------

func deploymentURL(id int64) string { return fmt.Sprint("/deployments/", id) }
func deployURL(app string) string   { return "/apps/" + url.PathEscape(app) }
func connectionURL(id int64) string { return fmt.Sprintf("/connections/%d/edit", id) }
func profileURL(id int64) string    { return fmt.Sprintf("/settings/profiles/%d/edit", id) }

// App is the id of PK95 ProxApps, for its logo in the head of the pages.
const App = "proxapps"

// Link is the address of a page by the name PK95 Core gives it: Core shows the same pages, and its templates name
// them so.
func (h *Host) Link(page string) string {
	switch page {
	case "":
		return "/"
	case "connection-form":
		return "/connections/new"
	case "profile-form":
		return "/settings/profiles/new"
	}
	return "/" + page
}

// to is the address of a page about one thing: to("deployment", "id", 12).
func (h *Host) to(page, key string, value any) string {
	switch v := fmt.Sprint(value); page {
	case "deployment":
		return "/deployments/" + url.PathEscape(v)
	case "deploy":
		return deployURL(v)
	case "connection-form":
		return "/connections/" + url.PathEscape(v) + "/edit"
	case "profile-form":
		return "/settings/profiles/" + url.PathEscape(v) + "/edit"
	}
	return h.Link(page) + "?" + url.Values{key: {fmt.Sprint(value)}}.Encode()
}

// ---- what ProxApps tells -----------------------------------------------------------------------

// text is a value that may be a text, a number or yes and no: an option or a setting of an app.
type text string

func (t *text) UnmarshalJSON(raw []byte) error {
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		return err
	}
	switch v := v.(type) {
	case nil:
		*t = ""
	case string:
		*t = text(v)
	case bool:
		*t = text(ui.When(v, "1", ""))
	case float64:
		*t = text(strconv.FormatFloat(v, 'f', -1, 64))
	default:
		*t = text(raw)
	}
	return nil
}

// product is an app of the catalog.
type product struct {
	ID          string      `json:"id"`
	Name        string      `json:"name"`
	Summary     string      `json:"summary"`
	Category    string      `json:"category"`
	Version     string      `json:"version"`
	Website     string      `json:"website"`
	Template    string      `json:"template"`
	HasIcon     bool        `json:"has_icon"`
	Deployed    int         `json:"deployed"`
	Resources   needs       `json:"resources"`
	Description string      `json:"description"`
	Source      string      `json:"source"`
	Proxy       bool        `json:"proxy"` // it has a web interface PK95 Proxy can lead to
	Tags        []string    `json:"tags"`
	Parameters  []parameter `json:"parameters"`
}

// needs are what a container of the app should have.
type needs struct {
	Cores  text `json:"cores"`
	Memory text `json:"memory"`
	Swap   text `json:"swap"`
	Disk   text `json:"disk"`
}

// parameter is a setting the app asks for when it is rolled out.
type parameter struct {
	Key      string `json:"key"`
	Label    string `json:"label"`
	Type     string `json:"type"`
	Required bool   `json:"required"`
	Help     string `json:"help"`
	Generate bool   `json:"generate"` // an empty password gets made up
	Min      text   `json:"min"`
	Max      text   `json:"max"`
	Options  []struct {
		Value text   `json:"value"`
		Label string `json:"label"`
	} `json:"options"`
}

// deployment is an app rolled out as a container.
type deployment struct {
	ID         int64  `json:"id"`
	AppID      string `json:"app_id"`
	AppName    string `json:"app_name"`
	HasIcon    bool   `json:"has_icon"`
	Connection *struct {
		Name string `json:"name"`
	} `json:"connection"`
	Node            string `json:"node"`
	VMID            int64  `json:"vmid"`
	Hostname        string `json:"hostname"`
	NetMode         string `json:"net_mode"`
	IP              string `json:"ip"`
	Status          string `json:"status"`
	Step            string `json:"step"`
	Error           string `json:"error"`
	CancelRequested bool   `json:"cancel_requested"`
	Active          bool   `json:"active"`
	Managed         bool   `json:"managed"`
	Version         string `json:"app_version"`
	Latest          string `json:"latest_version"`
	AppUpdate       bool   `json:"app_update"`
	OSUpdates       *int   `json:"os_updates"`
	HasUpdates      bool   `json:"has_updates"`
	Checked         int64  `json:"updates_checked_at"`
	CheckError      string `json:"update_check_error"`
	Created         int64  `json:"created_at"`
	Finished        int64  `json:"finished_at"`
}

// address is the IP, or that DHCP has not given one yet.
func (d *deployment) address() string {
	if d.IP == "" && d.NetMode == "dhcp" {
		return "DHCP"
	}
	return d.IP
}

// ended is when it was finished, or else created.
func (d *deployment) ended() int64 {
	if d.Finished != 0 {
		return d.Finished
	}
	return d.Created
}

// run is an update of a container or the way back.
type run struct {
	ID             int64  `json:"id"`
	Status         string `json:"status"`
	Label          string `json:"status_label"`
	Trigger        string `json:"trigger"`
	StepLabel      string `json:"step_label"`
	Snapshot       string `json:"snapshot"`
	SnapshotExists bool   `json:"snapshot_exists"`
	From           string `json:"from_version"`
	To             string `json:"to_version"`
	OSPackages     *int   `json:"os_packages"`
	Error          string `json:"error"`
	Active         bool   `json:"active"`
	Created        int64  `json:"created_at"`
	Finished       int64  `json:"finished_at"`
}

func (r *run) ended() int64 {
	if r.Finished != 0 {
		return r.Finished
	}
	return r.Created
}

// node is a server of Proxmox.
type node struct {
	Name   string   `json:"node"`
	Status string   `json:"status"`
	CPU    *float64 `json:"cpu"` // share that is used
	MaxCPU float64  `json:"maxcpu"`
	Mem    *float64 `json:"mem"`
	MaxMem float64  `json:"maxmem"`
}

func (n *node) online() bool { return n.Status == "online" }

// profile is a network containers can be put into.
type profile struct {
	ID           int64  `json:"id"`
	Name         string `json:"name"`
	Bridge       string `json:"bridge"`
	VLAN         text   `json:"vlan"`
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

// ---- numbers -----------------------------------------------------------------------------------

// when is a time of ProxApps: "14.11.2026 08:14".
func when(ms int64) string {
	if ms == 0 {
		return "—"
	}
	return format.DateTime(format.Millis(ms))
}

// share is the part in percent, nil when it is not known.
func share(part *float64, total float64) *int {
	if part == nil || total <= 0 {
		return nil
	}
	p := int(max(0, min(100, *part/total*100+0.5)))
	return &p
}

// volume is a size, a dash when it is not known.
func volume(n *float64) string {
	if n == nil {
		return "—"
	}
	return format.Bytes(*n)
}
