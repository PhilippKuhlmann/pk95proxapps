// Package ui holds the parts all pages share, drawn with the blocks of PK95 Design (public/pk95).
package ui

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	"github.com/a-h/templ"
)

// A are extra attributes: wire:…, x-…, id, placeholder.
type A = templ.Attributes

func cls(parts ...string) string {
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if p != "" {
			out = append(out, p)
		}
	}
	return strings.Join(out, " ")
}

func when(cond bool, yes, no string) string {
	if cond {
		return yes
	}
	return no
}

// js writes a value as JavaScript for an Alpine attribute.
func js(v any) string {
	raw, err := json.Marshal(v)
	if err != nil {
		panic(err) // only plain values get here
	}
	return string(raw)
}

// JS is js for the pages.
func JS(v any) string { return js(v) }

func px(n int) string { return strconv.Itoa(n) }

// Env is what is the same on every page.
type Env struct {
	CSS, JS    string // built files
	LiveScript string // Livewire's browser script
	LivePrefix string
	Version    string
	Demo       bool
	Public     fs.FS // pk95/ is the design, with the logos of the apps

	IconOf func(app string) string // icon of an app without a logo
}

// NewEnv finds the built files in Vite's manifest.
func NewEnv(public fs.FS) (*Env, error) {
	raw, err := fs.ReadFile(public, "build/manifest.json")
	if err != nil {
		return nil, fmt.Errorf("die Oberfläche ist nicht gebaut (npm run build): %w", err)
	}
	var manifest map[string]struct {
		File string `json:"file"`
	}
	if err := json.Unmarshal(raw, &manifest); err != nil {
		return nil, err
	}
	env := &Env{CSS: manifest["resources/css/app.css"].File, JS: manifest["resources/js/app.js"].File}
	if env.CSS == "" || env.JS == "" {
		return nil, fmt.Errorf("in build/manifest.json fehlen app.css oder app.js")
	}
	env.CSS, env.JS = "/build/"+env.CSS, "/build/"+env.JS
	env.Public = public
	return env, nil
}

var appID = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*$`)

// logo returns the inline SVG of an app, "" when it has none. Small ones get thicker lines.
func (e *Env) logo(id string, size int, class string) string {
	if e == nil || e.Public == nil || !appID.MatchString(id) {
		return ""
	}
	raw, err := fs.ReadFile(e.Public, "pk95/logos/"+id+".svg")
	svg := strings.TrimSpace(string(raw))
	if err != nil || !strings.HasPrefix(svg, "<svg") {
		return ""
	}
	if size < 28 && id != "core" {
		svg = strings.ReplaceAll(svg, `stroke-width="3"`, `stroke-width="3.6"`)
	}
	return fmt.Sprintf(`<svg class="%s" width="%d" height="%[2]d" aria-hidden="true" focusable="false" data-app-logo="%s"%s`,
		templ.EscapeString(cls("shrink-0", class)), size, id, strings.TrimPrefix(svg, "<svg"))
}

func (e *Env) icon(id string) string {
	if e == nil || e.IconOf == nil {
		return "box"
	}
	return e.IconOf(id)
}

// Icon attributes.
type I struct {
	Name, Class string
	Stroke      string // width of the lines, that of the place it stands in without
	Attrs       A
}

func iconPath(name string) string {
	if p, ok := icons[name]; ok {
		return p
	}
	return icons["box"]
}

// B is a button.
type B struct {
	Label, Type, Color, Size, Class string
	Loading                         string // action whose run shows a spinner in the button
	Attrs                           A
}

var buttonSizes = map[string]string{
	"":      "",
	"sm":    "pk-btn--small",
	"feld":  "shrink-0 min-h-[42px]", // as high as a field
	"blatt": "pk-btn--wide",          // below the form of a guest page
}

// Blue is the main action of an area, "gray" every other one, "red" deletes: white with red words, the solid red is for the button of the question.
var buttonColors = map[string]string{"": "", "gray": "pk-btn--plain", "red": "pk-btn--delete"}

func (b B) class() string {
	return cls("pk-btn", buttonColors[b.Color], buttonSizes[b.Size], b.Class)
}

// In is an input or a select. With an error for Field it turns red.
type In struct {
	Field, Class string
	Attrs        A
}

// drawn says that the script of the design puts an element of its own around the field.
func (i In) drawn() bool {
	switch i.Attrs["type"] {
	case "number", "date", "time":
		return true
	}
	return false
}

// F is a field: label, input, help and error.
type F struct {
	Label, For, Field, Help, Class string
	Key                            string // wire:key, instead of For
	Required                       bool
	Badge, Below                   templ.Component
}

var ownMargin = regexp.MustCompile(`(^|\s)m[tby]?-`)

// H is the head of a page.
type H struct {
	Title           string
	Back, BackLabel string
	Logo            string // app id
	Badge, Sub      templ.Component
	Actions         templ.Component
}

// Page is a page with navigation.
type Page struct {
	*Env
	Title   string
	Active  string // menu entry: "dashboard", "apps", "settings", …
	User    string
	CSRF    string
	Error   string // messages from the request before
	Success string
}

// design is the address of a file of the design; the version makes a new ProxApps load it again.
func (p Page) design(file string) string { return "/pk95/" + file + "?v=" + url.QueryEscape(p.Version) }

func (p Page) title() string {
	if p.Title == "" {
		return "PK95 ProxApps"
	}
	return "PK95 ProxApps - " + p.Title
}

func initials(name string) string {
	r := []rune(name)
	return string(r[:min(2, len(r))])
}
