// Package api builds the HTTP handler: middleware, health endpoints and, as
// they are implemented, the handlers behind api/openapi.yaml (mounted under
// /v1 from the oapi-codegen generated ServerInterface).
package api

import (
	"context"
	"log/slog"
	"net/http"
	"net/url"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"

	"github.com/jihoon42/slot-reminder-server/internal/apigen"
	"github.com/jihoon42/slot-reminder-server/internal/dbgen"
)

// Deps is everything the handlers need. Interfaces keep the package testable
// without a database.
type Deps struct {
	DB         Pinger
	Queries    dbgen.DBTX // the pool; user data is read and written through sqlc
	Tx         TxRunner   // the pool again; multi-statement writes (timetable items) run in one transaction
	Version    string
	TrustProxy bool // honour X-Forwarded-For / X-Real-IP (only behind a reverse proxy)
	Auth       Auth // nil when INTRA_CLIENT_ID etc. are not configured: login answers 503
	Logger     *slog.Logger

	PublicBaseURL *url.URL         // where this server is reachable: feed URLs are minted from it; nil answers 503 on feed creation
	Now           func() time.Time // the clock (nil = time.Now); tests pin it for the feed's date window

	// DemoReset re-seeds the review account (internal/demo.Seed): DELETE /me on
	// it resets the data instead of deleting the account. nil answers 503.
	DemoReset func(ctx context.Context) error

	// Logtime is what GET /me/logtime tells the app about the logtime mirror
	// (logtime.go): whether the worker fills it, and the campus baselines.
	Logtime LogtimeConfig
	// Exams is the same for GET /me/exams (exams.go): for whom the worker
	// fills the exam mirror.
	Exams ExamsConfig
}

const maxBodyBytes = 1 << 20 // 1 MiB; timetables and settings are tiny

// New returns the root handler.
func New(d Deps) http.Handler {
	if d.Logger == nil {
		d.Logger = slog.Default()
	}
	r := chi.NewRouter()
	r.Use(middleware.RequestID)
	if d.TrustProxy {
		r.Use(middleware.RealIP)
	}
	r.Use(requestLogger)
	r.Use(middleware.Recoverer)
	r.Use(middleware.Timeout(30 * time.Second))
	r.Use(middleware.RequestSize(maxBodyBytes))

	// For load balancers and uptime checks (/v1/healthz is the spec's). HEAD
	// too: uptime monitors probe with it, and net/http drops the body itself.
	health := healthHandler(d.DB, d.Version)
	r.Get("/healthz", health)
	r.Head("/healthz", health)

	// The privacy policy and the support page (site.go): public, static,
	// linked from the App Store listing on this host.
	for path, body := range map[string][]byte{"/privacy": privacyPage, "/support": supportPage} {
		page := servePage(body)
		r.Get(path, page)
		r.Head(path, page)
	}

	h := &handlers{db: d.DB, version: d.Version, auth: d.Auth, limiter: newIPLimiter(codeAttemptsPerMinute), log: d.Logger,
		publicBaseURL: d.PublicBaseURL, now: d.Now, demoReset: d.DemoReset, logtime: d.Logtime, exams: d.Exams}
	if h.now == nil {
		h.now = time.Now
	}
	if d.Queries != nil {
		h.q = dbgen.New(d.Queries)
	}
	h.tx = d.Tx
	strict := apigen.NewStrictHandlerWithOptions(h, []apigen.StrictMiddlewareFunc{h.guard}, apigen.StrictHTTPServerOptions{
		RequestErrorHandlerFunc:  requestErrorHandler,
		ResponseErrorHandlerFunc: responseErrorHandler,
	})
	r.Route("/v1", func(v1 chi.Router) {
		apigen.HandlerWithOptions(strict, apigen.ChiServerOptions{BaseRouter: v1, ErrorHandlerFunc: requestErrorHandler})
	})

	r.NotFound(func(w http.ResponseWriter, _ *http.Request) {
		writeError(w, http.StatusNotFound, "not_found", "no such route")
	})
	r.MethodNotAllowed(func(w http.ResponseWriter, _ *http.Request) {
		writeError(w, http.StatusMethodNotAllowed, "not_found", "method not allowed")
	})
	return r
}
