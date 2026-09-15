package cleanup

import (
	"context"
	"testing"
	"time"

	"github.com/jihoon42/slot-reminder-server/internal/store"
	"github.com/jihoon42/slot-reminder-server/internal/testdb"
)

func count(t *testing.T, pool *store.Pool, table string) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(context.Background(), "SELECT count(*) FROM "+table).Scan(&n); err != nil {
		t.Fatalf("count %s: %v", table, err)
	}
	return n
}

// One row on each side of every retention line.
func TestOnceKeepsRecentRowsAndDeletesOldOnes(t *testing.T) {
	pool := testdb.New(t)
	ctx := context.Background()
	for _, stmt := range []string{
		`INSERT INTO intra_users (id, login) VALUES (100001, 'user01')`,
		`INSERT INTO users (id) VALUES (100001)`,
		`INSERT INTO evaluations (id, team_id, begin_at, duration_seconds, end_at) VALUES (9000001, 8000001, now() - interval '100 days', 1800, now() - interval '100 days' + interval '30 minutes')`,
		// slots: ended 100 days ago (booked, evaluation stays) / closed 100 days ago / closed yesterday / upcoming
		`INSERT INTO slots (id, user_id, begin_at, end_at, booking, evaluation_id) VALUES (1, 100001, now() - interval '100 days', now() - interval '100 days' + interval '15 minutes', 'booked', 9000001)`,
		`INSERT INTO slots (id, user_id, begin_at, end_at, booking, deleted_at) VALUES (2, 100001, now() + interval '1 day', now() + interval '1 day' + interval '15 minutes', 'free', now() - interval '100 days')`,
		`INSERT INTO slots (id, user_id, begin_at, end_at, booking, deleted_at) VALUES (3, 100001, now() - interval '10 days', now() - interval '10 days' + interval '15 minutes', 'free', now() - interval '1 day')`,
		`INSERT INTO slots (id, user_id, begin_at, end_at, booking) VALUES (4, 100001, now() + interval '2 days', now() + interval '2 days' + interval '15 minutes', 'free')`,
		// notifications: 200 days old (with a delivery) / 100 days old
		`INSERT INTO devices (user_id, install_id, platform) VALUES (100001, '11111111-2222-4333-8444-555555555555', 'android')`,
		`INSERT INTO notifications (user_id, kind, dedupe_key, scheduled_for, title, body, status, created_at) VALUES (100001, 'eval_reminder', 'old', now() - interval '200 days', 't', 'b', 'sent', now() - interval '200 days')`,
		`INSERT INTO notification_deliveries (notification_id, device_id, provider, status) SELECT n.id, d.id, 'fcm', 'sent' FROM notifications n, devices d WHERE n.dedupe_key = 'old'`,
		`INSERT INTO notifications (user_id, kind, dedupe_key, scheduled_for, title, body, status, created_at) VALUES (100001, 'eval_reminder', 'recent', now() - interval '100 days', 't', 'b', 'sent', now() - interval '100 days')`,
		// login codes: expired 2 days ago / expired an hour ago (still inside the grace day)
		`INSERT INTO login_codes (code_hash, user_id, platform, expires_at) VALUES ('\x01', 100001, 'ios', now() - interval '2 days')`,
		`INSERT INTO login_codes (code_hash, user_id, platform, expires_at) VALUES ('\x02', 100001, 'ios', now() - interval '1 hour')`,
		// sessions: expired 40 days ago / revoked 40 days ago but not expired / expired 10 days ago / live
		`INSERT INTO sessions (user_id, token_hash, platform, expires_at) VALUES (100001, '\x11', 'ios', now() - interval '40 days')`,
		`INSERT INTO sessions (user_id, token_hash, platform, expires_at, revoked_at) VALUES (100001, '\x12', 'ios', now() + interval '100 days', now() - interval '40 days')`,
		`INSERT INTO sessions (user_id, token_hash, platform, expires_at) VALUES (100001, '\x13', 'ios', now() - interval '10 days')`,
		`INSERT INTO sessions (user_id, token_hash, platform, expires_at) VALUES (100001, '\x14', 'ios', now() + interval '100 days')`,
		// feeds: revoked 100 days ago / revoked yesterday / live
		`INSERT INTO calendar_feeds (user_id, token_hash, revoked_at) VALUES (100001, '\x21', now() - interval '100 days')`,
		`INSERT INTO calendar_feeds (user_id, token_hash, revoked_at) VALUES (100001, '\x22', now() - interval '1 day')`,
		`INSERT INTO calendar_feeds (user_id, token_hash) VALUES (100001, '\x23')`,
	} {
		if _, err := pool.Exec(ctx, stmt); err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}

	r, err := New(pool, Options{}).Once(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if r != (Report{Slots: 2, Notifications: 1, LoginCodes: 1, Sessions: 2, Feeds: 1}) {
		t.Errorf("report: %+v", r)
	}
	for table, want := range map[string]int{
		"slots": 2, "slots WHERE id IN (3, 4)": 2, "evaluations": 1,
		"notifications": 1, "notifications WHERE dedupe_key = 'recent'": 1, "notification_deliveries": 0,
		"login_codes": 1, "sessions": 2, "sessions WHERE token_hash IN ('\\x13', '\\x14')": 2,
		"calendar_feeds": 2, "calendar_feeds WHERE token_hash IN ('\\x22', '\\x23')": 2,
	} {
		if n := count(t, pool, table); n != want {
			t.Errorf("%s: %d rows, want %d", table, n, want)
		}
	}
	// A second pass finds nothing.
	if r, err := New(pool, Options{}).Once(ctx); err != nil || r != (Report{}) {
		t.Errorf("second pass: %+v %v", r, err)
	}
}

func TestRunPassesOnScheduleAndStops(t *testing.T) {
	pool := testdb.New(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	for _, stmt := range []string{
		`INSERT INTO intra_users (id, login) VALUES (100001, 'user01')`,
		`INSERT INTO users (id) VALUES (100001)`,
		`INSERT INTO login_codes (code_hash, user_id, platform, expires_at) VALUES ('\x01', 100001, 'ios', now() - interval '2 days')`,
	} {
		if _, err := pool.Exec(ctx, stmt); err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}
	j := New(pool, Options{InitialDelay: 20 * time.Millisecond, Interval: 50 * time.Millisecond})
	done := make(chan error, 1)
	go func() { done <- j.Run(ctx) }()
	deadline := time.Now().Add(5 * time.Second)
	for count(t, pool, "login_codes") != 0 {
		if time.Now().After(deadline) {
			t.Fatal("the first pass never ran")
		}
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("run: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not stop")
	}
}
