// Package migrate runs the embedded goose migrations (db/migrations) against
// the configured database. It is the only place that uses database/sql; the
// rest of the server talks to PostgreSQL through pgx directly.
package migrate

import (
	"context"
	"database/sql"
	"fmt"
	"sync"

	_ "github.com/jackc/pgx/v5/stdlib" // registers the "pgx" database/sql driver
	"github.com/pressly/goose/v3"

	"github.com/jihoon42/slot-reminder-server/db"
)

const dir = "migrations"

var setup sync.Once

func configure() {
	setup.Do(func() {
		goose.SetBaseFS(db.Migrations)
		if err := goose.SetDialect("postgres"); err != nil {
			panic(fmt.Sprintf("goose dialect: %v", err))
		}
	})
}

// OpenSQL opens a database/sql handle for goose. Close it when done.
func OpenSQL(databaseURL string) (*sql.DB, error) {
	sqlDB, err := sql.Open("pgx", databaseURL)
	if err != nil {
		return nil, fmt.Errorf("open database: %w", err)
	}
	return sqlDB, nil
}

// ensureVersionTable creates goose's version table when the database is
// brand new. Up does this on its own, but Down/Reset/Status query the table
// first and fail with "relation goose_db_version does not exist" otherwise.
func ensureVersionTable(ctx context.Context, sqlDB *sql.DB) error {
	if _, err := goose.EnsureDBVersionContext(ctx, sqlDB); err != nil {
		return fmt.Errorf("ensure version table: %w", err)
	}
	return nil
}

// Up applies every pending migration.
func Up(ctx context.Context, sqlDB *sql.DB) error {
	configure()
	return goose.UpContext(ctx, sqlDB, dir)
}

// Down rolls back the most recent migration.
func Down(ctx context.Context, sqlDB *sql.DB) error {
	configure()
	if err := ensureVersionTable(ctx, sqlDB); err != nil {
		return err
	}
	return goose.DownContext(ctx, sqlDB, dir)
}

// Reset rolls back every migration (used by tests and CI round trips).
// Safe on an empty database.
func Reset(ctx context.Context, sqlDB *sql.DB) error {
	configure()
	if err := ensureVersionTable(ctx, sqlDB); err != nil {
		return err
	}
	return goose.ResetContext(ctx, sqlDB, dir)
}

// Status prints the migration table to stdout.
func Status(ctx context.Context, sqlDB *sql.DB) error {
	configure()
	if err := ensureVersionTable(ctx, sqlDB); err != nil {
		return err
	}
	return goose.StatusContext(ctx, sqlDB, dir)
}

// Version returns the current schema version (0 when nothing is applied).
func Version(ctx context.Context, sqlDB *sql.DB) (int64, error) {
	configure()
	return goose.GetDBVersionContext(ctx, sqlDB)
}
