package notify

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/jihoon42/slot-reminder-server/internal/dbgen"
	"github.com/jihoon42/slot-reminder-server/internal/store"
	"github.com/jihoon42/slot-reminder-server/internal/testdb"
)

// fakePusher answers by token: "ok" succeeds, "dead" is an invalid token,
// "busy" is transient, anything else a permanent provider error.
type fakePusher struct {
	mu    sync.Mutex
	calls []Message
	fail  error // when set, returned for every push (network-style)
}

func (f *fakePusher) Push(_ context.Context, t Target, m Message) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, m)
	if f.fail != nil {
		return "", f.fail
	}
	switch t.Token {
	case "ok":
		return "msg-" + t.Platform, nil
	case "dead":
		return "", &PushError{Status: 410, Reason: "Unregistered", Invalid: true}
	case "busy":
		return "", &PushError{Status: 503, Reason: "ServiceUnavailable", Retry: true}
	default:
		return "", &PushError{Status: 400, Reason: "BadRequest"}
	}
}

type dispatchHarness struct {
	t    *testing.T
	pool *store.Pool
	q    *dbgen.Queries
	apns *fakePusher
	fcm  *fakePusher
	d    *Dispatcher
}

func newDispatchHarness(t *testing.T) *dispatchHarness {
	t.Helper()
	pool := testdb.New(t)
	h := &dispatchHarness{t: t, pool: pool, q: dbgen.New(pool), apns: &fakePusher{}, fcm: &fakePusher{}}
	h.d = NewDispatcher(pool, h.apns, h.fcm, DispatchOptions{Batch: 10, MaxAttempts: 3, RetryBase: time.Minute})
	h.exec(`INSERT INTO intra_users (id, login) VALUES (100001, 'user01'), (100002, 'user02')`)
	h.exec(`INSERT INTO users (id) VALUES (100001), (100002)`)
	return h
}

func (h *dispatchHarness) exec(stmt string, args ...any) {
	h.t.Helper()
	if _, err := h.pool.Exec(context.Background(), stmt, args...); err != nil {
		h.t.Fatalf("%s: %v", stmt, err)
	}
}

func (h *dispatchHarness) device(user int64, installID, platform, token string, env *string) int64 {
	h.t.Helper()
	var id int64
	err := h.pool.QueryRow(context.Background(),
		`INSERT INTO devices (user_id, install_id, platform, push_token, push_env, push_enabled) VALUES ($1, $2, $3, $4, $5, true) RETURNING id`,
		user, installID, platform, token, env).Scan(&id)
	if err != nil {
		h.t.Fatal(err)
	}
	return id
}

func (h *dispatchHarness) notification(user int64, kind, key string, due time.Time) int64 {
	h.t.Helper()
	var id int64
	err := h.pool.QueryRow(context.Background(),
		`INSERT INTO notifications (user_id, kind, dedupe_key, scheduled_for, title, body, data) VALUES ($1, $2, $3, $4, 't', 'b', '{"evaluation_id": 9}') RETURNING id`,
		user, kind, key, due).Scan(&id)
	if err != nil {
		h.t.Fatal(err)
	}
	return id
}

func (h *dispatchHarness) status(id int64) (status string, attempts int, lastErr *string, scheduledFor time.Time) {
	h.t.Helper()
	if err := h.pool.QueryRow(context.Background(), `SELECT status, attempts, last_error, scheduled_for FROM notifications WHERE id = $1`, id).
		Scan(&status, &attempts, &lastErr, &scheduledFor); err != nil {
		h.t.Fatal(err)
	}
	return
}

func (h *dispatchHarness) deliveries(id int64) map[string]string { // provider → status
	h.t.Helper()
	out := map[string]string{}
	rows, err := h.pool.Query(context.Background(), `SELECT provider, status FROM notification_deliveries WHERE notification_id = $1`, id)
	if err != nil {
		h.t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var p, s string
		if err := rows.Scan(&p, &s); err != nil {
			h.t.Fatal(err)
		}
		out[p] = s
	}
	return out
}

func (h *dispatchHarness) once() int {
	h.t.Helper()
	n, err := h.d.Once(context.Background())
	if err != nil {
		h.t.Fatal(err)
	}
	return n
}

func sandbox() *string { s := "sandbox"; return &s }

func TestDispatchSendsToEveryLiveDeviceAndInvalidatesDeadOnes(t *testing.T) {
	h := newDispatchHarness(t)
	ios := h.device(100001, "11111111-1111-1111-1111-111111111111", "ios", "ok", sandbox())
	dead := h.device(100001, "22222222-2222-2222-2222-222222222222", "android", "dead", nil)
	past := time.Now().Add(-time.Minute)
	n1 := h.notification(100001, "eval_reminder", "eval_reminder:u100001:e9:t1:l15", past)
	later := h.notification(100001, "eval_created", "eval_created:u100001:e10", time.Now().Add(time.Hour))

	if n := h.once(); n != 1 {
		t.Fatalf("handled %d rows, want 1 (the future one must wait)", n)
	}
	status, attempts, _, _ := h.status(n1)
	if status != "sent" || attempts != 1 {
		t.Errorf("row 1: %s attempts=%d", status, attempts)
	}
	if got := h.deliveries(n1); got["apns"] != "sent" || got["fcm"] != "failed" {
		t.Errorf("deliveries: %v", got)
	}
	var invalidated bool
	if err := h.pool.QueryRow(context.Background(), `SELECT invalidated_at IS NOT NULL FROM devices WHERE id = $1`, dead).Scan(&invalidated); err != nil {
		t.Fatal(err)
	}
	if !invalidated {
		t.Error("dead token was not invalidated")
	}
	if err := h.pool.QueryRow(context.Background(), `SELECT invalidated_at IS NOT NULL FROM devices WHERE id = $1`, ios).Scan(&invalidated); err != nil {
		t.Fatal(err)
	}
	if invalidated {
		t.Error("live token was invalidated")
	}
	if status, _, _, _ := h.status(later); status != "pending" {
		t.Errorf("future row: %s", status)
	}
	// The message carried what the adapters need.
	m := h.apns.calls[0]
	if m.ID != n1 || m.Kind != KindEvalReminder || m.CollapseID != "eval_reminder:u100001:e9:t1:l15" || m.Data["evaluation_id"] != float64(9) ||
		m.Expires.Sub(time.Now()) > 61*time.Minute {
		t.Errorf("message: %+v", m)
	}
}

func TestDispatchRetriesTransientFailuresThenGivesUp(t *testing.T) {
	h := newDispatchHarness(t)
	h.device(100001, "11111111-1111-1111-1111-111111111111", "ios", "busy", sandbox())
	id := h.notification(100001, "eval_created", "eval_created:u100001:e1", time.Now().Add(-time.Second))

	h.once()
	status, attempts, lastErr, due := h.status(id)
	if status != "pending" || attempts != 1 || lastErr == nil || due.Sub(time.Now()) < 50*time.Second || due.Sub(time.Now()) > 70*time.Second {
		t.Errorf("after 1st failure: %s attempts=%d err=%v due in %v", status, attempts, lastErr, due.Sub(time.Now()))
	}
	// Not due yet: nothing happens.
	if n := h.once(); n != 0 {
		t.Errorf("retried early: %d", n)
	}
	// Make it due again twice more (attempt 2 waits 2 min, attempt 3 is final).
	h.exec(`UPDATE notifications SET scheduled_for = now() - interval '1 second' WHERE id = $1`, id)
	h.once()
	if status, attempts, _, due := h.status(id); status != "pending" || attempts != 2 || due.Sub(time.Now()) < 110*time.Second {
		t.Errorf("after 2nd failure: %s attempts=%d due in %v", status, attempts, due.Sub(time.Now()))
	}
	h.exec(`UPDATE notifications SET scheduled_for = now() - interval '1 second' WHERE id = $1`, id)
	h.once()
	if status, attempts, _, _ := h.status(id); status != "failed" || attempts != 3 {
		t.Errorf("after 3rd failure: %s attempts=%d", status, attempts)
	}
	if len(h.apns.calls) != 3 {
		t.Errorf("pushes: %d", len(h.apns.calls))
	}
}

func TestDispatchWithoutTargetsOrProvidersCompletesTheRow(t *testing.T) {
	h := newDispatchHarness(t)
	// No devices at all.
	n1 := h.notification(100001, "daily_digest", "daily_digest:u100001:d2026-09-15", time.Now().Add(-time.Second))
	// Android device but no FCM configured.
	h.d = NewDispatcher(h.pool, h.apns, nil, DispatchOptions{})
	h.device(100002, "33333333-3333-3333-3333-333333333333", "android", "ok", nil)
	n2 := h.notification(100002, "conflict", "conflict:u100002:e1:t1", time.Now().Add(-time.Second))
	h.once()
	for _, id := range []int64{n1, n2} {
		if status, _, _, _ := h.status(id); status != "sent" {
			t.Errorf("row %d: %s", id, status)
		}
		if len(h.deliveries(id)) != 0 {
			t.Errorf("row %d: deliveries recorded without a push", id)
		}
	}
	if len(h.fcm.calls) != 0 {
		t.Error("unconfigured FCM was called")
	}
}

func TestDispatchDeadTokenOnlyFailsImmediately(t *testing.T) {
	h := newDispatchHarness(t)
	h.device(100001, "11111111-1111-1111-1111-111111111111", "ios", "dead", sandbox())
	id := h.notification(100001, "eval_created", "eval_created:u100001:e1", time.Now().Add(-time.Second))
	h.once()
	status, attempts, lastErr, _ := h.status(id)
	if status != "failed" || attempts != 1 || lastErr == nil {
		t.Errorf("dead-token row: %s attempts=%d err=%v", status, attempts, lastErr)
	}
}

func TestDispatchNetworkErrorIsRetried(t *testing.T) {
	h := newDispatchHarness(t)
	h.apns.fail = errors.New("apns: dial tcp: connection refused")
	h.device(100001, "11111111-1111-1111-1111-111111111111", "ios", "ok", sandbox())
	id := h.notification(100001, "eval_created", "eval_created:u100001:e1", time.Now().Add(-time.Second))
	h.once()
	if status, attempts, _, _ := h.status(id); status != "pending" || attempts != 1 {
		t.Errorf("network failure: %s attempts=%d", status, attempts)
	}
	var invalidated bool
	if err := h.pool.QueryRow(context.Background(), `SELECT bool_or(invalidated_at IS NOT NULL) FROM devices`).Scan(&invalidated); err != nil {
		t.Fatal(err)
	}
	if invalidated {
		t.Error("a network error must not invalidate tokens")
	}
}

func TestDispatchRunStopsOnCancel(t *testing.T) {
	h := newDispatchHarness(t)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { _ = h.d.Run(ctx); close(done) }()
	time.Sleep(50 * time.Millisecond)
	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Run did not stop")
	}
}
