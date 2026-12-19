// Package catalog reads the apps: every one lives in <id>/ with an app.yaml and an install script.
package catalog

import (
	"cmp"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"go.yaml.in/yaml/v3"

	"pk95proxapps/internal/doc"
)

// App is one app of the catalog.
type App struct {
	ID, Name, Summary, Description, Category, Version, Website, Source string

	Hostname, Template string // suggested name; package of the container template
	Resources          Resources
	Unprivileged       bool
	Nesting            bool
	OnBoot             bool
	Tags               []string
	Params             []Param
	Ports              []Port
	InstallScript      string
	Notes              string
	Icon               string // file name below the app's directory, "" = none

	Healthcheck doc.Doc // url or tcp, timeout
	Access      doc.Doc // url, user, password_param
	Proxy       doc.Doc // target for PK95 Core's reverse proxy: url, subdomain, domain_param

	UpdateScript     string // "" = only the Debian packages are updated
	InstalledVersion string // command that prints the installed version
	LatestURL        string // JSON with the newest version
	LatestKey        string // path in it

	dir string
}

type Resources struct {
	Cores  int `json:"cores"`
	Memory int `json:"memory"`
	Swap   int `json:"swap"`
	Disk   int `json:"disk"`
}

type Port struct {
	Port  string `json:"port"`
	Proto string `json:"proto"`
	Label string `json:"label"`
}

type Option struct {
	Value string `json:"value"`
	Label string `json:"label"`
}

// Param is something the user is asked for before the installation.
type Param struct {
	Key, Label, Type, Help string
	Default                any
	Required, Generate     bool
	MinLength              int
	Pattern                string
	Min, Max               *int
	Options                []Option

	pattern *regexp.Regexp
}

// Secret says that the value is never shown and stored encrypted.
func (p Param) Secret() bool { return p.Type == "password" }

// Matches compares the whole value with the pattern; without one everything fits.
func (p Param) Matches(v string) bool { return p.pattern == nil || p.pattern.MatchString(v) }

var paramTypes = []string{"text", "password", "number", "boolean", "select"}

// Param finds a parameter, nil when there is none.
func (a *App) Param(key string) *Param {
	if i := slices.IndexFunc(a.Params, func(p Param) bool { return p.Key == key }); i >= 0 {
		return &a.Params[i]
	}
	return nil
}

// Problem is an app that could not be read.
type Problem struct {
	File  string `json:"file"`
	Error string `json:"error"`
}

// Catalog holds the apps of a directory.
type Catalog struct {
	files fs.FS
	every time.Duration // read again after this time, 0 = never changes

	mu       sync.Mutex
	read     time.Time
	apps     []*App // by category and name
	problems []Problem
}

// New reads a catalog; a directory on disk may change while the program runs.
func New(files fs.FS, changing bool) *Catalog {
	c := &Catalog{files: files}
	if changing {
		c.every = 2 * time.Second
	}
	return c
}

func (c *Catalog) load() ([]*App, []Problem) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.read.IsZero() && (c.every == 0 || time.Since(c.read) < c.every) {
		return c.apps, c.problems
	}
	entries, _ := fs.ReadDir(c.files, ".") // no directory: an empty catalog
	found := map[string]*App{}
	problems := []Problem{}
	for _, e := range entries {
		file := e.Name() + "/app.yaml"
		if strings.HasPrefix(e.Name(), ".") || !isFile(c.files, file) {
			continue
		}
		app, err := readApp(c.files, e.Name())
		if err != nil {
			problems = append(problems, Problem{File: file, Error: err.Error()})
			continue
		}
		found[app.ID] = app
	}
	apps := make([]*App, 0, len(found))
	for _, a := range found {
		apps = append(apps, a)
	}
	slices.SortFunc(apps, func(a, b *App) int {
		return cmp.Or(cmp.Compare(a.Category, b.Category), cmp.Compare(a.Name, b.Name), cmp.Compare(a.ID, b.ID))
	})
	c.read, c.apps, c.problems = time.Now(), apps, problems
	return apps, problems
}

// All are the apps by category and name.
func (c *Catalog) All() []*App { apps, _ := c.load(); return apps }

// Problems are the apps that could not be read.
func (c *Catalog) Problems() []Problem { _, p := c.load(); return p }

// Get finds an app, nil when there is none.
func (c *Catalog) Get(id string) *App {
	for _, a := range c.All() {
		if a.ID == id {
			return a
		}
	}
	return nil
}

// IconFile reads an app's icon and its content type; fs.ErrNotExist without one.
func (c *Catalog) IconFile(id string) ([]byte, string, error) {
	a := c.Get(id)
	if a == nil || a.Icon == "" {
		return nil, "", fs.ErrNotExist
	}
	raw, err := fs.ReadFile(c.files, path.Join(a.dir, a.Icon))
	kind := "image/svg+xml"
	if strings.HasSuffix(a.Icon, ".png") {
		kind = "image/png"
	}
	return raw, kind, err
}

var placeholder = regexp.MustCompile(`\{([A-Za-z_][A-Za-z0-9_]*)\}`)

// Render fills in {NAME}; unknown names stay as they are.
func Render(text string, values map[string]string) string {
	return placeholder.ReplaceAllStringFunc(text, func(m string) string {
		if v, ok := values[m[1:len(m)-1]]; ok {
			return v
		}
		return m
	})
}

// ---- reading ---------------------------------------------------------------------------------

var (
	validID  = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{1,40}$`)
	validKey = regexp.MustCompile(`^[A-Z][A-Z0-9_]{0,40}$`)
)

func isFile(files fs.FS, name string) bool {
	info, err := fs.Stat(files, name)
	return err == nil && info.Mode().IsRegular()
}

func text(d doc.Doc, key, def string) string {
	if d[key] == nil {
		return def
	}
	return d.Str(key)
}

func number(d doc.Doc, key string, def int) int {
	if n, ok := d.IntOK(key); ok {
		return n
	}
	return def
}

func optional(d doc.Doc, key string) *int {
	if n, ok := d.IntOK(key); ok {
		return &n
	}
	return nil
}

// script reads a file next to app.yaml.
func script(files fs.FS, dir, name, what string) (string, error) {
	if strings.Contains(name, "..") || !isFile(files, path.Join(dir, name)) {
		return "", fmt.Errorf("%s '%s' fehlt", what, name)
	}
	raw, err := fs.ReadFile(files, path.Join(dir, name))
	return string(raw), err
}

func readApp(files fs.FS, dir string) (*App, error) {
	content, err := fs.ReadFile(files, dir+"/app.yaml")
	if err != nil {
		return nil, err
	}
	var parsed any
	if err := yaml.Unmarshal(content, &parsed); err != nil {
		return nil, err
	}
	fields, _ := parsed.(map[string]any)
	raw := doc.Doc(fields)

	a := &App{
		ID: text(raw, "id", dir), Summary: raw.Str("summary"), Description: strings.TrimSpace(raw.Str("description")),
		Category: text(raw, "category", "Sonstiges"), Version: text(raw, "version", "latest"),
		Website: raw.Str("website"), Source: raw.Str("source"), Notes: strings.TrimSpace(raw.Str("notes")),
		Template:    text(raw.Sub("os"), "template", "debian-13-standard"),
		Healthcheck: raw.Sub("healthcheck"), Access: raw.Sub("access"), Proxy: raw.Sub("proxy"),
		Tags: []string{}, Params: []Param{}, Ports: []Port{}, dir: dir,
	}
	if !validID.MatchString(a.ID) {
		return nil, fmt.Errorf("ungültige id '%s'", a.ID)
	}
	a.Name, a.Hostname = text(raw, "name", a.ID), text(raw, "hostname", a.ID)
	if a.InstallScript, err = script(files, dir, text(raw, "install", "install.sh"), "Installationsskript"); err != nil {
		return nil, err
	}

	updates := raw.Sub("updates")
	if name := updates.Str("script"); name != "" {
		if a.UpdateScript, err = script(files, dir, name, "Update-Skript"); err != nil {
			return nil, err
		}
	}
	a.InstalledVersion = strings.TrimSpace(updates.Str("installed_version"))
	a.LatestURL, a.LatestKey = updates.Sub("latest_version").Str("url"), updates.Sub("latest_version").Str("json")

	res := raw.Sub("resources")
	a.Resources = Resources{number(res, "cores", 1), number(res, "memory", 512), number(res, "swap", 512), number(res, "disk", 4)}
	lxc := raw.Sub("lxc")
	a.Unprivileged, a.Nesting, a.OnBoot = lxc.BoolOr("unprivileged", true), lxc.BoolOr("nesting", true), lxc.BoolOr("onboot", true)
	for _, t := range raw.Strings("tags") {
		a.Tags = append(a.Tags, strings.ToLower(t))
	}
	for _, p := range docs(raw, "ports") {
		a.Ports = append(a.Ports, Port{p.Str("port"), text(p, "proto", "tcp"), p.Str("label")})
	}
	params, _ := raw["parameters"].([]any)
	for _, v := range params {
		fields, _ := v.(map[string]any)
		p, err := readParam(fields)
		if err != nil {
			return nil, err
		}
		a.Params = append(a.Params, p)
	}
	for _, name := range []string{"icon.svg", "icon.png"} {
		if isFile(files, dir+"/"+name) {
			a.Icon = name
			break
		}
	}
	return a, nil
}

func docs(d doc.Doc, key string) []doc.Doc {
	var out []doc.Doc
	list, _ := d[key].([]any)
	for _, v := range list {
		if m, ok := v.(map[string]any); ok {
			out = append(out, m)
		}
	}
	return out
}

func readParam(d doc.Doc) (Param, error) {
	if d["key"] == nil || d["label"] == nil {
		return Param{}, errors.New("Parameter ohne 'key' oder 'label'")
	}
	p := Param{
		Key: d.Str("key"), Label: d.Str("label"), Type: text(d, "type", "text"), Help: d.Str("help"),
		Default: d["default"], Required: d.Bool("required"), Generate: d.Bool("generate"),
		MinLength: d.Int("min_length"), Pattern: d.Str("pattern"), Min: optional(d, "min"), Max: optional(d, "max"),
		Options: []Option{},
	}
	if !validKey.MatchString(p.Key) {
		return p, fmt.Errorf("ungültiger Parameter-Schlüssel '%s'", p.Key)
	}
	if !slices.Contains(paramTypes, p.Type) {
		return p, fmt.Errorf("unbekannter Parametertyp '%s'", p.Type)
	}
	if p.Pattern != "" {
		var err error
		if p.pattern, err = regexp.Compile(`^(?:` + p.Pattern + `)$`); err != nil {
			return p, fmt.Errorf("unlesbares Muster beim Parameter '%s'", p.Key)
		}
	}
	options, _ := d["options"].([]any)
	for _, o := range options {
		if m, ok := o.(map[string]any); ok {
			value := doc.Doc(m).Str("value")
			p.Options = append(p.Options, Option{value, text(m, "label", value)})
		} else {
			p.Options = append(p.Options, Option{doc.Text(o), doc.Text(o)})
		}
	}
	return p, nil
}
