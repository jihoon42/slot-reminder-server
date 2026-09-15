// Package worker runs the background loops: the 42 sync scheduler and, as a
// later step, the notification dispatcher (docs/architecture.md §5.2–5.4,
// §7). Exactly one worker process must run at a time: the rate budget lives
// in its memory and the dispatcher takes no leases.
package worker

import (
	"context"
	"log/slog"
	"time"

	"github.com/jihoon42/slot-reminder-server/internal/config"
	"github.com/jihoon42/slot-reminder-server/internal/intra"
	"github.com/jihoon42/slot-reminder-server/internal/store"
	"github.com/jihoon42/slot-reminder-server/internal/syncer"
)

// Deps is what the loops need beyond the database. Client and Cipher are nil
// when the 42 application is not configured; the worker then only keeps the
// process honest about the database and does nothing else.
type Deps struct {
	Client *intra.Client // shared with the login flow: one rate budget per process
	Cipher syncer.Cipher
}

// Run blocks until ctx is cancelled, then waits for in-flight syncs.
func Run(ctx context.Context, cfg *config.Config, pool *store.Pool, d Deps) error {
	if d.Client == nil || d.Cipher == nil {
		slog.Warn("worker: 42 sync disabled (no 42 application configured); idling")
		return idle(ctx, pool, cfg.Sync.Tick)
	}
	engine := syncer.New(pool, d.Client, d.Cipher, syncer.Options{SlotHorizonDays: cfg.Sync.SlotHorizonDays})
	sched := syncer.NewScheduler(pool, engine, d.Client.Limiter(), syncer.SchedulerOptions{
		Tick: cfg.Sync.Tick, Lease: cfg.Sync.Lease, Concurrency: cfg.Sync.Concurrency,
	})
	slog.Info("worker started", "tick", cfg.Sync.Tick, "lease", cfg.Sync.Lease, "concurrency", cfg.Sync.Concurrency,
		"slot_horizon_days", cfg.Sync.SlotHorizonDays)
	err := sched.Run(ctx)
	slog.Info("worker stopped")
	return err
}

// idle ticks and pings the database so a broken worker shows up in the logs
// even before there is anything to do.
func idle(ctx context.Context, pool *store.Pool, tick time.Duration) error {
	ticker := time.NewTicker(tick)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
			pingCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
			err := pool.Ping(pingCtx)
			cancel()
			if err != nil {
				slog.Warn("worker tick: database unreachable", "err", err)
			}
		}
	}
}
