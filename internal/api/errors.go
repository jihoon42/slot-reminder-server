package api

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5/middleware"

	"github.com/jihoon42/slot-reminder-server/internal/apigen"
	"github.com/jihoon42/slot-reminder-server/internal/auth"
)

// Error codes from api/openapi.yaml (Error.code).
const (
	CodeValidation   apigen.ErrorCode = "validation"
	CodeUnauthorized apigen.ErrorCode = "unauthorized"
	CodeForbidden    apigen.ErrorCode = "forbidden"
	CodeNotFound     apigen.ErrorCode = "not_found"
	CodeOverlap      apigen.ErrorCode = "overlap"
	CodeConflict     apigen.ErrorCode = "conflict"
	CodeRateLimited  apigen.ErrorCode = "rate_limited"
	CodeSyncPaused   apigen.ErrorCode = "sync_paused"
	CodeDemoDisabled apigen.ErrorCode = "demo_disabled"
	CodeInternal     apigen.ErrorCode = "internal"
)

// HTTPError is an error a handler wants sent as an Error body with a status.
// Handlers return it (or any error, which becomes a 500) instead of writing
// responses themselves; responseErrorHandler turns it into JSON.
type HTTPError struct {
	Status  int
	Code    apigen.ErrorCode
	Message string
	Details map[string]any
}

func (e *HTTPError) Error() string { return fmt.Sprintf("%d %s: %s", e.Status, e.Code, e.Message) }

func badRequest(msg string, details map[string]any) *HTTPError {
	return &HTTPError{Status: http.StatusBadRequest, Code: CodeValidation, Message: msg, Details: details}
}

func unauthorized(msg string) *HTTPError {
	return &HTTPError{Status: http.StatusUnauthorized, Code: CodeUnauthorized, Message: msg}
}

var errAuthOffline = &HTTPError{Status: http.StatusServiceUnavailable, Code: CodeInternal, Message: "login is not configured on this server"}

var errDemoResetOffline = &HTTPError{Status: http.StatusServiceUnavailable, Code: CodeInternal, Message: "the demo account cannot be reset on this server"}

// httpErrorFor maps any error to what the client sees. Unknown errors are
// 500s and are logged with the request id; their text never leaves the server.
func httpErrorFor(ctx context.Context, err error) *HTTPError {
	var he *HTTPError
	var ve *auth.ValidationError
	switch {
	case errors.As(err, &he):
		return he
	case errors.As(err, &ve):
		return badRequest("invalid "+ve.Field, map[string]any{ve.Field: ve.Message})
	case errors.Is(err, auth.ErrUnauthorized):
		return unauthorized("invalid or expired session")
	case errors.Is(err, auth.ErrInvalidCode):
		return unauthorized("unknown, expired or already used code")
	case errors.Is(err, auth.ErrDemoDisabled):
		return &HTTPError{Status: http.StatusNotFound, Code: CodeDemoDisabled, Message: "demo login is disabled"}
	case errors.Is(err, auth.ErrNotFound):
		return &HTTPError{Status: http.StatusNotFound, Code: CodeNotFound, Message: "not found"}
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		return &HTTPError{Status: http.StatusServiceUnavailable, Code: CodeInternal, Message: "request cancelled"}
	default:
		slog.ErrorContext(ctx, "unhandled error", "err", err, "request_id", middleware.GetReqID(ctx))
		return &HTTPError{Status: http.StatusInternalServerError, Code: CodeInternal, Message: "internal error"}
	}
}

// responseErrorHandler is wired into the generated strict handler: every
// error a handler returns ends here.
func responseErrorHandler(w http.ResponseWriter, r *http.Request, err error) {
	he := httpErrorFor(r.Context(), err)
	if he.Status == http.StatusUnauthorized {
		w.Header().Set("WWW-Authenticate", `Bearer realm="slotreminder"`)
	}
	writeJSON(w, he.Status, apigen.Error{Code: he.Code, Message: he.Message, Details: details(he.Details)})
}

// requestErrorHandler handles what the generated code rejects before a
// handler runs: missing or malformed parameters and undecodable bodies. The
// two browser-facing login pages get HTML, everything else the Error body.
func requestErrorHandler(w http.ResponseWriter, r *http.Request, err error) {
	msg, field := "invalid request", ""
	var req *apigen.RequiredParamError
	var format *apigen.InvalidParamFormatError
	var unmarshal *apigen.UnmarshalingParamError
	var many *apigen.TooManyValuesForParamError
	switch {
	case errors.As(err, &req):
		msg, field = "missing parameter "+req.ParamName, req.ParamName
	case errors.As(err, &format):
		msg, field = "invalid parameter "+format.ParamName, format.ParamName
	case errors.As(err, &unmarshal):
		msg, field = "invalid parameter "+unmarshal.ParamName, unmarshal.ParamName
	case errors.As(err, &many):
		msg, field = "parameter "+many.ParamName+" given more than once", many.ParamName
	case strings.Contains(err.Error(), "JSON"):
		msg, field = "invalid JSON body", "body"
	}
	if isBrowserPage(r.URL.Path) {
		writeHTML(w, http.StatusBadRequest, "Login could not start", msg+". Please go back to the app and try again.")
		return
	}
	var d map[string]any
	if field != "" {
		d = map[string]any{field: err.Error()}
	}
	writeJSON(w, http.StatusBadRequest, apigen.Error{Code: CodeValidation, Message: msg, Details: details(d)})
}

func isBrowserPage(path string) bool {
	return strings.HasSuffix(path, "/auth/login") || strings.HasSuffix(path, "/auth/callback")
}

func details(d map[string]any) *map[string]interface{} {
	if len(d) == 0 {
		return nil
	}
	m := map[string]interface{}(d)
	return &m
}
