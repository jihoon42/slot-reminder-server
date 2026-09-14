package intra

import (
	"errors"
	"fmt"
	"time"
)

// Kind classifies a failed intra call. The sync engine and the login flow
// branch on it (architecture.md §5.2): refresh on Unauthorized, back off on
// RateLimited/Transient, give up on Permanent, ask the user to log in again on
// InvalidGrant.
type Kind int

const (
	KindUnknown      Kind = iota
	KindUnauthorized      // 401: the access token is expired or revoked
	KindRateLimited       // 429, or the local limiter refused the call
	KindTransient         // network failure, timeout, 5xx
	KindPermanent         // any other 4xx (403, 404, 422...) or an undecodable body
	KindInvalidGrant      // the token endpoint rejected the code/refresh token
)

func (k Kind) String() string {
	switch k {
	case KindUnauthorized:
		return "unauthorized"
	case KindRateLimited:
		return "rate_limited"
	case KindTransient:
		return "transient"
	case KindPermanent:
		return "permanent"
	case KindInvalidGrant:
		return "invalid_grant"
	default:
		return "unknown"
	}
}

// Sentinels for errors.Is. Every *Error matches the sentinel of its Kind, so
// callers write errors.Is(err, intra.ErrUnauthorized) and, when they need the
// status or Retry-After, errors.As(err, &apiErr).
var (
	ErrUnauthorized = errors.New("intra: unauthorized")
	ErrRateLimited  = errors.New("intra: rate limited")
	ErrTransient    = errors.New("intra: transient failure")
	ErrPermanent    = errors.New("intra: permanent failure")
	ErrInvalidGrant = errors.New("intra: invalid grant")
)

// Error is what every intra call returns on failure.
type Error struct {
	Kind       Kind
	Op         string        // "GET /v2/me/slots", "POST /oauth/token", "limiter"
	Status     int           // HTTP status, 0 for network/limiter errors
	Body       string        // start of the response body (never a token)
	RetryAfter time.Duration // for KindRateLimited: how long to wait before trying again
	Err        error         // underlying error, if any
}

func (e *Error) Error() string {
	var b []byte
	b = fmt.Appendf(b, "intra: %s: %s", e.Op, e.Kind)
	if e.Status != 0 {
		b = fmt.Appendf(b, " (HTTP %d)", e.Status)
	}
	if e.RetryAfter > 0 {
		b = fmt.Appendf(b, " retry after %s", e.RetryAfter)
	}
	if e.Err != nil {
		b = fmt.Appendf(b, ": %v", e.Err)
	} else if e.Body != "" {
		b = fmt.Appendf(b, ": %s", e.Body)
	}
	return string(b)
}

func (e *Error) Unwrap() error { return e.Err }

// Is makes errors.Is match the sentinel of the error's Kind.
func (e *Error) Is(target error) bool {
	switch target {
	case ErrUnauthorized:
		return e.Kind == KindUnauthorized
	case ErrRateLimited:
		return e.Kind == KindRateLimited
	case ErrTransient:
		return e.Kind == KindTransient
	case ErrPermanent:
		return e.Kind == KindPermanent
	case ErrInvalidGrant:
		return e.Kind == KindInvalidGrant
	}
	return false
}

// kindForStatus maps an HTTP status the intra returned to a Kind.
func kindForStatus(status int) Kind {
	switch {
	case status == 401:
		return KindUnauthorized
	case status == 429:
		return KindRateLimited
	case status >= 500:
		return KindTransient
	default:
		return KindPermanent
	}
}
