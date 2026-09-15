package main

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"time"

	"github.com/jihoon42/slot-reminder-server/internal/config"
)

// runHealthcheck is the container HEALTHCHECK: the runtime image has no
// shell or curl, so the binary probes its own /healthz (which pings the
// database). Exit status is all Docker looks at.
func runHealthcheck(ctx context.Context, cfg *config.Config) error {
	_, port, err := net.SplitHostPort(cfg.ListenAddr)
	if err != nil {
		return fmt.Errorf("LISTEN_ADDR %q: %w", cfg.ListenAddr, err)
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://127.0.0.1:"+port+"/healthz", nil)
	if err != nil {
		return err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("healthz: %s", resp.Status)
	}
	return nil
}
