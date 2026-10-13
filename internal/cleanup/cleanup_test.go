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
		`INSERT INTO evaluation_participants (evaluation_id, intra_user_id, role) VALUES (9000001, 100001, 'corrector')`, // the user takes part: the row is not an orphan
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
		// exams: over 8 days ago (registered: the registration cascades) / over 6 days ago / next week
		`INSERT INTO exams (id, name, begin_at, end_at) VALUES (20001, 'EXAM', now() - interval '8 days' - interval '3 hours', now() - interval '8 days')`,
		`INSERT INTO exams (id, name, begin_at, end_at) VALUES (20002, 'EXAM', now() - interval '6 days' - interval '3 hours', now() - interval '6 days')`,
		`INSERT INTO exams (id, name, begin_at, end_at) VALUES (20003, 'EXAM', now() + interval '7 days', now() + interval '7 days' + interval '3 hours')`,
		`INSERT INTO exam_registrations (user_id, exam_id) VALUES (100001, 20001), (100001, 20003)`,
		`INSERT INTO notifications (user_id, kind, dedupe_key, scheduled_for, title, body, status, created_at) VALUES (100001, 'exam_reminder', 'exam_reminder:u100001:x20001:t0:l60', now() - interval '8 days', 't', 'b', 'sent', now() - interval '9 days')`,
	} {
		if _, err := pool.Exec(ctx, stmt); err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}

	r, err := New(pool, Options{}).Once(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if r != (Report{Slots: 2, Notifications: 1, LoginCodes: 1, Sessions: 2, Feeds: 1, Exams: 1}) {
		t.Errorf("report: %+v", r)
	}
	for table, want := range map[string]int{
		"slots": 2, "slots WHERE id IN (3, 4)": 2, "evaluations": 1,
		"notifications": 2, "notifications WHERE dedupe_key = 'recent'": 1, "notification_deliveries": 0,
		"notifications WHERE kind = 'exam_reminder'": 1, // history about a deleted exam stays
		"login_codes": 1, "sessions": 2, "sessions WHERE token_hash IN ('\\x13', '\\x14')": 2,
		"calendar_feeds": 2, "calendar_feeds WHERE token_hash IN ('\\x22', '\\x23')": 2,
		"exams": 2, "exams WHERE id IN (20002, 20003)": 2, "exam_registrations": 1, "exam_registrations WHERE exam_id = 20003": 1,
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

// Shared mirror rows go once no app user is behind them: an evaluation whose
// participants are all deleted accounts or peers, then the profiles nothing
// references. Rows another user takes part in, a user's booked chunk points
// at or a user's notification refers to stay, and so does anything a sync
// touched in the last hour.
func TestOnceDeletesOrphanMirrorRows(t *testing.T) {
	pool := testdb.New(t)
	ctx := context.Background()
	for _, stmt := range []string{
		// user01 is an app user; user02 deleted the account (no users row); peer03–05 only ever appeared as participants.
		`INSERT INTO intra_users (id, login, synced_at) VALUES (100001, 'user01', now() - interval '2 hours'), (100002, 'user02', now() - interval '2 hours'),
		   (100003, 'peer03', now() - interval '2 hours'), (100004, 'peer04', now() - interval '2 hours'), (100005, 'peer05', now())`,
		`INSERT INTO users (id) VALUES (100001)`,
		// e1: user01 takes part → stays. e2: only user02 and peer04 → orphan.
		// e3: only user02, but user01's notification refers to it → stays.
		// e4: only user02, but user01's booked chunk points at it → stays.
		// e5: only user02, and a sync saw it a minute ago → stays this pass.
		`INSERT INTO evaluations (id, team_id, begin_at, duration_seconds, end_at, last_seen_at)
		 SELECT id, id - 1000000, now() + interval '1 day', 1800, now() + interval '1 day' + interval '30 minutes', now() - interval '2 hours'
		 FROM unnest(ARRAY[9000001, 9000002, 9000003, 9000004]::bigint[]) AS id`,
		`INSERT INTO evaluations (id, team_id, begin_at, duration_seconds, end_at, last_seen_at) VALUES (9000005, 8000005, now() + interval '1 day', 1800, now() + interval '1 day' + interval '30 minutes', now() - interval '1 minute')`,
		`INSERT INTO evaluation_participants (evaluation_id, intra_user_id, role) VALUES
		   (9000001, 100001, 'corrector'), (9000001, 100002, 'corrected'), (9000001, 100003, 'corrected'),
		   (9000002, 100002, 'corrector'), (9000002, 100004, 'corrected'),
		   (9000003, 100002, 'corrected'), (9000004, 100002, 'corrected'), (9000005, 100002, 'corrected')`,
		`INSERT INTO notifications (user_id, kind, dedupe_key, scheduled_for, title, body, status, evaluation_id) VALUES (100001, 'eval_reminder', 'e3', now() + interval '1 day', 't', 'b', 'pending', 9000003)`,
		`INSERT INTO slots (id, user_id, begin_at, end_at, booking, evaluation_id) VALUES (1, 100001, now() + interval '1 day', now() + interval '1 day' + interval '15 minutes', 'booked', 9000004)`,
	} {
		if _, err := pool.Exec(ctx, stmt); err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}
	pass := func(want Report, counts map[string]int) {
		t.Helper()
		r, err := New(pool, Options{}).Once(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if r != want {
			t.Errorf("report: %+v, want %+v", r, want)
		}
		for table, n := range counts {
			if got := count(t, pool, table); got != n {
				t.Errorf("%s: %d rows, want %d", table, got, n)
			}
		}
	}

	// Only e2 and peer04 go; user02's profile stays because e1 still names it.
	pass(Report{Evaluations: 1, IntraUsers: 1}, map[string]int{
		"evaluations": 4, "evaluations WHERE id = 9000002": 0, "evaluation_participants WHERE evaluation_id = 9000002": 0,
		"evaluation_participants": 6, "intra_users": 4, "intra_users WHERE id = 100004": 0, "notifications": 1, "slots": 1,
	})
	// An hour later the sync's grace is over for e5 and peer05.
	for _, stmt := range []string{
		`UPDATE evaluations SET last_seen_at = now() - interval '2 hours' WHERE id = 9000005`,
		`UPDATE intra_users SET synced_at = now() - interval '2 hours' WHERE id = 100005`,
	} {
		if _, err := pool.Exec(ctx, stmt); err != nil {
			t.Fatal(err)
		}
	}
	pass(Report{Evaluations: 1, IntraUsers: 1}, map[string]int{"evaluations": 3, "intra_users": 3, "intra_users WHERE id IN (100001, 100002, 100003)": 3})
	// When user01 deletes the account (notification and chunk cascade with
	// it), the rows that only user01 was behind follow on the next pass,
	// user01's own profile included.
	if _, err := pool.Exec(ctx, `DELETE FROM users WHERE id = 100001`); err != nil {
		t.Fatal(err)
	}
	pass(Report{Evaluations: 3, IntraUsers: 3}, map[string]int{"evaluations": 0, "evaluation_participants": 0, "intra_users": 0, "notifications": 0, "slots": 0})
	pass(Report{}, nil)
}
