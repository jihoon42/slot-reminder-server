package api

import (
	"context"
	"net/http"
	"strings"

	"github.com/jihoon42/slot-reminder-server/internal/apigen"
	"github.com/jihoon42/slot-reminder-server/internal/auth"
)

// Auth is what the handlers need from internal/auth. An interface so the
// handler tests run without a database.
type Auth interface {
	StartLogin(platform string) (string, error)
	FinishLogin(ctx context.Context, p auth.CallbackParams) (string, error)
	Exchange(ctx context.Context, code string, appVersion *string) (auth.Session, error)
	DemoLogin(ctx context.Context, code string) (auth.Session, error)
	Authenticate(ctx context.Context, token string) (auth.Principal, error)
	Logout(ctx context.Context, sessionID int64) error
	User(ctx context.Context, id int64) (auth.User, error)
	UpdateUser(ctx context.Context, id int64, timezone, locale *string) (auth.User, error)
	DeleteUser(ctx context.Context, id int64) error
}

// Operations reachable without a session (api/openapi.yaml: security: []).
// Everything else needs a bearer token. Keyed by the generated method name.
var publicOps = map[string]bool{
	"GetHealth":         true,
	"StartLogin":        true,
	"FinishLogin":       true,
	"ExchangeLoginCode": true,
	"DemoLogin":         true,
	"GetFeedCalendar":   true, // the feed token in the URL is the credential
}

// Operations that accept a guessable secret and are throttled per IP.
var throttledOps = map[string]bool{
	"ExchangeLoginCode": true,
	"DemoLogin":         true,
}

type principalKey struct{}

// principalFrom returns the authenticated user of the request. Handlers of
// protected operations can rely on it being present.
func principalFrom(ctx context.Context) (auth.Principal, bool) {
	p, ok := ctx.Value(principalKey{}).(auth.Principal)
	return p, ok
}

// guard is the strict middleware in front of every operation: it throttles
// the code endpoints, lets public operations through, and resolves the
// bearer token into a Principal for the rest.
func (h *handlers) guard(next apigen.StrictHandlerFunc, op string) apigen.StrictHandlerFunc {
	return func(ctx context.Context, w http.ResponseWriter, r *http.Request, req any) (any, error) {
		if throttledOps[op] && !h.limiter.Allow(clientIP(r)) {
			return nil, &HTTPError{Status: http.StatusTooManyRequests, Code: CodeRateLimited, Message: "too many attempts, slow down"}
		}
		if publicOps[op] {
			return next(ctx, w, r, req)
		}
		if h.auth == nil {
			return nil, errAuthOffline
		}
		p, err := h.auth.Authenticate(ctx, bearerToken(r))
		if err != nil {
			return nil, err
		}
		return next(context.WithValue(ctx, principalKey{}, p), w, r, req)
	}
}

func bearerToken(r *http.Request) string {
	const prefix = "bearer "
	v := r.Header.Get("Authorization")
	if len(v) > len(prefix) && strings.EqualFold(v[:len(prefix)], prefix) {
		return strings.TrimSpace(v[len(prefix):])
	}
	return ""
}
