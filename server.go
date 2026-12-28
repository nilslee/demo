package main

import (
	"context"
	"embed"
	"html/template"
	"net/http"
	"sync/atomic"
	"time"
)

//go:embed web/index.html web/style.css
var webFiles embed.FS

var indexTmpl = template.Must(template.ParseFS(webFiles, "web/index.html"))

var styleCSS, _ = webFiles.ReadFile("web/style.css")

type server struct {
	store   Store
	counter *counter
	env     string
	baseURL string
	version string
	ready   *atomic.Bool
}

// routes serves four paths. Each other path gives 404, and each other method on these
// paths gives 405 (GET patterns also match HEAD).
func (s *server) routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", s.index)
	mux.HandleFunc("GET /style.css", s.style)
	mux.HandleFunc("GET /healthz", s.healthz)
	mux.HandleFunc("GET /readyz", s.readyz)
	return securityHeaders(mux)
}

func securityHeaders(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'self'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "no-referrer")
		h.ServeHTTP(w, r)
	})
}

type page struct {
	Version  string
	Env      string
	Visits   int64
	BaseURL  string
	Counting bool
}

// index shows the version, the environment and the visit count. A GET counts one visit,
// a HEAD does not.
func (s *server) index(w http.ResponseWriter, r *http.Request) {
	p := page{Version: s.version, Env: s.env, BaseURL: s.baseURL, Counting: s.ready.Load()}
	if r.Method == http.MethodGet {
		p.Visits = s.counter.Hit()
	} else {
		p.Visits = s.counter.total.Load() + s.counter.inflight.Load() + s.counter.pending.Load()
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_ = indexTmpl.Execute(w, p)
}

func (s *server) style(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "text/css; charset=utf-8")
	w.Header().Set("Cache-Control", "public, max-age=3600")
	_, _ = w.Write(styleCSS)
}

// healthz is the liveness probe: the process serves HTTP. It does not touch the database,
// so a database outage does not restart the pods.
func (s *server) healthz(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "text/plain")
	_, _ = w.Write([]byte("ok\n"))
}

// readyz is the readiness probe: migrations are done and the database answers.
func (s *server) readyz(w http.ResponseWriter, r *http.Request) {
	if !s.ready.Load() {
		http.Error(w, "migrations not done", http.StatusServiceUnavailable)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
	defer cancel()
	if err := s.store.Ping(ctx); err != nil {
		http.Error(w, "database unavailable", http.StatusServiceUnavailable)
		return
	}
	w.Header().Set("Content-Type", "text/plain")
	_, _ = w.Write([]byte("ready\n"))
}
