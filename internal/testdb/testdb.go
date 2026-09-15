// Package testdb gives integration tests a private, fully migrated database
// each, so packages can run in parallel against one PostgreSQL server
// (TEST_DATABASE_URL) without stepping on each other.
package testdb

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/pressly/goose/v3"

	"github.com/jihoon42/slot-reminder-server/internal/migrate"
	"github.com/jihoon42/slot-reminder-server/internal/store"
)

// New creates a database named after the test, applies every migration and
// returns a pool on it. The database is dropped when the test ends. Tests
// are skipped when TEST_DATABASE_URL is not set.
func New(t testing.TB) *store.Pool {
	t.Helper()
	base := os.Getenv("TEST_DATABASE_URL")
	if base == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()

	name := dbName(t.Name())
	admin, err := pgx.Connect(ctx, base)
	if err != nil {
		t.Fatalf("testdb: connect: %v", err)
	}
	if _, err := admin.Exec(ctx, `CREATE DATABASE "`+name+`"`); err != nil {
		admin.Close(ctx)
		t.Fatalf("testdb: create %s: %v", name, err)
	}
	admin.Close(ctx)

	u, err := url.Parse(base)
	if err != nil {
		t.Fatalf("testdb: TEST_DATABASE_URL: %v", err)
	}
	u.Path = "/" + name
	dbURL := u.String()

	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		admin, err := pgx.Connect(ctx, base)
		if err != nil {
			t.Logf("testdb: cleanup connect: %v", err)
			return
		}
		defer admin.Close(ctx)
		if _, err := admin.Exec(ctx, `DROP DATABASE IF EXISTS "`+name+`" WITH (FORCE)`); err != nil {
			t.Logf("testdb: drop %s: %v", name, err)
		}
	})

	sqlDB, err := migrate.OpenSQL(dbURL)
	if err != nil {
		t.Fatal(err)
	}
	goose.SetLogger(goose.NopLogger()) // one line per migration per test is noise
	if err := migrate.Up(ctx, sqlDB); err != nil {
		t.Fatalf("testdb: migrate: %v", err)
	}
	sqlDB.Close()

	pool, err := store.Open(ctx, dbURL)
	if err != nil {
		t.Fatalf("testdb: open: %v", err)
	}
	t.Cleanup(pool.Close)
	return pool
}

// dbName is a valid, unique PostgreSQL identifier derived from the test name.
func dbName(test string) string {
	s := strings.ToLower(test)
	s = strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' {
			return r
		}
		return '_'
	}, s)
	if len(s) > 40 {
		s = s[:40]
	}
	b := make([]byte, 4)
	_, _ = rand.Read(b)
	return fmt.Sprintf("t_%s_%s", s, hex.EncodeToString(b))
}
