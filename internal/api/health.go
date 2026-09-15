package api

import (
	"context"
	"log/slog"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"
)

// Pinger is what the health check needs from the database.
type Pinger interface {
	Ping(ctx context.Context) error
}

// TxRunner runs fn inside one transaction (store.Pool.Tx).
type TxRunner interface {
	Tx(ctx context.Context, fn func(tx pgx.Tx) error) error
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
