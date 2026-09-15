package syncer

import (
	"context"
	"log/slog"
	"math/rand/v2"
	"sync"
	"time"

	"github.com/jihoon42/slot-reminder-server/internal/dbgen"
)

// Syncer is what the scheduler drives (the Engine; a fake in tests).
type Syncer interface {
	Sync(ctx context.Context, userID int64) (*Result, error)
}

// Budget reports the intra calls left in the current hour (intra.Limiter).
type Budget interface {
	Budget() int
}

// SchedulerOptions tune the loop; zero values take the defaults.
type SchedulerOptions struct {
	Tick        time.Duration // how often idle workers look for due users
	Lease       time.Duration // how long a claimed user stays claimed if the worker dies
	Concurrency int           // parallel syncs; the rate limiter is the real bottleneck
	Reserve     int           // calls kept back for logins and foreground refreshes
	Logger      *slog.Logger
}

const (
	DefaultTick        = 10 * time.Second
	DefaultLease       = 120 * time.Second
	DefaultConcurrency = 2
	DefaultReserve     = 20
)

// Scheduler runs a small pool of workers. Each worker claims one due user at
// a time (ClaimDueSyncs with SKIP LOCKED, so several workers never take the
// same user), syncs them and immediately looks for the next; when nothing
// is due, or the hourly budget is down to the reserve, it waits a tick.
// Users are served oldest-due first, so nobody starves, and a restart with
// everyone due at once simply drains at the rate the limiter allows
// (architecture.md §7).
type Scheduler struct {
	q      *dbgen.Queries
	syncer Syncer
	budget Budget
	o      SchedulerOptions
	log    *slog.Logger
}

// NewScheduler wires the loop. db is usually the pool.
func NewScheduler(db dbgen.DBTX, s Syncer, b Budget, o SchedulerOptions) *Scheduler {
	if o.Tick <= 0 {
		o.Tick = DefaultTick
	}
	if o.Lease <= 0 {
		o.Lease = DefaultLease
	}
	if o.Concurrency <= 0 {
		o.Concurrency = DefaultConcurrency
	}
	if o.Reserve <= 0 {
		o.Reserve = DefaultReserve
	}
	if o.Logger == nil {
		o.Logger = slog.Default()
	}
	return &Scheduler{q: dbgen.New(db), syncer: s, budget: b, o: o, log: o.Logger}
}

// Run blocks until ctx is cancelled, then waits for in-flight syncs.
func (s *Scheduler) Run(ctx context.Context) error {
	s.log.Info("sync scheduler started", "tick", s.o.Tick, "lease", s.o.Lease, "concurrency", s.o.Concurrency, "reserve", s.o.Reserve)
	var wg sync.WaitGroup
	for i := 0; i < s.o.Concurrency; i++ {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			s.worker(ctx, worker)
		}(i)
	}
	wg.Wait()
	s.log.Info("sync scheduler stopped")
	return nil
}

func (s *Scheduler) worker(ctx context.Context, id int) {
	for {
		if ctx.Err() != nil {
			return
		}
		if s.budget != nil && s.budget.Budget() <= s.o.Reserve {
			s.log.Debug("sync: budget at reserve, waiting", "worker", id, "budget", s.budget.Budget())
			s.wait(ctx)
			continue
		}
		users, err := s.q.ClaimDueSyncs(ctx, dbgen.ClaimDueSyncsParams{MaxUsers: 1, LeaseSeconds: int32(s.o.Lease / time.Second)})
		if err != nil {
			if ctx.Err() == nil {
				s.log.Error("sync: claim", "worker", id, "err", err)
			}
			s.wait(ctx)
			continue
		}
		if len(users) == 0 {
			s.wait(ctx)
			continue
		}
		// The sync itself is not tied to ctx cancellation: a sync in flight
		// finishes (bounded by the HTTP timeouts) so the mirror never ends
		// half-written. Run's WaitGroup waits for it.
		if _, err := s.syncer.Sync(context.WithoutCancel(ctx), users[0]); err != nil {
			s.log.Debug("sync: user failed", "worker", id, "user_id", users[0], "err", err)
		}
	}
}

// wait sleeps for a tick with a little jitter so workers spread out.
func (s *Scheduler) wait(ctx context.Context) {
	d := s.o.Tick + time.Duration(rand.Int64N(int64(s.o.Tick/4)+1))
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
	case <-ctx.Done():
	}
}
