package main

import (
	"context"
	"log/slog"

	"github.com/jihoon42/slot-reminder-server/internal/config"
	"github.com/jihoon42/slot-reminder-server/internal/demo"
	"github.com/jihoon42/slot-reminder-server/internal/store"
)

// runSeedDemo writes the App Store review account (docs/architecture.md
// §5.7). Safe to run again: the demo data is re-anchored to today.
func runSeedDemo(ctx context.Context, cfg *config.Config) error {
	pool, err := store.Open(ctx, cfg.DatabaseURL)
	if err != nil {
		return err
	}
	defer pool.Close()
	s, err := demo.Seed(ctx, pool, demo.Options{ExamNotices: cfg.Demo.ExamNotices})
	if err != nil {
		return err
	}
	slog.Info("demo account seeded", "user_id", demo.UserID, "login", demo.Login, "timetables", s.Timetables, "items", s.Items,
		"events", s.Events, "evaluations", s.Evaluations, "slot_chunks", s.Slots, "notifications", s.Notifications, "logtime_days", s.LogtimeDays)
	if cfg.Demo.Enabled {
		slog.Info("demo login is open: POST /v1/auth/demo with DEMO_CODE")
	} else {
		slog.Warn("demo login is closed: set DEMO_ENABLED=true and DEMO_CODE (8+ characters) to open POST /v1/auth/demo")
	}
	return nil
}
