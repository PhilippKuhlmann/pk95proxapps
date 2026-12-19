// Package web is what the program answers over HTTP: the API for PK95 Core and the own interface.
package web

import (
	"io"
	"net/http"

	"pk95proxapps/internal/api"
	"pk95proxapps/internal/engine"
)

type Server struct {
	engine *engine.Engine
	api    *api.API
}

func New(e *engine.Engine) *Server { return &Server{engine: e, api: api.New(e)} }

func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /up", func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "ok\n") })
	mux.Handle("/core/", s.api.Core())
	mux.Handle("/api/", s.api.Core())
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if s.engine.Config.Core {
			plain(w, http.StatusNotFound, "PK95 ProxApps wird über PK95 Core verwaltet.")
			return
		}
		http.NotFound(w, r)
	})
	return headers(mux)
}

func plain(w http.ResponseWriter, status int, text string) {
	w.Header().Set("Content-Type", "text/plain; charset=UTF-8")
	w.WriteHeader(status)
	_, _ = io.WriteString(w, text)
}

// headers are on every answer.
func headers(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Frame-Options", "DENY")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "same-origin")
		next.ServeHTTP(w, r)
	})
}
