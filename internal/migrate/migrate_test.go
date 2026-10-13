package migrate

import (
	"context"
	"os"
	"testing"
	"time"
)

// TestRoundTrip applies every migration, rolls all of them back, and applies
// them again — the same check CI runs — against TEST_DATABASE_URL.
func TestRoundTrip(t *testing.T) {
	url := os.Getenv("TEST_DATABASE_URL")
	if url == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()

	sqlDB, err := OpenSQL(url)
	if err != nil {
		t.Fatal(err)
	}
	defer sqlDB.Close()

	// Start from a clean slate whatever the database holds.
	if err := Reset(ctx, sqlDB); err != nil {
		t.Fatalf("initial reset: %v", err)
	}
	if err := Up(ctx, sqlDB); err != nil {
		t.Fatalf("up: %v", err)
	}
	v, err := Version(ctx, sqlDB)
	if err != nil {
		t.Fatal(err)
	}
	if v < 5 {
		t.Fatalf("expected at least 5 migrations applied, version is %d", v)
	}
	var tables int
	if err := sqlDB.QueryRowContext(ctx,
		`SELECT count(*) FROM pg_tables WHERE schemaname = 'public' AND tablename <> 'goose_db_version'`).Scan(&tables); err != nil {
		t.Fatal(err)
	}
	if tables != 24 {
		t.Fatalf("expected 24 tables after up, got %d", tables)
	}

	if err := Reset(ctx, sqlDB); err != nil {
		t.Fatalf("reset: %v", err)
	}
	if v, _ := Version(ctx, sqlDB); v != 0 {
		t.Fatalf("expected version 0 after reset, got %d", v)
	}
	if err := sqlDB.QueryRowContext(ctx,
		`SELECT count(*) FROM pg_tables WHERE schemaname = 'public' AND tablename <> 'goose_db_version'`).Scan(&tables); err != nil {
		t.Fatal(err)
	}
	if tables != 0 {
		t.Fatalf("expected no tables after reset, got %d", tables)
	}

	if err := Up(ctx, sqlDB); err != nil {
		t.Fatalf("up again: %v", err)
	}
	if err := Down(ctx, sqlDB); err != nil {
		t.Fatalf("down one: %v", err)
	}
	if err := Up(ctx, sqlDB); err != nil {
		t.Fatalf("up after down: %v", err)
	}
}
