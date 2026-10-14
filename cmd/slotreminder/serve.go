package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"time"

	"github.com/jihoon42/slot-reminder-server/internal/api"
	"github.com/jihoon42/slot-reminder-server/internal/auth"
	"github.com/jihoon42/slot-reminder-server/internal/config"
	"github.com/jihoon42/slot-reminder-server/internal/demo"
	"github.com/jihoon42/slot-reminder-server/internal/intra"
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

	deps := api.Deps{DB: pool, Queries: pool, Tx: pool, Version: version, TrustProxy: cfg.TrustProxy, PublicBaseURL: cfg.PublicBaseURL,
		Logtime: api.LogtimeConfig{Enabled: cfg.Logtime.Enabled, PilotLogins: cfg.Logtime.PilotLogins, Baselines: cfg.Logtime.Baselines,
			DailyCapHours: cfg.Logtime.DailyCapHours},
		Exams: api.ExamsConfig{Enabled: cfg.Exams.Enabled, PilotLogins: cfg.Exams.PilotLogins}}
	// DELETE /me on the demo account puts the seed back (architecture §5.7).
	deps.DemoReset = func(ctx context.Context) error {
		_, err := demo.Seed(ctx, pool, demo.Options{ExamNotices: cfg.Demo.ExamNotices})
		return err
	}
	fortyTwo, err := connectIntra(cfg)
	if err != nil {
		slog.Warn("42 login and sync disabled: "+err.Error(), "hint", "set INTRA_CLIENT_ID, INTRA_CLIENT_SECRET, STATE_HMAC_KEY, TOKEN_ENC_KEYS, PUBLIC_BASE_URL, APP_RETURN_URL")
	} else {
		if deps.Auth, err = buildAuth(cfg, pool, fortyTwo); err != nil {
			return err
		}
	}

	srv := &http.Server{
		Addr:              cfg.ListenAddr,
		Handler:           api.New(deps),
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
			if err := worker.Run(workerCtx, cfg, pool, fortyTwo.workerDeps()); err != nil {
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

// intraDeps is everything that talks to the 42 API or holds its tokens: one
// client (and so one rate budget) per process, shared by the login flow and
// the sync worker. nil when the 42 application is not configured.
type intraDeps struct {
	client *intra.Client
	cipher *auth.TokenCipher
}

func (d *intraDeps) workerDeps() worker.Deps {
	if d == nil {
		return worker.Deps{}
	}
	return worker.Deps{Client: d.client, Cipher: d.cipher}
}

// connectIntra validates the 42 settings and builds the shared client. The
// server runs without it (health, and the demo account) so a fresh
// deployment can be checked before the 42 application exists.
func connectIntra(cfg *config.Config) (*intraDeps, error) {
	if err := cfg.ValidateAuth(); err != nil {
		return nil, err
	}
	cipher, err := auth.NewTokenCipher(cfg.TokenEncKeys)
	if err != nil {
		return nil, err
	}
	if cfg.Intra.BaseURL != intra.DefaultBaseURL {
		slog.Warn("42 API origin overridden; only meant for tools/fake-intra", "INTRA_BASE_URL", cfg.Intra.BaseURL)
	}
	client := intra.New(cfg.Intra.ClientID, cfg.Intra.ClientSecret, intra.WithBaseURL(cfg.Intra.BaseURL))
	return &intraDeps{client: client, cipher: cipher}, nil
}

// buildAuth wires the login flow on top of the shared 42 client.
func buildAuth(cfg *config.Config, pool *store.Pool, d *intraDeps) (*auth.Service, error) {
	signer, err := auth.NewStateSigner(cfg.StateHMACKey, auth.DefaultStateTTL)
	if err != nil {
		return nil, err
	}
	return auth.New(pool, d.client, signer, d.cipher, auth.Options{
		CallbackURL:  cfg.PublicBaseURL.JoinPath("/v1/auth/callback").String(),
		AppReturnURL: cfg.AppReturnURL,
		SessionTTL:   cfg.SessionTTL,
		DemoEnabled:  cfg.Demo.Enabled,
		DemoCode:     cfg.Demo.Code,
	})
}

func runWorker(ctx context.Context, cfg *config.Config) error {
	pool, err := store.Open(ctx, cfg.DatabaseURL)
	if err != nil {
		return err
	}
	defer pool.Close()
	fortyTwo, err := connectIntra(cfg)
	if err != nil {
		slog.Warn("42 sync disabled: " + err.Error())
	}
	return worker.Run(ctx, cfg, pool, fortyTwo.workerDeps())
}
