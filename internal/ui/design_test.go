package ui

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// The look comes from PK95 Design: colours have one name each (resources/css/app.css maps them to the design) and
// switch between light and dark by themselves. A numbered Tailwind colour, a "dark:", a colour code or a class of
// the old kit in a page would not follow it.
var forbidden = regexp.MustCompile(`\b(bg|text|border|ring|fill|stroke|divide|from|to|outline|accent|shadow|placeholder)-(gray|slate|zinc|neutral|red|orange|amber|yellow|lime|green|emerald|teal|cyan|sky|blue|indigo|violet|purple|pink|rose|cerulean|chathams-blue)-\d{2,3}\b|\bdark:|#[0-9a-fA-F]{6}\b|#[0-9a-fA-F]{3}\b|\bfont-(CoconPro|DINPro)|netzplan-raster|\bbar-btn\b|seitenlayout|pk95\.(css|js)\b|icons\.json|ui-kit`)

func TestPagesUseTheDesign(t *testing.T) {
	files := 0
	for _, root := range []string{"..", "../../resources/js"} {
		err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() && (d.Name() == "demo" || d.Name() == "pvetest" || d.Name() == "testdata" || d.Name() == "browser") { // made-up servers and Livewire's own script, not pages
				return fs.SkipDir
			}
			page := strings.HasSuffix(path, ".templ") || strings.HasSuffix(path, ".js") ||
				strings.HasSuffix(path, ".go") && !strings.HasSuffix(path, "_templ.go") && !strings.HasSuffix(path, "_test.go")
			if d.IsDir() || !page {
				return nil
			}
			files++
			raw, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			for i, line := range strings.Split(string(raw), "\n") {
				if found := forbidden.FindString(line); found != "" {
					t.Errorf("%s:%d: %s gehört nicht zum PK95 Design", path, i+1, found)
				}
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	if files < 40 {
		t.Fatalf("nur %d Dateien geprüft", files)
	}
}

// Colour codes stand only where resources/css/app.css gives the design's colours their names; the files of the old
// kit are gone and its folders do not come back.
func TestNothingOfTheOldKitIsLeft(t *testing.T) {
	for _, old := range []string{"../../resources/ui-kit", "../../public/fonts", "../../public/img", "../../public/ui"} {
		if _, err := os.Stat(old); err == nil {
			t.Errorf("%s gibt es wieder", old)
		}
	}
	raw, err := os.ReadFile("../../resources/css/app.css")
	if err != nil {
		t.Fatal(err)
	}
	css := string(raw)
	theme := regexp.MustCompile(`(?s)@theme inline \{.*?\n\}`).FindString(css)
	if theme == "" {
		t.Fatal("kein @theme in app.css")
	}
	if found := regexp.MustCompile(`#[0-9a-fA-F]{3,8}\b`).FindAllString(strings.Replace(css, theme, "", 1), -1); len(found) > 0 {
		t.Errorf("Farbcodes außerhalb der Farbnamen: %v", found)
	}
	// the copy of the design is that of pk95design, with only this app's logo and drawing
	for dir, want := range map[string][]string{"../../public/pk95/logos": {"proxapps.svg"}, "../../public/pk95/plans": {"proxapps-dark.svg", "proxapps.svg"}} {
		entries, err := os.ReadDir(dir)
		if err != nil {
			t.Fatal(err)
		}
		var names []string
		for _, e := range entries {
			names = append(names, e.Name())
		}
		if strings.Join(names, " ") != strings.Join(want, " ") {
			t.Errorf("%s: %v", dir, names)
		}
	}
}
