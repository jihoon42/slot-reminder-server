package intra

import (
	"context"
	"net/http"
	"strconv"
	"sync"
	"time"
)

// The intra enforces two limits per application (probe-verified: every
// response carries X-Secondly-Ratelimit-Limit: 2 and X-Hourly-Ratelimit-Limit:
// 1200, plus the matching -Remaining headers). There is no reset header.
const (
	DefaultPerSecond   = 2
	DefaultPerHour     = 1200
	DefaultCooldown    = 60 * time.Second // after a 429 without Retry-After, or an exhausted hour
	secondlyCooldown   = time.Second      // a 429 while the hourly budget is still positive
	maxRetryAfterValue = time.Hour
)

// Limiter is the process-wide gate in front of every intra call. It is the one
// piece of state the server keeps in memory (architecture.md §1), which is why
// exactly one worker process may exist.
//
// Two rules are enforced before a call, one is learnt from responses:
//
//   - Secondly: at most perSecond call starts in any sliding one-second
//     window, implemented by reserving start times. A caller sleeps until its
//     reserved start.
//   - Hourly: a local counter of the calls left in the intra's current hour.
//     It starts at the limit (a restart forgets the real value) and is
//     overwritten by X-Hourly-Ratelimit-Remaining on every response, so it is
//     exact again after the first call. When it reaches zero the limiter
//     refuses calls for a cooldown, then lets a single probe through: the
//     probe's response tells whether the intra's hour has rolled over.
//   - Cooldown: a 429 (Retry-After if present, otherwise a fixed value) blocks
//     all calls; Acquire returns ErrRateLimited immediately instead of
//     sleeping, so a sync fails fast and is rescheduled.
//
// Acquire only ever sleeps for the secondly window (about half a second per
// concurrent caller); anything longer is reported as an error with
// RetryAfter so the caller can decide.
type Limiter struct {
	perSecond int
	perHour   int
	cooldown  time.Duration

	now   func() time.Time
	sleep func(ctx context.Context, d time.Duration) error

	mu              sync.Mutex
	starts          []time.Time // reserved start times of the last perSecond calls
	hourlyRemaining int
	cooldownUntil   time.Time
	cooldownReason  string
}

// NewLimiter returns a limiter for the intra's default limits.
func NewLimiter() *Limiter {
	return &Limiter{
		perSecond:       DefaultPerSecond,
		perHour:         DefaultPerHour,
		cooldown:        DefaultCooldown,
		now:             time.Now,
		sleep:           sleepContext,
		hourlyRemaining: DefaultPerHour,
	}
}

func sleepContext(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Acquire blocks until a call may start (at most about a second) or returns
// an *Error of KindRateLimited when the limiter is in a cooldown. The caller
// must report the response with Observe.
func (l *Limiter) Acquire(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	l.mu.Lock()
	now := l.now()
	if now.Before(l.cooldownUntil) {
		wait := l.cooldownUntil.Sub(now)
		l.mu.Unlock()
		return &Error{Kind: KindRateLimited, Op: "limiter", RetryAfter: wait,
			Body: "cooldown (" + l.cooldownReason + ")"}
	}
	if l.hourlyRemaining <= 0 {
		// Budget exhausted by our own count and the cooldown has passed: let
		// this call through as a probe and hold everyone else back until its
		// response has been observed (or the cooldown passes again).
		l.hourlyRemaining = 0
		l.cooldownUntil = now.Add(l.cooldown)
		l.cooldownReason = "hourly budget exhausted, probing"
	} else {
		l.hourlyRemaining--
	}
	start := now
	if len(l.starts) >= l.perSecond {
		if earliest := l.starts[len(l.starts)-l.perSecond].Add(time.Second); earliest.After(start) {
			start = earliest
		}
	}
	l.starts = append(l.starts, start)
	if len(l.starts) > l.perSecond {
		l.starts = l.starts[len(l.starts)-l.perSecond:]
	}
	l.mu.Unlock()

	if d := start.Sub(now); d > 0 {
		return l.sleep(ctx, d)
	}
	return nil
}

// Observe feeds a response back: the hourly counter is overwritten from the
// intra's header and a 429 starts a cooldown. Safe to call with any status.
func (l *Limiter) Observe(status int, h http.Header) {
	remaining, hasRemaining := headerInt(h, "X-Hourly-Ratelimit-Remaining")
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	if hasRemaining {
		l.hourlyRemaining = remaining
	}
	switch {
	case status == http.StatusTooManyRequests:
		wait, ok := retryAfter(h, now)
		switch {
		case ok:
		case hasRemaining && remaining > 0:
			wait = secondlyCooldown // the per-second limit, not the hour
		default:
			wait = l.cooldown
		}
		if until := now.Add(wait); until.After(l.cooldownUntil) {
			l.cooldownUntil = until
			l.cooldownReason = "429 from the intra"
		}
	case status >= 200 && status < 300 && hasRemaining && remaining > 0:
		// A successful call with budget left ends any cooldown (the intra's
		// hour has rolled over, or the 429 was the per-second limit).
		l.cooldownUntil = time.Time{}
		l.cooldownReason = ""
	case status >= 200 && status < 300 && hasRemaining && remaining == 0:
		// Last call of the hour. Hold back until a probe is due.
		if until := now.Add(l.cooldown); until.After(l.cooldownUntil) {
			l.cooldownUntil = until
			l.cooldownReason = "hourly budget exhausted"
		}
	}
}

// Budget is the local estimate of the calls left in the intra's current hour.
// The scheduler sizes its claims with it (architecture.md §7).
func (l *Limiter) Budget() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.hourlyRemaining
}

// Cooldown reports whether calls are currently refused and until when.
func (l *Limiter) Cooldown() (until time.Time, active bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.now().Before(l.cooldownUntil) {
		return l.cooldownUntil, true
	}
	return time.Time{}, false
}

func headerInt(h http.Header, name string) (int, bool) {
	v := h.Get(name)
	if v == "" {
		return 0, false
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < 0 {
		return 0, false
	}
	return n, true
}

// retryAfter parses Retry-After as delay seconds or an HTTP date. Values are
// clamped to maxRetryAfterValue so a bad header cannot park the worker.
func retryAfter(h http.Header, now time.Time) (time.Duration, bool) {
	v := h.Get("Retry-After")
	if v == "" {
		return 0, false
	}
	var d time.Duration
	if secs, err := strconv.Atoi(v); err == nil {
		d = time.Duration(secs) * time.Second
	} else if t, err := http.ParseTime(v); err == nil {
		d = t.Sub(now)
	} else {
		return 0, false
	}
	if d < time.Second {
		d = time.Second
	}
	if d > maxRetryAfterValue {
		d = maxRetryAfterValue
	}
	return d, true
}
