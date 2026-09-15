// Package cleanup is the worker's daily janitor (docs/architecture.md §10):
// it deletes what nothing reads any more — old slot chunks, old
// notification history, expired login codes and sessions, revoked feeds.
// Retention lives in db/queries/cleanup.sql (and auth.sql for the two
// auth tables); this package only decides when to run.
package cleanup

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jihoon42/slot-reminder-server/internal/dbgen"
)

// Options tune the loop; zero values take the defaults.
type Options struct {
	Interval     time.Duration // between passes
	InitialDelay time.Duration // before the first pass, so a restart does not start with housekeeping
	Logger       *slog.Logger
}

const (
	DefaultInterval     = 24 * time.Hour
	DefaultInitialDelay = time.Minute
)

// Report counts what one pass deleted.
type Report struct {
	Slots, Notifications, LoginCodes, Sessions, Feeds int64
}

// Janitor runs the passes. Deletes are idempotent, so two processes running
// it (a deploy overlap) only cost a little contention.
type Janitor struct {
	q   *dbgen.Queries
	o   Options
	log *slog.Logger
}

// New wires the loop. db is usually the pool.
func New(db dbgen.DBTX, o Options) *Janitor {
	if o.Interval <= 0 {
		o.Interval = DefaultInterval
	}
	if o.InitialDelay <= 0 {
		o.InitialDelay = DefaultInitialDelay
	}
	if o.Logger == nil {
		o.Logger = slog.Default()
	}
	return &Janitor{q: dbgen.New(db), o: o, log: o.Logger}
}

// Run blocks until ctx is cancelled: one pass after InitialDelay, then one
// every Interval. A failed pass is logged and retried at the next tick.
func (j *Janitor) Run(ctx context.Context) error {
	j.log.Info("cleanup started", "interval", j.o.Interval, "first_in", j.o.InitialDelay)
	timer := time.NewTimer(j.o.InitialDelay)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			j.log.Info("cleanup stopped")
			return nil
		case <-timer.C:
		}
		r, err := j.Once(ctx)
		if err != nil && ctx.Err() == nil {
			j.log.Error("cleanup: pass failed", "err", err)
		}
		if err == nil {
			j.log.Info("cleanup", "slots", r.Slots, "notifications", r.Notifications, "login_codes", r.LoginCodes,
				"sessions", r.Sessions, "feeds", r.Feeds)
		}
		timer.Reset(j.o.Interval)
	}
}

// Once runs every delete and reports the counts. Each statement is its own
// transaction; a failing one does not stop the others, and every failure is
// reported together.
func (j *Janitor) Once(ctx context.Context) (Report, error) {
	var r Report
	var errs []error
	run := func(name string, dst *int64, del func(context.Context) (int64, error)) {
		n, err := del(ctx)
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", name, err))
			return
		}
		*dst = n
	}
	run("slots", &r.Slots, j.q.DeleteOldSlots)
	run("notifications", &r.Notifications, j.q.DeleteOldNotifications)
	run("login codes", &r.LoginCodes, j.q.DeleteExpiredLoginCodes)
	run("sessions", &r.Sessions, j.q.DeleteExpiredSessions)
	run("feeds", &r.Feeds, j.q.DeleteOldRevokedFeeds)
	return r, errors.Join(errs...)
}
