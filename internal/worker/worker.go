// Package worker runs the background loops: the 42 sync scheduler and the
// notification dispatcher (docs/architecture.md §5.2–5.4, §7). Exactly one
// worker process must run at a time.
//
// This is the skeleton: the loop exists, ticks, and stops cleanly; the
// scheduler and dispatcher are wired in by later steps.
package worker

import (
	"context"
	"log/slog"
	"time"

	"github.com/jihoon42/slot-reminder-server/internal/config"
	"github.com/jihoon42/slot-reminder-server/internal/store"
)

// Run blocks until ctx is cancelled.
func Run(ctx context.Context, cfg *config.Config, pool *store.Pool) error {
	ticker := time.NewTicker(cfg.Sync.Tick)
	defer ticker.Stop()
	slog.Info("worker started", "tick", cfg.Sync.Tick, "lease", cfg.Sync.Lease, "concurrency", cfg.Sync.Concurrency)
	for {
		select {
		case <-ctx.Done():
			slog.Info("worker stopped")
			return nil
		case <-ticker.C:
			// Keep the loop honest about the database being reachable, so a
			// broken worker shows up in the logs before there are jobs.
			pingCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
			err := pool.Ping(pingCtx)
			cancel()
			if err != nil {
				slog.Warn("worker tick: database unreachable", "err", err)
				continue
			}
			slog.Debug("worker tick: scheduler and dispatcher not implemented yet")
		}
	}
}
