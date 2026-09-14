package store

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

// testPool connects to TEST_DATABASE_URL or skips the test.
func testPool(t *testing.T) *Pool {
	t.Helper()
	url := os.Getenv("TEST_DATABASE_URL")
	if url == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	p, err := Open(ctx, url)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(p.Close)
	return p
}

func TestOpenRejectsBadURL(t *testing.T) {
	if _, err := Open(context.Background(), "this is not a url"); err == nil {
		t.Fatal("expected an error")
	}
}

func TestTxHelper(t *testing.T) {
	p := testPool(t)
	ctx := context.Background()

	// A failing fn rolls back and its error comes back unchanged.
	sentinel := errors.New("boom")
	err := p.Tx(ctx, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT 1`); err != nil {
			return err
		}
		return sentinel
	})
	if !errors.Is(err, sentinel) {
		t.Fatalf("expected sentinel error, got %v", err)
	}

	// A successful fn commits: a table created inside is visible afterwards.
	name := "tx_probe_" + time.Now().UTC().Format("150405")
	if err := p.Tx(ctx, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `CREATE TABLE `+name+` (n int)`)
		return err
	}); err != nil {
		t.Fatalf("commit path: %v", err)
	}
	t.Cleanup(func() { _, _ = p.Exec(context.Background(), `DROP TABLE IF EXISTS `+name) })

	// A rolled-back fn leaves no trace.
	_ = p.Tx(ctx, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `INSERT INTO `+name+` VALUES (1)`); err != nil {
			return err
		}
		return sentinel
	})
	var n int
	if err := p.QueryRow(ctx, `SELECT count(*) FROM `+name).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatalf("rollback left %d rows", n)
	}
}
