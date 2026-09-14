package api

import (
	"context"
	"log/slog"
	"net/http"
	"time"
)

// Pinger is what the health check needs from the database.
type Pinger interface {
	Ping(ctx context.Context) error
}

func healthHandler(db Pinger, version string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
		defer cancel()
		if err := db.Ping(ctx); err != nil {
			slog.Warn("health: database ping failed", "err", err)
			writeError(w, http.StatusServiceUnavailable, "internal", "database unavailable")
			return
		}
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok", "version": version})
	}
}
