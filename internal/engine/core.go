package engine

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"pk95proxapps/internal/doc"
	"pk95proxapps/internal/jobs"
	"pk95proxapps/internal/store"
)

// CoreContext is what PK95 Core shares with its apps.
type CoreContext struct {
	BaseDomain string `json:"base_domain"`
}

// CoreContext asks PK95 Core, once a minute. Empty when Core is not reachable: then nothing is linked
// automatically.
func (e *Engine) CoreContext(ctx context.Context) CoreContext {
	if !e.Config.Core || e.Config.CoreURL == "" {
		return CoreContext{}
	}
	e.context.Lock()
	defer e.context.Unlock()
	if time.Now().Before(e.context.until) {
		return e.context.value
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	e.context.value = CoreContext{}
	if resp, err := e.toCore(ctx, http.MethodGet, "/api/v1/context", nil); err == nil {
		defer resp.Body.Close()
		if raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20)); err == nil && resp.StatusCode < 300 {
			if d, err := doc.Parse(raw); err == nil {
				e.context.value.BaseDomain = d.Str("base_domain")
			}
		}
	}
	e.context.until = time.Now().Add(time.Minute)
	return e.context.value
}

func (e *Engine) toCore(ctx context.Context, method, path string, body []byte) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, method, e.Config.CoreURL+path, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+e.Config.CoreToken)
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	return e.HTTP.Do(req)
}

// DomainFor completes a name: "cloud" → cloud.<base domain>; one with a dot stays as it is.
func DomainFor(subdomain, base string) string {
	subdomain = strings.ToLower(strings.Trim(subdomain, " .\t\n"))
	if subdomain == "" || strings.Contains(subdomain, ".") {
		return subdomain
	}
	if base == "" {
		return ""
	}
	return subdomain + "." + strings.ToLower(strings.Trim(base, " ."))
}

// event is an event for PK95 Core.
type event struct {
	kind, severity, title, body string // body "" = null
	data                        doc.Doc
}

// tell queues an event together with the change it is about.
func (e *Engine) tell(ctx context.Context, tx *sql.Tx, ev event) error {
	if !e.Config.Core || ev.kind == "" {
		return nil
	}
	var body any
	if ev.body != "" {
		body = ev.body
	}
	return e.Jobs.AddTx(ctx, tx, "SendCoreEvent", doc.Doc{"event": doc.Doc{
		"type": ev.kind, "severity": ev.severity, "title": cut(ev.title, 255), "body": body, "data": ev.data,
		"occurred_at": e.Store.Now().UTC().Format("2006-01-02T15:04:05-07:00"),
	}})
}

// sendEvent is the job: tried again while Core is not reachable, dropped when Core refuses it.
func (e *Engine) sendEvent(ctx context.Context, j jobs.Job) error {
	ev := j.Args.Sub("event")
	raw, err := json.Marshal(ev)
	if err != nil {
		return err
	}
	resp, err := e.toCore(ctx, http.MethodPost, "/api/v1/events", raw)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	switch {
	case resp.StatusCode < 300:
	case resp.StatusCode >= 500 || resp.StatusCode == http.StatusTooManyRequests:
		return fmt.Errorf("PK95 Core antwortet mit HTTP %d", resp.StatusCode)
	default:
		e.Log.Warn("PK95 Core hat ein Ereignis abgelehnt", "type", ev.Str("type"), "status", resp.StatusCode)
	}
	return nil
}

// linkData is what Core needs to link a deployment with the proxy and the monitoring.
func linkData(d *store.Deployment) doc.Doc {
	var ip any
	if d.IP != "" {
		ip = d.IP
	}
	return doc.Doc{
		"deploymentId": d.ID, "appId": d.AppID, "appName": d.AppName, "hostname": d.Hostname, "vmid": d.VMID, "ip": ip,
		"domain": d.Spec.Str("domain"),
		// false: the proxy entry was switched off in the deploy form
		"proxy": d.Spec.BoolOr("proxy", true), "proxyUrl": d.Result.Str("proxy_url"),
	}
}

// deploymentEvent is the event for the state a deployment got.
func deploymentEvent(d *store.Deployment) event {
	where := d.Hostname
	if d.VMID != 0 {
		where = fmt.Sprintf("%s (CT %d)", d.Hostname, d.VMID)
	}
	id := doc.Doc{"deploymentId": d.ID}
	switch d.Status {
	case store.Success:
		body := ""
		if d.IP != "" {
			body = "IP " + d.IP
		}
		return event{"deployment.succeeded", "info", d.AppName + " auf " + where + " ausgerollt", body, linkData(d)}
	case store.Failed:
		return event{"deployment.failed", "critical", "Ausrollen von " + d.AppName + " auf " + where + " fehlgeschlagen", d.Error, id}
	case store.Cancelled:
		return event{"deployment.cancelled", "warning", "Ausrollen von " + d.AppName + " auf " + where + " abgebrochen", "", id}
	case store.Removed:
		// Core deletes the proxy host and the monitors it created
		return event{"deployment.removed", "info", d.AppName + " auf " + where + " entfernt", "", linkData(d)}
	}
	return event{}
}

// runEvent is the event for the state an update got.
func runEvent(r *store.Run, d *store.Deployment) event {
	name := d.AppName + " auf " + d.Hostname
	id := doc.Doc{"updateRunId": r.ID}
	switch r.Status {
	case store.Success:
		body := ""
		if r.ToVersion != "" {
			body = "Version " + r.ToVersion
		}
		return event{"update.succeeded", "info", name + " aktualisiert", body, id}
	case store.Failed:
		return event{"update.failed", "critical", "Update von " + name + " fehlgeschlagen", r.Error, id}
	}
	return event{}
}

// cut shortens a text to so many characters.
func cut(v string, n int) string {
	if r := []rune(v); len(r) > n {
		return string(r[:n])
	}
	return v
}
