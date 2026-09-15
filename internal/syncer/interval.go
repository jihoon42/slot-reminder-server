// Package syncer keeps the local mirror of the intra up to date: the Engine
// syncs one user (docs/architecture.md §5.2), the Scheduler decides who is
// due and runs the Engine within the 42 rate budget (§7). The directory is
// not called sync because that name belongs to the standard library.
package syncer

import (
	"errors"
	"time"

	"github.com/jihoon42/slot-reminder-server/internal/intra"
)

// Adaptive sync intervals (data-model.md §5): the closer the next thing the
// user cares about, the more often we look.
const (
	IntervalSoon  = 5 * time.Minute  // something within 2 hours
	IntervalToday = 15 * time.Minute // something within 24 hours
	IntervalIdle  = 60 * time.Minute

	horizonSoon  = 2 * time.Hour
	horizonToday = 24 * time.Hour

	// Failure backoff: min(60s · 2^n, 1h) for transient errors, a flat hour
	// for permanent ones, and never sooner than a minute for rate limits.
	backoffBase = time.Minute
	backoffMax  = time.Hour
)

// NextInterval picks the delay until the next sync from the instants of the
// user's upcoming evaluations and open slot windows. Past instants are
// ignored.
func NextInterval(upcoming []time.Time, now time.Time) time.Duration {
	next := IntervalIdle
	for _, t := range upcoming {
		if t.Before(now) {
			continue
		}
		switch d := t.Sub(now); {
		case d <= horizonSoon:
			return IntervalSoon
		case d <= horizonToday:
			next = IntervalToday
		}
	}
	return next
}

// Backoff is the delay before retrying a failed sync, given how many times
// in a row it has failed so far (before this failure).
func Backoff(err error, consecutiveFailures int32) time.Duration {
	var ie *intra.Error
	switch {
	case errors.As(err, &ie) && ie.Kind == intra.KindRateLimited:
		return max(ie.RetryAfter, backoffBase)
	case errors.Is(err, intra.ErrPermanent):
		return backoffMax
	default:
		d := backoffBase
		for i := int32(0); i < consecutiveFailures && d < backoffMax; i++ {
			d *= 2
		}
		return min(d, backoffMax)
	}
}
