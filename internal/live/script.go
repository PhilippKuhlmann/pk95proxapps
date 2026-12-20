package live

import (
	"bytes"
	_ "embed"
	"net/http"
	"time"
)

// Livewire's browser script with Alpine, unchanged (MIT, see browser/LICENSE.md).
//
//go:embed browser/livewire.min.js
var script []byte

// ScriptVersion is Livewire's version of the script, for the address.
const ScriptVersion = "4.4.8"

// ServeScript sends the browser script.
func ServeScript(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
	w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
	http.ServeContent(w, r, "livewire.min.js", time.Time{}, bytes.NewReader(script))
}
