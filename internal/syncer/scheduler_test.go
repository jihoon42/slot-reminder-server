package syncer

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/jihoon42/slot-reminder-server/internal/dbgen"
	"github.com/jihoon42/slot-reminder-server/internal/store"
	"github.com/jihoon42/slot-reminder-server/internal/testdb"
)

// fakeSyncer records who it was asked to sync and finishes the state row the
// way the Engine would.
type fakeSyncer struct {
	q     *dbgen.Queries
	mu    sync.Mutex
	seen  map[int64]int
	delay time.Duration
}

func (f *fakeSyncer) Sync(ctx context.Context, userID int64) (*Result, error) {
	f.mu.Lock()
	f.seen[userID]++
	f.mu.Unlock()
	time.Sleep(f.delay)
	err := f.q.FinishSyncOK(ctx, dbgen.FinishSyncOKParams{UserID: userID, NextInSeconds: 3600})
	return &Result{UserID: userID}, err
}

func (f *fakeSyncer) total() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, c := range f.seen {
		n += c
	}
	return n
}

type fixedBudget int

func (b fixedBudget) Budget() int { return int(b) }

func seedUsers(t *testing.T, pool *store.Pool, n int) {
	t.Helper()
	for i := 1; i <= n; i++ {
		for _, stmt := range []string{
			`INSERT INTO intra_users (id, login) VALUES ($1, 'u' || ($1::bigint)::text)`,
			`INSERT INTO users (id) VALUES ($1)`,
			`INSERT INTO sync_states (user_id, next_sync_at) VALUES ($1, now() - interval '1 minute')`,
		} {
			if _, err := pool.Exec(context.Background(), stmt, int64(i)); err != nil {
				t.Fatalf("%s: %v", stmt, err)
			}
		}
	}
}

func TestSchedulerDrainsDueUsersOnce(t *testing.T) {
	pool := testdb.New(t)
	seedUsers(t, pool, 5)
	fs := &fakeSyncer{q: dbgen.New(pool), seen: map[int64]int{}, delay: 20 * time.Millisecond}
	s := NewScheduler(pool, fs, fixedBudget(1000), SchedulerOptions{Tick: 50 * time.Millisecond, Concurrency: 2, Lease: time.Minute})

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { _ = s.Run(ctx); close(done) }()

	deadline := time.Now().Add(5 * time.Second)
	for fs.total() < 5 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	time.Sleep(200 * time.Millisecond) // give a wrongly repeated claim a chance to show
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("scheduler did not stop")
	}
	if fs.total() != 5 || len(fs.seen) != 5 {
		t.Fatalf("synced %d times over %d users: %v", fs.total(), len(fs.seen), fs.seen)
	}
	var leased int
	if err := pool.QueryRow(context.Background(), `SELECT count(*) FROM sync_states WHERE lease_until IS NOT NULL`).Scan(&leased); err != nil {
		t.Fatal(err)
	}
	if leased != 0 {
		t.Errorf("%d leases left behind", leased)
	}
}

func TestSchedulerHoldsBackAtTheReserve(t *testing.T) {
	pool := testdb.New(t)
	seedUsers(t, pool, 2)
	fs := &fakeSyncer{q: dbgen.New(pool), seen: map[int64]int{}}
	s := NewScheduler(pool, fs, fixedBudget(15), SchedulerOptions{Tick: 30 * time.Millisecond, Concurrency: 2, Reserve: 20})
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	_ = s.Run(ctx)
	if fs.total() != 0 {
		t.Errorf("synced %d users with the budget below the reserve", fs.total())
	}
}
