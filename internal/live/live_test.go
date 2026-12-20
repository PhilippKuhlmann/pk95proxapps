package live

import (
	"encoding/json"
	"fmt"
	"html"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"

	"github.com/a-h/templ"
)

type item struct {
	Name string `json:"name"`
	Port int    `json:"port"`
}

type page struct {
	AppID   string   `live:"appId,locked"`
	Search  string   `live:"search" url:"q" except:""`
	Count   int      `live:"count"`
	Tags    []string `live:"tags"`
	Items   []item   `live:"items"`
	mounted bool
	secret  string
	updated []string
}

func (p *page) Mount(c *Ctx) error {
	p.mounted = true
	p.Items = []item{{Name: "web", Port: 80}}
	return nil
}

func (p *page) Updated(c *Ctx, path string) error {
	p.updated = append(p.updated, path)
	return nil
}

func (p *page) Render(c *Ctx) (templ.Component, error) {
	return templ.Join(templ.Raw("<section>"+templ.EscapeString(fmt.Sprintf("%s|%s|%d|%v|%v|%s", p.AppID, p.Search, p.Count, p.Tags, p.Items, c.Errors.First("count")))),
		c.Child("teil", "a", Params{"label": "x"}), templ.Raw("</section>")), nil
}

type part struct {
	Label string `live:"label"`
}

func (p *part) Render(c *Ctx) (templ.Component, error) {
	return templ.Raw("<p>" + p.Label + "</p>"), nil
}

type slow struct {
	ID     int `live:"id,locked"`
	loaded bool
}

func (s *slow) Mount(c *Ctx) error { s.loaded = true; return nil }
func (s *slow) Render(c *Ctx) (templ.Component, error) {
	return templ.Raw(fmt.Sprintf("<div>geladen %d %v</div>", s.ID, s.loaded)), nil
}
func (s *slow) Placeholder(c *Ctx) templ.Component { return templ.Raw("<div>Platzhalter</div>") }

func engine() *Engine {
	e := New([]byte("schlüssel"))
	e.CheckToken = func(r *http.Request, token string) bool { return token == "gut" }
	Register(e, "seite", func() *page { return &page{secret: "bleibt-hier"} }, Options[*page]{
		Actions: map[string]func(*page, *Ctx, Args) error{
			"add": func(p *page, c *Ctx, a Args) error { p.Count += int(a.Int(0)); c.Return(p.Count); return nil },
			"save": func(p *page, c *Ctx, a Args) error {
				c.ClearErrors()
				c.Errors.Add("count", "Zu klein.")
				c.Notice("error", "Nein")
				return nil
			},
			"leave": func(p *page, c *Ctx, a Args) error { c.Redirect("/weg", true); return nil },
		},
		Listeners: map[string]string{"neu": "$refresh"},
	})
	Register(e, "teil", func() *part { return &part{} }, Options[*part]{})
	Register(e, "langsam", func() *slow { return &slow{} }, Options[*slow]{Defer: true})
	return e
}

func render(t *testing.T, e *Engine, target, name string, p Params) string {
	t.Helper()
	view, err := e.Page(httptest.NewRequest("GET", target, nil), name, p)
	if err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	if err := view.Render(t.Context(), &b); err != nil {
		t.Fatal(err)
	}
	return b.String()
}

var snapshotAttr = regexp.MustCompile(`wire:snapshot="([^"]*)"`)

func snapshotOf(t *testing.T, page string) string {
	t.Helper()
	m := snapshotAttr.FindStringSubmatch(page)
	if m == nil {
		t.Fatalf("kein Zustand in %s", page)
	}
	return html.UnescapeString(m[1])
}

type answer struct {
	Snapshot string         `json:"snapshot"`
	Effects  map[string]any `json:"effects"`
}

func post(t *testing.T, e *Engine, token, snapshot string, updates map[string]any, calls ...call) (int, answer) {
	t.Helper()
	for i := range calls {
		if calls[i].Params == nil {
			calls[i].Params = []any{}
		}
	}
	body, _ := json.Marshal(map[string]any{"_token": token, "components": []any{
		map[string]any{"snapshot": snapshot, "updates": updates, "calls": calls},
	}})
	r := httptest.NewRequest("POST", e.Prefix+"/update", strings.NewReader(string(body)))
	r.Header.Set("X-Livewire", "1")
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	e.ServeHTTP(w, r)
	var out struct {
		Components []answer `json:"components"`
	}
	if w.Code == 200 {
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil || len(out.Components) != 1 {
			t.Fatalf("%v: %s", err, w.Body)
		}
		return w.Code, out.Components[0]
	}
	return w.Code, answer{}
}

func TestUpdateAndCall(t *testing.T) {
	e := engine()
	first := render(t, e, "/?q=abc", "seite", Params{"appId": "dns"})
	if !strings.Contains(first, "dns|abc|0|[]|[{web 80}]") {
		t.Fatal(first)
	}
	if strings.Contains(first, "bleibt-hier") {
		t.Fatal("ein Feld ohne live-Angabe verlässt den Server")
	}
	code, a := post(t, e, "gut", snapshotOf(t, first), map[string]any{
		"count": "7", "tags": []string{"x", "y"}, "items.0.port": "8080", "items.1": map[string]any{"name": "neu"},
	}, call{Method: "add", Params: []any{3}})
	if code != 200 {
		t.Fatal(code)
	}
	if h := a.Effects["html"].(string); !strings.Contains(h, "dns|abc|10|[x y]|[{web 8080} {neu 0}]") {
		t.Fatal(h)
	}
	if r := a.Effects["returns"].([]any); r[0] != 10.0 {
		t.Fatal(r)
	}
	// the child keeps its state: only a stand-in with the same id is sent
	if h := a.Effects["html"].(string); strings.Contains(h, "wire:snapshot") || !strings.Contains(h, `wire:key="a"`) {
		t.Fatal(h)
	}
	code, a = post(t, e, "gut", a.Snapshot, map[string]any{"items.0": removed}, call{Method: "$refresh"})
	if code != 200 || !strings.Contains(a.Effects["html"].(string), "[{neu 0}]") {
		t.Fatal(code, a.Effects)
	}
}

func TestRefusals(t *testing.T) {
	e := engine()
	snapshot := snapshotOf(t, render(t, e, "/", "seite", Params{"appId": "dns"}))
	for name, c := range map[string]struct {
		token, snapshot string
		updates         map[string]any
		calls           []call
		want            int
	}{
		"falsches Token":       {"schlecht", snapshot, nil, nil, 419},
		"veränderter Zustand":  {"gut", strings.Replace(snapshot, `"dns"`, `"ad"`, 1), nil, nil, 403},
		"veränderte Fehler":    {"gut", strings.Replace(snapshot, `"errors":{}`, `"errors":{"x":["y"]}`, 1), nil, nil, 403},
		"gesperrtes Feld":      {"gut", snapshot, map[string]any{"appId": "ad"}, nil, 403},
		"unbekanntes Feld":     {"gut", snapshot, map[string]any{"secret": "x"}, nil, 403},
		"Text statt Zahl":      {"gut", snapshot, map[string]any{"count": "viele"}, nil, 422},
		"nicht freigegeben":    {"gut", snapshot, nil, []call{{Method: "Mount"}}, 404},
		"unbekanntes Ereignis": {"gut", snapshot, nil, []call{{Method: "__dispatch", Params: []any{"alt", map[string]any{}}}}, 404},
		"bekanntes Ereignis":   {"gut", snapshot, nil, []call{{Method: "__dispatch", Params: []any{"neu", map[string]any{}}}}, 200},
	} {
		if code, _ := post(t, e, c.token, c.snapshot, c.updates, c.calls...); code != c.want {
			t.Errorf("%s: %d statt %d", name, code, c.want)
		}
	}
}

// The script replaces the list of children and writes the snapshot anew, with its own order of keys.
func TestSnapshotSurvivesTheBrowser(t *testing.T) {
	e := engine()
	snapshot := snapshotOf(t, render(t, e, "/", "seite", Params{"appId": "ä<&>\u2028"}))
	var s struct {
		Checksum string          `json:"checksum"`
		Memo     map[string]any  `json:"memo"`
		Data     json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal([]byte(snapshot), &s); err != nil {
		t.Fatal(err)
	}
	s.Memo["children"] = map[string]any{"a": []string{"p", "abc"}, "böse": []string{"img src=x", "1"}}
	again, _ := json.Marshal(s)
	code, a := post(t, e, "gut", string(again), nil, call{Method: "$refresh"})
	if code != 200 || !strings.Contains(a.Effects["html"].(string), `<p wire:id="abc"`) {
		t.Fatal(code, a.Effects)
	}
	if strings.Contains(a.Effects["html"].(string), "img src") {
		t.Fatal("ein gefälschtes Kind steht in der Seite")
	}
}

func TestErrorsNoticeAndRedirect(t *testing.T) {
	e := engine()
	snapshot := snapshotOf(t, render(t, e, "/", "seite", nil))
	_, a := post(t, e, "gut", snapshot, nil, call{Method: "save"})
	if !strings.Contains(a.Effects["html"].(string), "Zu klein.") {
		t.Fatal(a.Effects)
	}
	d := a.Effects["dispatches"].([]any)[0].(map[string]any)
	if d["name"] != "notice" || d["params"].(map[string]any)["text"] != "Nein" {
		t.Fatal(d)
	}
	// the error stays until the next check
	_, a = post(t, e, "gut", a.Snapshot, nil, call{Method: "$refresh"})
	if !strings.Contains(a.Effects["html"].(string), "Zu klein.") {
		t.Fatal(a.Effects)
	}
	_, a = post(t, e, "gut", a.Snapshot, nil, call{Method: "leave"})
	if a.Effects["redirect"] != "/weg" || a.Effects["html"] != nil {
		t.Fatal(a.Effects)
	}
	if !strings.Contains(a.Snapshot, `"a":["p"`) {
		t.Fatal("ohne Darstellung gehen die Kinder verloren")
	}
}

func TestDeferred(t *testing.T) {
	e := engine()
	first := render(t, e, "/", "langsam", Params{"id": 5})
	if !strings.Contains(first, "Platzhalter") || !strings.Contains(first, "x-init") {
		t.Fatal(first)
	}
	snapshot := snapshotOf(t, first)
	if code, _ := post(t, e, "gut", snapshot, nil, call{Method: "$refresh"}); code != 403 {
		t.Fatalf("vor dem Laden: %d", code)
	}
	_, a := post(t, e, "gut", snapshot, nil, call{Method: "__lazyLoad", Params: []any{""}})
	if !strings.Contains(a.Effects["html"].(string), "geladen 5 true") {
		t.Fatal(a.Effects)
	}
	_, a = post(t, e, "gut", a.Snapshot, nil, call{Method: "__lazyLoad", Params: []any{""}})
	if !strings.Contains(a.Effects["html"].(string), "geladen 5 false") {
		t.Fatal("ein zweites Laden ruft Mount noch einmal auf")
	}
}

func TestFieldAndActionShareNoName(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Error("a field and an action with the same name are accepted")
		}
	}()
	Register(New([]byte("key")), "twice", func() *page { return &page{} }, Options[*page]{Actions: map[string]func(*page, *Ctx, Args) error{
		"search": func(*page, *Ctx, Args) error { return nil }}})
}
