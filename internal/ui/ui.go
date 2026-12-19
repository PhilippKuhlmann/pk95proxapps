// Package ui holds the parts all pages share. They are the Blade components of 1.x, one function
// each, with the same markup and classes.
package ui

import (
	"encoding/json"
	"fmt"
	"io/fs"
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
	return env, nil
}

// Icon attributes.
type I struct {
	Name, Class string
	Stroke      string // width of the lines, 1.5 without
	Own         bool   // Class has the size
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
	"":      "inline-flex px-4 py-2 text-sm",
	"sm":    "inline-flex px-3 py-1.5 text-xs",
	"feld":  "inline-flex shrink-0 whitespace-nowrap px-3 py-2 text-sm leading-6 border border-transparent", // as high as a field
	"blatt": "flex w-full px-4 py-2.5",                                                                      // below the form of a guest page
}

var buttonColors = map[string]string{
	"":     "bg-cerulean-600 text-white hover:bg-cerulean-700 focus:ring-cerulean-500",
	"tint": "border border-cerulean-300 bg-white text-cerulean-700 shadow-none hover:bg-cerulean-100 focus:ring-cerulean-500 dark:bg-transparent dark:border-cerulean-700 dark:text-cerulean-300 dark:hover:bg-cerulean-900/30",
	"red":  "bg-red-600 text-white hover:bg-red-700 focus:ring-red-500",
	"gray": "bg-white text-gray-700 border border-gray-300 hover:bg-gray-50 focus:ring-cerulean-500 dark:bg-gray-700 dark:text-gray-200 dark:border-gray-600 dark:hover:bg-gray-600",
}

func (b B) class() string {
	return cls("items-center justify-center gap-1.5 rounded-lg font-DINPro-bold shadow-xs transition-colors focus:outline-hidden focus:ring-2 focus:ring-offset-2 disabled:opacity-50 dark:focus:ring-offset-gray-800",
		buttonSizes[b.Size], buttonColors[b.Color], b.Class)
}

// In is an input, a select or a text area. With an error for Field it turns red.
type In struct {
	Field, Class string
	Attrs        A
}

const (
	inputOK     = "border-gray-300 dark:border-gray-700 focus:border-cerulean-500 focus:ring-cerulean-500"
	inputWrong  = "border-red-500 dark:border-red-500 focus:border-red-500 focus:ring-red-500"
	selectClass = "w-full rounded-lg border bg-white px-3 py-2 text-base shadow-xs dark:bg-gray-700 text-gray-900 dark:text-gray-100 disabled:opacity-60"
	selectOK    = "border-gray-300 dark:border-gray-700 focus:border-cerulean-500 dark:focus:border-cerulean-500 focus:ring-cerulean-500"
)

// F is a field: label, input, help and error.
type F struct {
	Label, For, Field, Help, Class string
	Key                            string // wire:key, for a field that comes and goes
	Required                       bool
	Badge, Below                   templ.Component
}

var ownMargin = regexp.MustCompile(`(^|\s)m[tby]?-`)

func errorClass(class string, banner bool) string {
	look, margin := "text-xs text-red-600 dark:text-red-400", "mt-1.5"
	if banner {
		look = "gap-2 rounded-lg border border-red-200 bg-red-50 px-3 py-2 text-sm text-red-700 dark:border-red-900 dark:bg-red-950 dark:text-red-300"
		margin = "mb-4"
	}
	if ownMargin.MatchString(class) {
		margin = ""
	}
	return cls("flex items-start gap-1.5", look, margin, class)
}

// H is the head of a page.
type H struct {
	Title           string
	Back, BackLabel string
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

func (p Page) title() string {
	if p.Title == "" {
		return "PK95 ProxApps"
	}
	return p.Title + " · PK95 ProxApps"
}

func initials(name string) string {
	r := []rune(name)
	return string(r[:min(2, len(r))])
}
