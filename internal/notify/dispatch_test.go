package notify

import (
	"context"
	"errors"
	"strings"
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

// newDispatchHarness seeds two users: 100001 (Seoul, Korean) and 100002
// (defaults), plus two more intra users to take part in evaluations.
func newDispatchHarness(t *testing.T) *dispatchHarness {
	t.Helper()
	pool := testdb.New(t)
	h := &dispatchHarness{t: t, pool: pool, q: dbgen.New(pool), apns: &fakePusher{}, fcm: &fakePusher{}}
	h.d = NewDispatcher(pool, h.apns, h.fcm, DispatchOptions{Batch: 10, MaxAttempts: 3, RetryBase: time.Minute})
	h.exec(`INSERT INTO intra_users (id, login) VALUES (100001, 'user01'), (100002, 'user02'), (100003, 'user03'), (100004, 'user04')`)
	h.exec(`INSERT INTO users (id, timezone, locale) VALUES (100001, 'Asia/Seoul', 'ko'), (100002, 'Asia/Seoul', 'en')`)
	h.exec(`INSERT INTO projects (id, name, slug) VALUES (1327, 'Philosophers', 'philosophers')`)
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

// evaluation mirrors one evaluation of 30 minutes where user takes the
// given role; the other side is user02 (corrector) or, for a corrector,
// nobody yet: the intra hides the team until later.
func (h *dispatchHarness) evaluation(id int64, user int64, role Role, begin time.Time, project *int64) {
	h.t.Helper()
	h.exec(`INSERT INTO evaluations (id, team_id, project_id, begin_at, duration_seconds, end_at) VALUES ($1, NULL, $2, $3, 1800, $4)`,
		id, project, begin, begin.Add(30*time.Minute))
	h.exec(`INSERT INTO evaluation_participants (evaluation_id, intra_user_id, role) VALUES ($1, $2, $3)`, id, user, string(role))
	if role == RoleCorrected {
		h.exec(`INSERT INTO evaluation_participants (evaluation_id, intra_user_id, role) VALUES ($1, 100002, 'corrector')`, id)
	}
}

// window opens chunks free 15-minute chunks from begin; ids start at base.
func (h *dispatchHarness) window(user int64, base int64, begin time.Time, chunks int) {
	h.t.Helper()
	for i := 0; i < chunks; i++ {
		b := begin.Add(time.Duration(i) * 15 * time.Minute)
		h.exec(`INSERT INTO slots (id, user_id, begin_at, end_at, booking) VALUES ($1, $2, $3, $4, 'free')`, base+int64(i), user, b, b.Add(15*time.Minute))
	}
}

// row queues a notification as the planner would have, already due.
func (h *dispatchHarness) row(user int64, kind Kind, key string, evalID *int64, title, body, data string) int64 {
	h.t.Helper()
	var id int64
	err := h.pool.QueryRow(context.Background(),
		`INSERT INTO notifications (user_id, kind, dedupe_key, evaluation_id, scheduled_for, title, body, data) VALUES ($1, $2, $3, $4, now() - interval '1 second', $5, $6, $7) RETURNING id`,
		user, string(kind), key, evalID, title, body, data).Scan(&id)
	if err != nil {
		h.t.Fatal(err)
	}
	return id
}

// notification is the old, subject-free shape for the delivery tests: an
// eval_cancelled row goes out as planned, whatever the mirror says.
func (h *dispatchHarness) notification(user int64, key string, due time.Time) int64 {
	h.t.Helper()
	var id int64
	err := h.pool.QueryRow(context.Background(),
		`INSERT INTO notifications (user_id, kind, dedupe_key, scheduled_for, title, body, data) VALUES ($1, 'eval_cancelled', $2, $3, 't', 'b', '{"evaluation_id": 9}') RETURNING id`,
		user, key, due).Scan(&id)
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

func (h *dispatchHarness) text(id int64) (title, body string) {
	h.t.Helper()
	if err := h.pool.QueryRow(context.Background(), `SELECT title, body FROM notifications WHERE id = $1`, id).Scan(&title, &body); err != nil {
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

// pushed returns the last message the APNs fake received, after checking
// how many it has.
func (h *dispatchHarness) pushed(n int) Message {
	h.t.Helper()
	if len(h.apns.calls) != n {
		h.t.Fatalf("apns pushes: %d, want %d", len(h.apns.calls), n)
	}
	if n == 0 {
		return Message{}
	}
	return h.apns.calls[n-1]
}

func sandbox() *string { s := "sandbox"; return &s }

func ptr[T any](v T) *T { return &v }

func TestDispatchSendsToEveryLiveDeviceAndInvalidatesDeadOnes(t *testing.T) {
	h := newDispatchHarness(t)
	ios := h.device(100001, "11111111-1111-1111-1111-111111111111", "ios", "ok", sandbox())
	dead := h.device(100001, "22222222-2222-2222-2222-222222222222", "android", "dead", nil)
	begin := time.Now().Add(15 * time.Minute).Truncate(time.Minute)
	h.evaluation(9, 100001, RoleCorrected, begin, ptr(int64(1327)))
	key := "eval_reminder:u100001:e9:t" + itoa(begin.Unix()) + ":l15"
	n1 := h.row(100001, KindEvalReminder, key, ptr(int64(9)), "t", "b", `{"evaluation_id": 9}`)
	later := h.notification(100001, "eval_cancelled:u100001:e10:t1", time.Now().Add(time.Hour))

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
	// The message carried what the adapters need, with the text rendered
	// at send time (the row was queued with placeholders).
	m := h.pushed(1)
	if m.ID != n1 || m.Kind != KindEvalReminder || m.CollapseID != key || m.Data["evaluation_id"] != float64(9) ||
		m.Expires.Sub(time.Now()) > 61*time.Minute {
		t.Errorf("message: %+v", m)
	}
	if m.Title != "15분 뒤 평가" || !strings.HasSuffix(m.Body, " · Philosophers — 평가자 user02") {
		t.Errorf("rendered at send time: %q / %q", m.Title, m.Body)
	}
	if title, body := h.text(n1); title != m.Title || body != m.Body {
		t.Errorf("row keeps other words than the push: %q / %q", title, body)
	}
}

func TestDispatchRetriesTransientFailuresThenGivesUp(t *testing.T) {
	h := newDispatchHarness(t)
	h.device(100001, "11111111-1111-1111-1111-111111111111", "ios", "busy", sandbox())
	id := h.notification(100001, "eval_cancelled:u100001:e1:t1", time.Now().Add(-time.Second))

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
	// No devices at all: a digest with something to tell.
	begin := time.Now().Add(2 * time.Hour)
	h.evaluation(9, 100001, RoleCorrected, begin, ptr(int64(1327)))
	day := begin.In(mustZone("Asia/Seoul")).Format("2006-01-02")
	n1 := h.row(100001, KindDailyDigest, "daily_digest:u100001:d"+day, nil, "t", "b", `{"date": "`+day+`"}`)
	// Android device but no FCM configured.
	h.d = NewDispatcher(h.pool, h.apns, nil, DispatchOptions{})
	h.device(100002, "33333333-3333-3333-3333-333333333333", "android", "ok", nil)
	n2 := h.notification(100002, "eval_cancelled:u100002:e1:t1", time.Now().Add(-time.Second))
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
	// The digest was rendered at send time all the same: the history shows it.
	if title, body := h.text(n1); title != "오늘 일정" || !strings.HasPrefix(body, "평가 1건 · 열린 슬롯 0개\n") || !strings.HasSuffix(body, " Philosophers (피평가)") {
		t.Errorf("digest text: %q / %q", title, body)
	}
}

func TestDispatchDeadTokenOnlyFailsImmediately(t *testing.T) {
	h := newDispatchHarness(t)
	h.device(100001, "11111111-1111-1111-1111-111111111111", "ios", "dead", sandbox())
	id := h.notification(100001, "eval_cancelled:u100001:e1:t1", time.Now().Add(-time.Second))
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
	id := h.notification(100001, "eval_cancelled:u100001:e1:t1", time.Now().Add(-time.Second))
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

// ---------------------------------------------------------------- send-time rendering

// A reminder planned the day before, while the intra still hid the team,
// goes out with the words of the moment it is sent: "today", and the team.
func TestDispatchRendersReminderAtSendTime(t *testing.T) {
	h := newDispatchHarness(t)
	h.device(100001, "11111111-1111-1111-1111-111111111111", "ios", "ok", sandbox())
	seoul := mustZone("Asia/Seoul")
	begin := time.Date(2026, 9, 16, 14, 0, 0, 0, seoul)
	h.d.now = func() time.Time { return begin.Add(-15 * time.Minute) } // 13:45 on the day
	// Planned on the 15th, as the corrector of a team the intra hid.
	h.evaluation(9000001, 100001, RoleCorrector, begin, nil)
	key := "eval_reminder:u100001:e9000001:t" + itoa(begin.Unix()) + ":l15"
	id := h.row(100001, KindEvalReminder, key, ptr(int64(9000001)), "15분 뒤 평가", "내일 14:00 · 평가 — 미공개 팀을 평가합니다", `{"evaluation_id": 9000001}`)
	// Since then the team (and with it the project) became visible.
	h.exec(`UPDATE evaluations SET team_id = 8000001, project_id = 1327 WHERE id = 9000001`)
	h.exec(`INSERT INTO evaluation_participants (evaluation_id, intra_user_id, role) VALUES (9000001, 100003, 'corrected'), (9000001, 100004, 'corrected')`)

	h.once()
	m := h.pushed(1)
	if m.Title != "15분 뒤 평가" || m.Body != "오늘 14:00 · Philosophers — user03, user04 팀을 평가합니다" {
		t.Errorf("pushed: %q / %q", m.Title, m.Body)
	}
	status, _, _, _ := h.status(id)
	title, body := h.text(id)
	if status != "sent" || title != m.Title || body != m.Body {
		t.Errorf("row: %s %q / %q", status, title, body)
	}
}

// The user's language and zone are read at send time too.
func TestDispatchRendersInTheUsersCurrentLocale(t *testing.T) {
	h := newDispatchHarness(t)
	h.device(100001, "11111111-1111-1111-1111-111111111111", "ios", "ok", sandbox())
	seoul := mustZone("Asia/Seoul")
	begin := time.Date(2026, 9, 16, 14, 0, 0, 0, seoul)
	h.d.now = func() time.Time { return begin.Add(-time.Hour) }
	h.evaluation(9000001, 100001, RoleCorrected, begin, ptr(int64(1327)))
	id := h.row(100001, KindEvalReminder, "eval_reminder:u100001:e9000001:t"+itoa(begin.Unix())+":l60", ptr(int64(9000001)),
		"1시간 뒤 평가", "내일 14:00 · Philosophers — 평가자 user02", `{"evaluation_id": 9000001}`)
	h.exec(`UPDATE users SET locale = 'en', timezone = 'Europe/Paris' WHERE id = 100001`)
	h.once()
	m := h.pushed(1)
	if m.Title != "Evaluation in 1 h" || m.Body != "today 7:00 AM · Philosophers — evaluator: user02" {
		t.Errorf("pushed: %q / %q", m.Title, m.Body)
	}
	if status, _, _, _ := h.status(id); status != "sent" {
		t.Errorf("row: %s", status)
	}
}

// A row whose subject is gone is cancelled instead of sent: the evaluation
// was cancelled, or moved away from the time the row is about, or the
// user dropped out of it, or the slot window was closed.
func TestDispatchCancelsRowsWhoseSubjectIsGone(t *testing.T) {
	h := newDispatchHarness(t)
	h.device(100001, "11111111-1111-1111-1111-111111111111", "ios", "ok", sandbox())
	seoul := mustZone("Asia/Seoul")
	now := time.Date(2026, 9, 16, 13, 45, 0, 0, seoul)
	h.d.now = func() time.Time { return now }
	begin := now.Add(15 * time.Minute)
	eval := `{"evaluation_id": 1}`

	h.evaluation(1, 100001, RoleCorrected, begin, ptr(int64(1327)))
	h.exec(`UPDATE evaluations SET cancelled_at = now() WHERE id = 1`)
	cancelled := h.row(100001, KindEvalReminder, "eval_reminder:u100001:e1:t"+itoa(begin.Unix())+":l15", ptr(int64(1)), "t", "b", eval)

	h.evaluation(2, 100001, RoleCorrected, begin.Add(2*time.Hour), ptr(int64(1327))) // moved to 16:00; the row is about 14:00
	moved := h.row(100001, KindEvalReminder, "eval_reminder:u100001:e2:t"+itoa(begin.Unix())+":l15", ptr(int64(2)), "t", "b", `{"evaluation_id": 2}`)

	h.evaluation(3, 100003, RoleCorrected, begin, ptr(int64(1327))) // user01 is not in this one
	notMine := h.row(100001, KindEvalReminder, "eval_reminder:u100001:e3:t"+itoa(begin.Unix())+":l15", ptr(int64(3)), "t", "b", `{"evaluation_id": 3}`)

	h.evaluation(4, 100001, RoleCorrected, now.Add(-time.Hour), ptr(int64(1327))) // ended at 13:30
	over := h.row(100001, KindEvalReminder, "eval_reminder:u100001:e4:t"+itoa(now.Add(-time.Hour).Unix())+":l15", ptr(int64(4)), "t", "b", `{"evaluation_id": 4}`)

	wbegin := now.Add(30 * time.Minute)
	h.window(100001, 7000001, wbegin, 4)
	h.exec(`UPDATE slots SET deleted_at = now() WHERE user_id = 100001`) // closed on the intra after the row was planned
	closed := h.row(100001, KindSlotReminder, "slot_reminder:u100001:t"+itoa(wbegin.Unix())+":l30", nil, "t", "b", `{}`)

	h.once()
	h.pushed(0)
	for name, id := range map[string]int64{"cancelled": cancelled, "moved": moved, "not mine": notMine, "over": over, "closed window": closed} {
		if status, attempts, _, _ := h.status(id); status != "cancelled" || attempts != 0 {
			t.Errorf("%s: %s attempts=%d", name, status, attempts)
		}
	}
}

// A window that lost chunks after the reminder was planned goes out with
// its length of now; a window that moved its beginning is a different
// window (the hook cancels its row — see the hook tests).
func TestDispatchRendersWindowAsItIsNow(t *testing.T) {
	h := newDispatchHarness(t)
	h.device(100001, "11111111-1111-1111-1111-111111111111", "ios", "ok", sandbox())
	seoul := mustZone("Asia/Seoul")
	wbegin := time.Date(2026, 9, 16, 14, 0, 0, 0, seoul)
	h.d.now = func() time.Time { return wbegin.Add(-30 * time.Minute) }
	h.window(100001, 7000001, wbegin, 8) // 2 h when planned
	id := h.row(100001, KindSlotReminder, "slot_reminder:u100001:t"+itoa(wbegin.Unix())+":l30", nil, "30분 뒤 열린 슬롯", "planned with 2시간", `{}`)
	h.exec(`UPDATE slots SET deleted_at = now() WHERE begin_at >= $1`, wbegin.Add(time.Hour)) // the last hour was closed
	h.once()
	m := h.pushed(1)
	if m.Title != "30분 뒤 열린 슬롯" || !strings.Contains(m.Body, "오늘 14:00") || !strings.Contains(m.Body, "1시간") || strings.Contains(m.Body, "2시간") {
		t.Errorf("pushed: %q / %q", m.Title, m.Body)
	}
	if _, body := h.text(id); body != m.Body {
		t.Errorf("row body %q, pushed %q", body, m.Body)
	}
}

// The digest lists the day as it is when it goes out, and is dropped when
// the day emptied in the meantime.
func TestDispatchRendersDigestAtSendTime(t *testing.T) {
	h := newDispatchHarness(t)
	h.device(100001, "11111111-1111-1111-1111-111111111111", "ios", "ok", sandbox())
	seoul := mustZone("Asia/Seoul")
	morning := time.Date(2026, 9, 16, 8, 0, 0, 0, seoul)
	h.d.now = func() time.Time { return morning }
	// Planned 90 minutes earlier with one evaluation; since then another
	// one was booked and a window opened.
	h.evaluation(1, 100001, RoleCorrected, morning.Add(6*time.Hour), ptr(int64(1327)))
	id := h.row(100001, KindDailyDigest, "daily_digest:u100001:d2026-09-16", nil, "오늘 일정", "평가 1건 · 열린 슬롯 0개\n14:00 Philosophers (피평가)", `{"date": "2026-09-16"}`)
	h.evaluation(2, 100001, RoleCorrector, morning.Add(2*time.Hour), nil)
	h.window(100001, 7000001, morning.Add(4*time.Hour), 6)
	h.once()
	m := h.pushed(1)
	want := "평가 2건 · 열린 슬롯 1개\n10:00 평가 (평가자)\n12:00 열린 슬롯 (1시간 30분)\n14:00 Philosophers (피평가)"
	if m.Title != "오늘 일정" || m.Body != want {
		t.Errorf("pushed: %q / %q", m.Title, m.Body)
	}
	if _, body := h.text(id); body != want {
		t.Errorf("row body: %q", body)
	}

	// The next day's digest: everything that day was cancelled since.
	h.evaluation(3, 100001, RoleCorrected, morning.Add(30*time.Hour), ptr(int64(1327)))
	h.exec(`UPDATE evaluations SET cancelled_at = now() WHERE id = 3`)
	empty := h.row(100001, KindDailyDigest, "daily_digest:u100001:d2026-09-17", nil, "오늘 일정", "평가 1건 · 열린 슬롯 0개\n14:00 Philosophers (피평가)", `{"date": "2026-09-17"}`)
	h.d.now = func() time.Time { return morning.AddDate(0, 0, 1) }
	h.once()
	h.pushed(1)
	if status, _, _, _ := h.status(empty); status != "cancelled" {
		t.Errorf("empty digest: %s", status)
	}
}

// A conflict notice deferred by quiet hours names the classes overlapping
// now, and is dropped when nothing overlaps any more (the class moved) or
// the window is gone.
func TestDispatchRendersConflictAtSendTime(t *testing.T) {
	h := newDispatchHarness(t)
	h.device(100001, "11111111-1111-1111-1111-111111111111", "ios", "ok", sandbox())
	seoul := mustZone("Asia/Seoul")
	morning := time.Date(2026, 9, 16, 8, 0, 0, 0, seoul)
	h.d.now = func() time.Time { return morning }
	begin := morning.Add(6 * time.Hour) // 14:00–14:30
	h.evaluation(1, 100001, RoleCorrected, begin, ptr(int64(1327)))
	h.exec(`INSERT INTO personal_events (user_id, title, starts_at, ends_at) VALUES (100001, '치과', $1, $2)`, begin, begin.Add(time.Hour))
	still := h.row(100001, KindConflict, "conflict:u100001:e1:t"+itoa(begin.Unix()), ptr(int64(1)), "일정 겹침", "내일 14:00 Philosophers 평가가 다른 일정과 겹칩니다: 운영체제", `{"evaluation_id": 1}`)

	begin2 := morning.Add(8 * time.Hour) // 16:00: the class that overlapped it was moved away
	h.evaluation(2, 100001, RoleCorrected, begin2, ptr(int64(1327)))
	gone := h.row(100001, KindConflict, "conflict:u100001:e2:t"+itoa(begin2.Unix()), ptr(int64(2)), "일정 겹침", "내일 16:00 Philosophers 평가가 다른 일정과 겹칩니다: 운영체제", `{"evaluation_id": 2}`)

	wbegin := morning.Add(10 * time.Hour) // 18:00 window, closed since
	h.window(100001, 7000001, wbegin, 4)
	h.exec(`UPDATE slots SET deleted_at = now() WHERE user_id = 100001`)
	closed := h.row(100001, KindConflict, "conflict:u100001:w"+itoa(wbegin.Unix()), nil, "일정 겹침", "내일 18:00에 열어 둔 슬롯이 다른 일정과 겹칩니다: 운영체제", `{}`)

	h.once()
	m := h.pushed(1)
	if m.ID != still || m.Body != "오늘 14:00 Philosophers 평가가 다른 일정과 겹칩니다: 치과" {
		t.Errorf("pushed: %d %q", m.ID, m.Body)
	}
	for name, id := range map[string]int64{"no overlap": gone, "closed window": closed} {
		if status, _, _, _ := h.status(id); status != "cancelled" {
			t.Errorf("%s: %s", name, status)
		}
	}
}

// eval_cancelled and eval_rescheduled carry the event's own words: they go
// out as planned, however the mirror looks now.
func TestDispatchSendsEventNoticesAsPlanned(t *testing.T) {
	h := newDispatchHarness(t)
	h.device(100001, "11111111-1111-1111-1111-111111111111", "ios", "ok", sandbox())
	// No such evaluation in the mirror at all.
	id := h.row(100001, KindEvalRescheduled, "eval_rescheduled:u100001:e1:t1", nil, "평가 시간 변경", "x 평가 시간이 바뀌었습니다: 오늘 15:00 → 내일 16:00", `{"evaluation_id": 1}`)
	h.once()
	m := h.pushed(1)
	if m.Body != "x 평가 시간이 바뀌었습니다: 오늘 15:00 → 내일 16:00" {
		t.Errorf("pushed: %q", m.Body)
	}
	if status, _, _, _ := h.status(id); status != "sent" {
		t.Errorf("row: %s", status)
	}
}
