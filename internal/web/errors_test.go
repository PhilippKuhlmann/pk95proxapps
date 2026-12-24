package web

import (
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
)

// The error pages of the web interface are pages of the design, in German; scripts get JSON.
func TestErrorPagesInTheDesign(t *testing.T) {
	b := start(t, nil)
	for code, title := range map[int]string{403: "Kein Zugriff", 404: "Seite nicht gefunden", 419: "Seite abgelaufen", 429: "Zu viele Anfragen", 500: "Interner Fehler"} {
		t.Run(strconv.Itoa(code), func(t *testing.T) {
			w := httptest.NewRecorder()
			b.server.fail(w, httptest.NewRequest("GET", "/settings", nil), code, "")
			body := w.Body.String()
			for _, want := range []string{`<html lang="de">`, "<title>PK95 ProxApps - " + title + "</title>", `class="pk"`, "pk-sheetpage", "/pk95/logos/proxapps.svg",
				"<h1>" + title + "</h1>", errorTexts[code], "<span>" + strconv.Itoa(code) + "</span>"} {
				if !strings.Contains(body, want) {
					t.Errorf("es fehlt %q", want)
				}
			}
			if w.Code != code || !strings.HasPrefix(w.Header().Get("Content-Type"), "text/html") {
				t.Error(w.Code, w.Header())
			}
			r := httptest.NewRequest("GET", "/api/apps", nil)
			w = httptest.NewRecorder()
			b.server.fail(w, r, code, "kaputt")
			if w.Code != code || w.Header().Get("Content-Type") != "application/json" || !strings.Contains(w.Body.String(), `"error":"kaputt"`) {
				t.Error("API:", w.Code, w.Body.String())
			}
		})
	}
	// as the server really answers
	if res, body := b.get("/gibt-es-nicht"); res.StatusCode != http.StatusNotFound || !strings.Contains(body, errorTexts[404]) || !strings.Contains(body, "Zur Startseite") {
		t.Errorf("404: %d", res.StatusCode)
	}
}
