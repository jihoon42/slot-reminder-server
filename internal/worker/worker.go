// Package worker runs the background loops: the 42 sync scheduler, the
// notification dispatcher and the daily cleanup (docs/architecture.md
// §5.2–5.4, §7, §10). Exactly one worker process must run at a time: the
// rate budget lives in its memory and the dispatcher takes no leases.
package worker

import (
	"context"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/jihoon42/slot-reminder-server/internal/cleanup"
	"github.com/jihoon42/slot-reminder-server/internal/config"
	"github.com/jihoon42/slot-reminder-server/internal/intra"
	"github.com/jihoon42/slot-reminder-server/internal/notify"
	"github.com/jihoon42/slot-reminder-server/internal/notify/apns"
	"github.com/jihoon42/slot-reminder-server/internal/notify/fcm"
	"github.com/jihoon42/slot-reminder-server/internal/store"
	"github.com/jihoon42/slot-reminder-server/internal/syncer"
)

// Deps is what the loops need beyond the database. Client and Cipher are nil
// when the 42 application is not configured; the sync loop then idles and
// only the dispatcher runs (the demo account has no sync).
type Deps struct {
	Client *intra.Client // shared with the login flow: one rate budget per process
	Cipher syncer.Cipher
}

// Run blocks until ctx is cancelled, then waits for in-flight work.
func Run(ctx context.Context, cfg *config.Config, pool *store.Pool, d Deps) error {
	apnsPusher, fcmPusher, err := pushers(cfg)
	if err != nil {
		return err
	}
	dispatcher := notify.NewDispatcher(pool, apnsPusher, fcmPusher, notify.DispatchOptions{})

	var wg sync.WaitGroup
	errCh := make(chan error, 3)
	wg.Add(1)
	go func() {
		defer wg.Done()
		if err := dispatcher.Run(ctx); err != nil {
			errCh <- fmt.Errorf("dispatcher: %w", err)
		}
	}()

	wg.Add(1)
	go func() {
		defer wg.Done()
		if err := cleanup.New(pool, cleanup.Options{}).Run(ctx); err != nil {
			errCh <- fmt.Errorf("cleanup: %w", err)
		}
	}()

	wg.Add(1)
	go func() {
		defer wg.Done()
		if d.Client == nil || d.Cipher == nil {
			slog.Warn("worker: 42 sync disabled (no 42 application configured); idling")
			idle(ctx, pool, cfg.Sync.Tick)
			return
		}
		engine := syncer.New(pool, d.Client, d.Cipher, syncer.Options{
			SlotHorizonDays: cfg.Sync.SlotHorizonDays, Logtime: cfg.Logtime.Enabled, LogtimePilotLogins: cfg.Logtime.PilotLogins,
			Exams: cfg.Exams.Enabled, ExamPilotLogins: cfg.Exams.PilotLogins, Notifier: notify.NewHook(nil, notify.WithDemoExamNotices(cfg.Demo.ExamNotices)),
		})
		sched := syncer.NewScheduler(pool, engine, d.Client.Limiter(), syncer.SchedulerOptions{
			Tick: cfg.Sync.Tick, Lease: cfg.Sync.Lease, Concurrency: cfg.Sync.Concurrency,
		})
		slog.Info("worker started", "tick", cfg.Sync.Tick, "lease", cfg.Sync.Lease, "concurrency", cfg.Sync.Concurrency,
			"slot_horizon_days", cfg.Sync.SlotHorizonDays, "logtime", cfg.Logtime.Enabled, "logtime_pilots", len(cfg.Logtime.PilotLogins),
			"exams", cfg.Exams.Enabled, "exam_pilots", len(cfg.Exams.PilotLogins))
		if err := sched.Run(ctx); err != nil {
			errCh <- fmt.Errorf("scheduler: %w", err)
		}
	}()

	wg.Wait()
	slog.Info("worker stopped")
	select {
	case err := <-errCh:
		return err
	default:
		return nil
	}
}

// pushers builds the configured push adapters. A misconfigured key is an
// error (the process should not start half-working); an absent one only
// means that platform's devices are skipped.
func pushers(cfg *config.Config) (apnsPusher, fcmPusher notify.Pusher, err error) {
	switch {
	case cfg.APNs.KeyP8 != nil && cfg.APNs.KeyID != "" && cfg.APNs.TeamID != "" && cfg.APNs.BundleID != "":
		c, err := apns.New(cfg.APNs.KeyP8, cfg.APNs.KeyID, cfg.APNs.TeamID, cfg.APNs.BundleID)
		if err != nil {
			return nil, nil, err
		}
		apnsPusher = c
		slog.Info("APNs configured", "bundle_id", cfg.APNs.BundleID, "key_id", cfg.APNs.KeyID)
	case cfg.APNs.KeyP8 != nil || cfg.APNs.KeyID != "" || cfg.APNs.TeamID != "" || cfg.APNs.BundleID != "":
		return nil, nil, fmt.Errorf("APNs: APNS_KEY_P8, APNS_KEY_ID, APNS_TEAM_ID and APNS_BUNDLE_ID must be set together")
	default:
		slog.Warn("APNs not configured; iOS pushes are skipped (APNS_KEY_P8, APNS_KEY_ID, APNS_TEAM_ID, APNS_BUNDLE_ID)")
	}
	if cfg.FCMServiceAccountJSON != nil {
		c, err := fcm.New(cfg.FCMServiceAccountJSON)
		if err != nil {
			return nil, nil, err
		}
		fcmPusher = c
		slog.Info("FCM configured")
	} else {
		slog.Warn("FCM not configured; Android pushes are skipped (FCM_SERVICE_ACCOUNT_JSON)")
	}
	return apnsPusher, fcmPusher, nil
}

// idle ticks and pings the database so a broken worker shows up in the logs
// even before there is anything to do.
func idle(ctx context.Context, pool *store.Pool, tick time.Duration) {
	ticker := time.NewTicker(tick)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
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
