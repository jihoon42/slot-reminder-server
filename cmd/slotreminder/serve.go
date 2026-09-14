package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"time"

	"github.com/jihoon42/slot-reminder-server/internal/api"
	"github.com/jihoon42/slot-reminder-server/internal/config"
	"github.com/jihoon42/slot-reminder-server/internal/store"
	"github.com/jihoon42/slot-reminder-server/internal/worker"
)

// runServe starts the HTTP server and, unless ROLE=api, the worker loop in
// the same process. It returns when ctx is cancelled (SIGINT/SIGTERM) after a
// graceful shutdown, or when either part fails.
func runServe(ctx context.Context, cfg *config.Config) error {
	if cfg.Role == config.RoleWorker {
		return errors.New("ROLE=worker: use `slotreminder worker` instead of `serve`")
	}
	pool, err := store.Open(ctx, cfg.DatabaseURL)
	if err != nil {
		return err
	}
	defer pool.Close()

	srv := &http.Server{
		Addr:              cfg.ListenAddr,
		Handler:           api.New(api.Deps{DB: pool, Version: version, TrustProxy: cfg.TrustProxy}),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      60 * time.Second,
		IdleTimeout:       120 * time.Second,
	}

	errCh := make(chan error, 2)
	go func() {
		slog.Info("http server listening", "addr", cfg.ListenAddr, "role", cfg.Role)
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- fmt.Errorf("http: %w", err)
		}
	}()

	workerCtx, stopWorker := context.WithCancel(ctx)
	defer stopWorker()
	workerDone := make(chan struct{})
	if cfg.Role == config.RoleAll {
		go func() {
			defer close(workerDone)
			if err := worker.Run(workerCtx, cfg, pool); err != nil {
				errCh <- fmt.Errorf("worker: %w", err)
			}
		}()
	} else {
		close(workerDone)
	}

	select {
	case <-ctx.Done():
		slog.Info("shutdown requested")
	case err := <-errCh:
		return err
	}

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		slog.Warn("http shutdown", "err", err)
	}
	stopWorker()
	select {
	case <-workerDone:
	case <-shutdownCtx.Done():
		slog.Warn("worker did not stop in time")
	}
	return nil
}

func runWorker(ctx context.Context, cfg *config.Config) error {
	pool, err := store.Open(ctx, cfg.DatabaseURL)
	if err != nil {
		return err
	}
	defer pool.Close()
	return worker.Run(ctx, cfg, pool)
}
