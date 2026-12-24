package ui

import (
	"context"
	"crypto/md5"
	"encoding/hex"
	"fmt"
	"io"
	"maps"
	"time"

	"github.com/a-h/templ"

	"pk95proxapps/internal/format"
)

// When, With and Text are for the pages.
func When(cond bool, yes, no string) string { return when(cond, yes, no) }

// With returns the attributes of both, those of b win.
func With(a, b A) A {
	out := maps.Clone(a)
	if out == nil {
		out = A{}
	}
	maps.Copy(out, b)
	return out
}

// Text is a plain text where a component is expected.
func Text(v string) templ.Component {
	return templ.ComponentFunc(func(_ context.Context, w io.Writer) error {
		_, err := io.WriteString(w, templ.EscapeString(v))
		return err
	})
}

func shortHash(v string) string {
	sum := md5.Sum([]byte(v)) // only an id that stays the same, as in 1.x
	return hex.EncodeToString(sum[:])[:8]
}

// Q is a question before something happens; OK is the script that runs on yes.
type Q struct {
	Title, Text, Button, OK string
	Blue                    bool // nothing gets lost
}

// Ask makes a button ask first ($store.confirm in app.js).
func Ask(q Q) A {
	opts := "title: " + js(q.Title) + ", button: " + js(q.Button)
	if q.Text != "" {
		opts += ", text: " + js(q.Text)
	}
	if q.Blue {
		opts += ", tone: 'blue'"
	}
	return A{"x-on:click": "$store.confirm.ask({ " + opts + ", ok: () => " + q.OK + " })"}
}

// P is a panel; Flat is for tables and lists, whose cells bring their own padding.
type P struct {
	Flat  bool
	Class string
	Attrs A
}

// Note is a remark on the page, blue without Warn or Bad.
type Note struct {
	Title, Class string
	Warn, Bad    bool // yellow, red
	Actions      templ.Component
	Attrs        A
}

// IB is a button with only an icon.
type IB struct {
	Title, Icon, Stroke string
	Turn                string // classes that turn the icon, as "rotate-180"
	Tone                string // "" = blue, "red", "gray"
	Href                string
	Big                 bool   // the icon is a little larger
	Busy                string // action during which a turning arrow stands there instead
	Attrs               A
}

func (b IB) icon() string { return cls(when(b.Big, "h-5 w-5", ""), b.Turn) }

func (b IB) class() string { return cls("pk-iconbtn", when(b.Tone == "red", "pk-iconbtn--red", "")) }

// M is a form over the page.
type M struct {
	Key, Title string
	Badge      templ.Component // next to the title
	Submit     string          // action of the form, "" = only to look at
	Close      string          // action that closes, "cancel" without
	SaveLabel  string
	Size       string // "md", "lg", "" = xl, "2xl"
	Secrets    bool   // the action gets the write-only fields (data-secret) as its argument
	Actions    templ.Component
}

func (m M) id() string { return "modal-" + shortHash(m.Key) }

func (m M) width() string {
	switch m.Size {
	case "md":
		return ""
	case "lg":
		return "pk-dialog--mid"
	case "2xl":
		return "pk-dialog--huge"
	}
	return "pk-dialog--wide"
}

// Option is an entry of a dropdown.
type Option struct {
	Value string `json:"value"`
	Label string `json:"label"`
	Hint  string `json:"hint,omitempty"`
	Group string `json:"group,omitempty"`
}

// LabelOf is the label of a value, the value itself when it is not in the list.
func LabelOf(list []Option, value string) string {
	for _, o := range list {
		if o.Value == value {
			return o.Label
		}
	}
	return value
}

// Plain are options that are their own labels.
func Plain(values ...string) []Option {
	out := make([]Option, len(values))
	for i, v := range values {
		out[i] = Option{Value: v, Label: v}
	}
	return out
}

// T is a field of a form with label and help.
type T struct {
	Model, ID, Label, Help, Type, Class string
	Required, Mono                      bool
	Live                                bool   // the page follows each change at once
	Wait                                string // or after a pause in typing: "400ms"
	Look                                string // classes for the input itself
	Badge, Below                        templ.Component
	Attrs                               A
}

func (t T) model() string {
	if t.Wait != "" {
		return "wire:model.live.debounce." + t.Wait
	}
	return when(t.Live, "wire:model.live", "wire:model")
}

// W is a write-only field: a password or key the app never hands out, only that it has one. The input is
// not bound to the page, a typed value goes along with the form (M.Secrets) and nowhere else.
type W struct {
	Name, ID, Field         string
	State                   string // "" = the app has none
	Change, Remove, Restore string // actions; without Remove it is required
	Lines                   bool   // a text of several lines
	Placeholder             string
}

// states of a secret the app has
const (
	SecretSet     = "set"
	SecretOpen    = "open"    // it gets a new value
	SecretCleared = "cleared" // it goes when the form is saved
)

func (w W) shown() string {
	if w.State == "" || w.State == SecretOpen {
		return "input"
	}
	return w.State
}

// C is a dropdown with a search field.
type C struct {
	Model, Label, Placeholder, Class string
	Options                          []Option
	Reset                            string // label of the entry that clears it, "" = none
	Multiple                         bool
	Find                             bool   // a search field also for a few options
	Many                             string // what several chosen ones are called: "3 Gruppen", "ausgewählt" without
	Attrs                            A
}

func (c C) search() bool { return c.Find || len(c.Options) > 6 }

func (c C) placeholder() string { return when(c.Placeholder == "", "Auswählen …", c.Placeholder) }

// groups are the options in their order, neighbours with the same heading together.
func (c C) groups() [][]Option {
	var out [][]Option
	for i, o := range c.Options {
		if i == 0 || c.Options[i-1].Group != o.Group {
			out = append(out, nil)
		}
		out[len(out)-1] = append(out[len(out)-1], o)
	}
	return out
}

// pill is a state: its word and colour (the word list of the design), busy = it ends by itself.
type pill struct {
	label, tone string
	busy        bool
}

var pills = map[string]pill{
	// deployments of ProxApps and runs of updates
	"queued":    {"Eingeplant", "", false},
	"working":   {"Wird ausgeführt", "blue", true}, // an app that is "running" is up, a job is still at it
	"success":   {"Erfolgreich", "green", false},
	"cancelled": {"Abgebrochen", "yellow", false},
	"removed":   {"Entfernt", "", false},

	"available":  {"Verfügbar", "", false},
	"installing": {"Wird aktiviert", "blue", true},
	"updating":   {"Wird aktualisiert", "blue", true},
	"starting":   {"Startet", "blue", true},
	"running":    {"Läuft", "green", false},
	"unhealthy":  {"Gestört", "yellow", false},
	"stopped":    {"Gestoppt", "", false},
	"failed":     {"Fehler", "red", false},
	"removing":   {"Wird entfernt", "blue", true},
}

func pillOf(status string) pill {
	if p, ok := pills[status]; ok {
		return p
	}
	return pill{label: status}
}

// S are buttons of which one is chosen: a period, a kind.
type S struct {
	Label   string // for screen readers
	Action  string // called with the value, or
	Model   string // the field that gets the value
	Active  string
	Options []Option
	Plain   bool // the values are numbers or true and false
	Small   bool
	Button  string // more classes of every button
	Class   string
}

func (s S) call(value string) string {
	if !s.Plain {
		value = js(value)
	}
	if s.Action != "" {
		return s.Action + "(" + value + ")"
	}
	return "$set(" + js(s.Model) + ", " + value + ")"
}

// toneClass is the badge of a state in that colour, or the grey label of a property.
func toneClass(tone string) string {
	switch tone {
	case "":
		return "pk-tag"
	case "gray":
		return "pk-badge"
	}
	return "pk-badge pk-badge--" + tone
}

// Tone is toneClass for the pages.
func Tone(name string) string { return toneClass(name) }

// ticking is the script of a clock that started at now.
func ticking(now time.Time) string {
	return fmt.Sprintf(`{
        d: %d - Date.now(),
        t: '%s',
        timer: null,
        tick() { this.t = new Date(Date.now() + this.d).toLocaleTimeString('de-DE', { timeZone: '%s', hour: '2-digit', minute: '2-digit', second: '2-digit', hour12: false }) },
        init() { this.tick(); this.timer = setInterval(() => this.tick(), 1000) },
        destroy() { clearInterval(this.timer) },
    }`, now.UnixMilli(), format.Clock(now), format.Zone)
}
