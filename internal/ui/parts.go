package ui

import (
	"context"
	"io"
	"maps"

	"github.com/a-h/templ"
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

// Q is a question before something happens; OK is the script that runs on yes.
type Q struct {
	Title, Text, Button, OK string
	Blue                    bool // nothing gets lost
}

// Ask makes a button ask first ($store.confirm in the UI kit).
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

// Note is a callout.
type Note struct {
	Title, Class string
	Warn         bool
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

func (b IB) icon() string { return cls(when(b.Big, "h-5 w-5", "h-4 w-4"), b.Turn) }

func (b IB) class() string {
	tone := "text-cerulean-600 hover:border-cerulean-300 hover:bg-cerulean-50 focus:ring-cerulean-500 dark:text-cerulean-400"
	switch b.Tone {
	case "red":
		tone = "text-red-600 hover:border-red-300 hover:bg-red-50 focus:ring-red-500 dark:text-red-400"
	case "gray":
		tone = "text-gray-600 hover:border-gray-300 hover:bg-gray-50 focus:ring-cerulean-500 dark:text-gray-300"
	}
	return "inline-flex h-9 w-9 shrink-0 items-center justify-center rounded-lg border border-gray-200 bg-white shadow-xs transition-colors focus:outline-hidden focus:ring-2 focus:ring-offset-2 disabled:opacity-50 dark:border-gray-600 dark:bg-gray-800 dark:hover:bg-gray-700 dark:focus:ring-offset-gray-800 " + tone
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

type pill struct {
	label, class string
	busy         bool
}

const (
	pillGray  = "bg-gray-100 text-gray-700 dark:bg-gray-700 dark:text-gray-200"
	pillPale  = "bg-gray-100 text-gray-500 dark:bg-gray-700 dark:text-gray-400"
	pillGreen = "bg-green-100 text-green-800 dark:bg-green-900 dark:text-green-100"
	pillAmber = "bg-amber-100 text-amber-900 dark:bg-amber-900 dark:text-amber-100"
)

var pills = map[string]pill{
	"queued":    {"Eingeplant", pillGray, false},
	"success":   {"Erfolgreich", pillGreen, false},
	"cancelled": {"Abgebrochen", pillAmber, false},
	"removed":   {"Entfernt", pillPale, false},
	"running":   {"Läuft", pillGreen, false},
	"failed":    {"Fehler", "bg-rose-100 text-rose-800 dark:bg-rose-900 dark:text-rose-100", false},
	"removing":  {"Wird entfernt", pillPale, true},
}

func pillOf(status string) pill {
	if p, ok := pills[status]; ok {
		return p
	}
	return pill{label: status, class: pillGray}
}
