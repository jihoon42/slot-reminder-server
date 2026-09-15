// Command slotreminder is the 42 evaluation-slot reminder server: HTTP API,
// 42 sync worker and notification dispatcher in one binary, selected by
// subcommand and the ROLE environment variable (docs/architecture.md §3).
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	_ "time/tzdata" // IANA zones for users.timezone, even in a scratch container

	"github.com/jihoon42/slot-reminder-server/internal/config"
)

// version is stamped at build time: go build -ldflags "-X main.version=..."
var version = "dev"

const usage = `slotreminder — 42 evaluation slot reminder server

Usage:
  slotreminder serve       run the HTTP API (plus the worker when ROLE=all, the default)
  slotreminder worker      run the sync scheduler and notification dispatcher only
  slotreminder migrate <up|down|reset|status|version>
  slotreminder seed-demo   insert (or re-anchor) the App Store review demo account
  slotreminder healthcheck exit 0 when this host's /healthz answers 200 (container HEALTHCHECK)
  slotreminder version

Configuration comes from environment variables; see .env.example.
`

var errUsage = errors.New("usage")

func main() {
	if len(os.Args) < 2 {
		fmt.Fprint(os.Stderr, usage)
		os.Exit(2)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if err := run(ctx, os.Args[1], os.Args[2:]); err != nil {
		if errors.Is(err, errUsage) {
			fmt.Fprint(os.Stderr, usage)
			os.Exit(2)
		}
		slog.Error("fatal", "err", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, cmd string, args []string) error {
	switch cmd {
	case "version":
		fmt.Println(version)
		return nil
	case "help", "-h", "--help":
		return errUsage
	}

	cfg, err := config.Load()
	if err != nil {
		return err
	}
	setupLogger(cfg)

	switch cmd {
	case "serve":
		return runServe(ctx, cfg)
	case "worker":
		return runWorker(ctx, cfg)
	case "migrate":
		return runMigrate(ctx, cfg, args)
	case "seed-demo":
		return runSeedDemo(ctx, cfg)
	case "healthcheck":
		return runHealthcheck(ctx, cfg)
	default:
		return errUsage
	}
}

func setupLogger(cfg *config.Config) {
	opts := &slog.HandlerOptions{Level: cfg.LogLevel}
	var h slog.Handler
	if cfg.LogFormat == "json" {
		h = slog.NewJSONHandler(os.Stdout, opts)
	} else {
		h = slog.NewTextHandler(os.Stdout, opts)
	}
	slog.SetDefault(slog.New(h).With("app", "slotreminder", "version", version))
}
