package api

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/jihoon42/slot-reminder-server/internal/apigen"
	"github.com/jihoon42/slot-reminder-server/internal/auth"
	"github.com/jihoon42/slot-reminder-server/internal/dbgen"
)

// handlers implements apigen.StrictServerInterface. Each method maps the
// generated request object to a service call and the result to a generated
// response object; every failure is returned as an error and rendered by
// responseErrorHandler.
type handlers struct {
	db      Pinger
	q       *dbgen.Queries // nil only in tests without a database
	tx      TxRunner       // nil only in tests without a database
	version string
	auth    Auth // nil when the server runs without 42 credentials
	limiter *ipLimiter
	log     *slog.Logger
	now     func() time.Time

	demoReset func(ctx context.Context) error // nil when not wired: the demo account's DELETE /me answers 503

	publicBaseURL *url.URL // nil when PUBLIC_BASE_URL is not configured
	logtime       LogtimeConfig
	exams         ExamsConfig

	zonesMu sync.Mutex
	zones   map[string]*time.Location // users' time zones, loaded once each
}

const (
	healthPingTimeout     = 2 * time.Second
	codeAttemptsPerMinute = 10
)

// ---------------------------------------------------------------- system

func (h *handlers) GetHealth(ctx context.Context, _ apigen.GetHealthRequestObject) (apigen.GetHealthResponseObject, error) {
	ctx, cancel := context.WithTimeout(ctx, healthPingTimeout)
	defer cancel()
	if err := h.db.Ping(ctx); err != nil {
		h.log.Warn("health: database ping failed", "err", err)
		return nil, &HTTPError{Status: http.StatusServiceUnavailable, Code: CodeInternal, Message: "database unavailable"}
	}
	return apigen.GetHealth200JSONResponse{Status: apigen.Ok, Version: &h.version}, nil
}

// ---------------------------------------------------------------- auth

func (h *handlers) StartLogin(ctx context.Context, req apigen.StartLoginRequestObject) (apigen.StartLoginResponseObject, error) {
	if h.auth == nil {
		return apigen.StartLogin400TexthtmlResponse{Body: strings.NewReader(page("Login unavailable", "This server has no 42 application configured."))}, nil
	}
	u, err := h.auth.StartLogin(string(req.Params.Platform))
	if err != nil {
		return apigen.StartLogin400TexthtmlResponse{Body: strings.NewReader(page("Login could not start", "Unknown platform. Please update the app and try again."))}, nil
	}
	return apigen.StartLogin302Response{Headers: apigen.StartLogin302ResponseHeaders{Location: &u}}, nil
}

func (h *handlers) FinishLogin(ctx context.Context, req apigen.FinishLoginRequestObject) (apigen.FinishLoginResponseObject, error) {
	if h.auth == nil {
		return apigen.FinishLogin400TexthtmlResponse{Body: strings.NewReader(page("Login unavailable", "This server has no 42 application configured."))}, nil
	}
	p := auth.CallbackParams{State: req.Params.State}
	if req.Params.Code != nil {
		p.Code = *req.Params.Code
	}
	if req.Params.Error != nil {
		p.Error = *req.Params.Error
	}
	if req.Params.ErrorDescription != nil {
		p.ErrorDescription = *req.Params.ErrorDescription
	}
	u, err := h.auth.FinishLogin(ctx, p)
	if err != nil {
		// Only an invalid/expired state ends here: the browser cannot be sent
		// back to an app we cannot vouch for.
		h.log.Info("login: rejected callback", "err", err)
		return apigen.FinishLogin400TexthtmlResponse{Body: strings.NewReader(page("Login expired",
			"This login link is no longer valid. Please go back to the app and start again."))}, nil
	}
	return apigen.FinishLogin302Response{Headers: apigen.FinishLogin302ResponseHeaders{Location: &u}}, nil
}

func (h *handlers) ExchangeLoginCode(ctx context.Context, req apigen.ExchangeLoginCodeRequestObject) (apigen.ExchangeLoginCodeResponseObject, error) {
	if h.auth == nil {
		return nil, errAuthOffline
	}
	if req.Body == nil || req.Body.Code == "" {
		return nil, badRequest("code is required", nil)
	}
	sess, err := h.auth.Exchange(ctx, req.Body.Code, nil)
	if err != nil {
		return nil, err
	}
	return apigen.ExchangeLoginCode200JSONResponse(sessionResponse(sess)), nil
}

func (h *handlers) DemoLogin(ctx context.Context, req apigen.DemoLoginRequestObject) (apigen.DemoLoginResponseObject, error) {
	if h.auth == nil {
		return nil, errAuthOffline
	}
	if req.Body == nil || req.Body.Code == "" {
		return nil, badRequest("code is required", nil)
	}
	sess, err := h.auth.DemoLogin(ctx, req.Body.Code)
	if err != nil {
		return nil, err
	}
	return apigen.DemoLogin200JSONResponse(sessionResponse(sess)), nil
}

func (h *handlers) Logout(ctx context.Context, _ apigen.LogoutRequestObject) (apigen.LogoutResponseObject, error) {
	p, _ := principalFrom(ctx)
	if err := h.auth.Logout(ctx, p.SessionID); err != nil {
		return nil, err
	}
	return apigen.Logout204Response{}, nil
}

// ---------------------------------------------------------------- me

func (h *handlers) GetMe(ctx context.Context, _ apigen.GetMeRequestObject) (apigen.GetMeResponseObject, error) {
	p, _ := principalFrom(ctx)
	u, err := h.auth.User(ctx, p.UserID)
	if err != nil {
		return nil, err
	}
	return apigen.GetMe200JSONResponse(userResponse(u)), nil
}

func (h *handlers) UpdateMe(ctx context.Context, req apigen.UpdateMeRequestObject) (apigen.UpdateMeResponseObject, error) {
	p, _ := principalFrom(ctx)
	if req.Body == nil {
		return nil, badRequest("body is required", nil)
	}
	var locale *string
	if req.Body.Locale != nil {
		l := string(*req.Body.Locale)
		locale = &l
	}
	u, err := h.auth.UpdateUser(ctx, p.UserID, req.Body.Timezone, locale)
	if err != nil {
		return nil, err
	}
	return apigen.UpdateMe200JSONResponse(userResponse(u)), nil
}

func (h *handlers) DeleteMe(ctx context.Context, _ apigen.DeleteMeRequestObject) (apigen.DeleteMeResponseObject, error) {
	p, _ := principalFrom(ctx)
	if p.IsDemo {
		// The shared review account is reset, not deleted, so the next
		// reviewer can still log in (docs/architecture.md §5.7). Only the
		// session that asked is revoked: another reviewer may be logged in.
		if h.demoReset == nil {
			return nil, errDemoResetOffline
		}
		if err := h.demoReset(ctx); err != nil {
			return nil, fmt.Errorf("demo reset: %w", err)
		}
		if err := h.auth.Logout(ctx, p.SessionID); err != nil {
			return nil, err
		}
		h.log.Info("demo account reset", "user_id", p.UserID, "session_id", p.SessionID)
		return apigen.DeleteMe204Response{}, nil
	}
	if err := h.auth.DeleteUser(ctx, p.UserID); err != nil {
		return nil, err
	}
	return apigen.DeleteMe204Response{}, nil
}

// ---------------------------------------------------------------- mapping

// utc normalises an instant for the wire: api/openapi.yaml promises RFC 3339
// in UTC, while pgx hands back time.Time in the process's local zone.
func utc(t time.Time) time.Time { return t.UTC() }

func userResponse(u auth.User) apigen.User {
	out := apigen.User{
		Id:          u.ID,
		Login:       u.Login,
		DisplayName: u.DisplayName,
		ImageUrl:    u.ImageURL,
		Timezone:    u.Timezone,
		Locale:      apigen.Locale(u.Locale),
		IsDemo:      u.IsDemo,
		CreatedAt:   utc(u.CreatedAt),
	}
	// The review account sits in the seed's synthetic campus (a negative
	// id, internal/demo.CampusID, there for the logtime marks), which is no
	// 42 campus: the apps' settings screens must not show it as one.
	if u.CampusID != nil && !u.IsDemo {
		id := int(*u.CampusID)
		out.CampusId = &id
	}
	return out
}

func sessionResponse(s auth.Session) apigen.Session {
	return apigen.Session{SessionToken: s.Token, ExpiresAt: utc(s.ExpiresAt), User: userResponse(s.User)}
}
