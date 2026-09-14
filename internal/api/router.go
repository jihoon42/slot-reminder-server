// Package api builds the HTTP handler: middleware, health endpoints and, as
// they are implemented, the handlers behind api/openapi.yaml (mounted under
// /v1 from the oapi-codegen generated ServerInterface).
package api

import (
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"
)

// Deps is everything the handlers need. Interfaces keep the package testable
// without a database.
type Deps struct {
	DB         Pinger
	Version    string
	TrustProxy bool // honour X-Forwarded-For / X-Real-IP (only behind a reverse proxy)
}

const maxBodyBytes = 1 << 20 // 1 MiB; timetables and settings are tiny

// New returns the root handler.
func New(d Deps) http.Handler {
	r := chi.NewRouter()
	r.Use(middleware.RequestID)
	if d.TrustProxy {
		r.Use(middleware.RealIP)
	}
	r.Use(requestLogger)
	r.Use(middleware.Recoverer)
	r.Use(middleware.Timeout(30 * time.Second))
	r.Use(middleware.RequestSize(maxBodyBytes))

	health := healthHandler(d.DB, d.Version)
	r.Get("/healthz", health) // for load balancers and uptime checks
	r.Route("/v1", func(v1 chi.Router) {
		v1.Get("/healthz", health)
		// Generated handlers (internal/apigen) are mounted here once they exist.
	})

	r.NotFound(func(w http.ResponseWriter, _ *http.Request) {
		writeError(w, http.StatusNotFound, "not_found", "no such route")
	})
	r.MethodNotAllowed(func(w http.ResponseWriter, _ *http.Request) {
		writeError(w, http.StatusMethodNotAllowed, "not_found", "method not allowed")
	})
	return r
}
