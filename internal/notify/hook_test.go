package notify

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/jihoon42/slot-reminder-server/internal/dbgen"
	"github.com/jihoon42/slot-reminder-server/internal/intra"
	"github.com/jihoon42/slot-reminder-server/internal/store"
	"github.com/jihoon42/slot-reminder-server/internal/syncer"
	"github.com/jihoon42/slot-reminder-server/internal/testdb"
)

const hookUser = 100001

type hookHarness struct {
	t    *testing.T
	pool *store.Pool
	q    *dbgen.Queries
	hook *Hook
	now  time.Time
	eval time.Time // the seeded evaluation's begin_at
}

// newHookHarness seeds a Seoul user with one upcoming evaluation (in 3 h,
// they are corrected by user02), a class overlapping it, a personal event
// tomorrow overlapping an open 2 h window, and default settings.
func newHookHarness(t *testing.T) *hookHarness {
	t.Helper()
	pool := testdb.New(t)
	h := &hookHarness{t: t, pool: pool, q: dbgen.New(pool), hook: NewHook(nil)}
	h.now = time.Now().Truncate(time.Minute)
	h.hook.now = func() time.Time { return h.now }
	h.eval = h.now.Add(3 * time.Hour)
	ctx := context.Background()
	exec := func(stmt string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, stmt, args...); err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}
	exec(`INSERT INTO intra_users (id, login) VALUES (100001, 'user01'), (100002, 'user02')`)
	exec(`INSERT INTO users (id, timezone, locale) VALUES (100001, 'Asia/Seoul', 'ko')`)
	exec(`INSERT INTO notification_settings (user_id) VALUES (100001)`)
	exec(`INSERT INTO projects (id, name, slug) VALUES (1327, 'Philosophers', 'philosophers')`)
	exec(`INSERT INTO evaluations (id, team_id, project_id, begin_at, duration_seconds, end_at) VALUES (9000001, 8000001, 1327, $1, 1800, $2)`,
		h.eval, h.eval.Add(30*time.Minute))
	exec(`INSERT INTO evaluation_participants (evaluation_id, intra_user_id, role) VALUES (9000001, 100002, 'corrector'), (9000001, 100001, 'corrected')`)
	// An open window tomorrow at the same clock time: 8 free chunks = 2 h.
	w := h.eval.Add(24 * time.Hour)
	for i := 0; i < 8; i++ {
		b := w.Add(time.Duration(i) * 15 * time.Minute)
		exec(`INSERT INTO slots (id, user_id, begin_at, end_at, booking) VALUES ($1, 100001, $2, $3, 'free')`, int64(7000001+i), b, b.Add(15*time.Minute))
	}
	// A weekly class that covers the evaluation (every weekday, all day
	// long, so the test does not depend on the day it runs).
	exec(`INSERT INTO timetables (id, user_id, name, valid_from, valid_to) OVERRIDING SYSTEM VALUE VALUES (1, 100001, '2026-2', current_date - 30, current_date + 60)`)
	exec(`INSERT INTO timetable_items (id, timetable_id, title) OVERRIDING SYSTEM VALUE VALUES (1, 1, '운영체제')`)
	for wd := 1; wd <= 7; wd++ {
		exec(`INSERT INTO timetable_item_times (item_id, timetable_id, weekday, start_minute, end_minute) VALUES (1, 1, $1, 0, 1440)`, int16(wd))
	}
	exec(`INSERT INTO personal_events (user_id, title, starts_at, ends_at) VALUES (100001, '치과', $1, $2)`, w.Add(time.Hour), w.Add(3*time.Hour))
	return h
}

func (h *hookHarness) afterSync(events ...syncer.Event) {
	h.t.Helper()
	r := &syncer.Result{UserID: hookUser, Events: events}
	if err := h.hook.AfterSync(context.Background(), h.q, r); err != nil {
		h.t.Fatalf("AfterSync: %v", err)
	}
}

func (h *hookHarness) rows() map[string]string {
	h.t.Helper()
	out := map[string]string{}
	rows, err := h.pool.Query(context.Background(), `SELECT dedupe_key, status FROM notifications`)
	if err != nil {
		h.t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var k, s string
		if err := rows.Scan(&k, &s); err != nil {
			h.t.Fatal(err)
		}
		out[k] = s
	}
	return out
}

func TestHookPlansFromTheDatabase(t *testing.T) {
	h := newHookHarness(t)
	h.afterSync(syncer.Event{Kind: syncer.EvaluationCreated, EvaluationID: 9000001, Role: intra.RoleCorrected, BeginAt: h.eval})
	got := h.rows()
	want := []string{
		"eval_created:u100001:e9000001",
		"eval_reminder:u100001:e9000001:t" + itoa(h.eval.Unix()) + ":l60",
		"eval_reminder:u100001:e9000001:t" + itoa(h.eval.Unix()) + ":l15",
		"slot_reminder:u100001:t" + itoa(h.eval.Add(24*time.Hour).Unix()) + ":l30",
		"conflict:u100001:e9000001:t" + itoa(h.eval.Unix()),
		"conflict:u100001:w" + itoa(h.eval.Add(24*time.Hour).Unix()),
	}
	for _, k := range want {
		if got[k] != "pending" {
			t.Errorf("missing or not pending: %s (%q)", k, got[k])
		}
	}
	if len(got) != len(want) {
		t.Errorf("%d rows, want %d: %v", len(got), len(want), got)
	}
	var title, body string
	if err := h.pool.QueryRow(context.Background(), `SELECT title, body FROM notifications WHERE dedupe_key = $1`, want[0]).Scan(&title, &body); err != nil {
		t.Fatal(err)
	}
	if title != "평가 잡힘" || body == "" {
		t.Errorf("rendered text: %q / %q", title, body)
	}
	var conflictBody string
	if err := h.pool.QueryRow(context.Background(), `SELECT body FROM notifications WHERE dedupe_key = $1`, want[4]).Scan(&conflictBody); err != nil {
		t.Fatal(err)
	}
	if conflictBody == "" || conflictBody[len(conflictBody)-len("운영체제"):] != "운영체제" {
		t.Errorf("conflict body: %q", conflictBody)
	}

	// A second sync with no events re-plans the same keys: nothing new.
	h.afterSync()
	if again := h.rows(); len(again) != len(want) {
		t.Errorf("second run: %d rows", len(again))
	}
}

func TestHookCancelsRemindersAndRevivesThem(t *testing.T) {
	h := newHookHarness(t)
	h.afterSync(syncer.Event{Kind: syncer.EvaluationCreated, EvaluationID: 9000001, Role: intra.RoleCorrected, BeginAt: h.eval})

	// The evaluation vanishes: the mirror marks it cancelled and the engine
	// reports the event. Reminders and the conflict notice are cancelled.
	if _, err := h.pool.Exec(context.Background(), `UPDATE evaluations SET cancelled_at = now() WHERE id = 9000001`); err != nil {
		t.Fatal(err)
	}
	h.afterSync(syncer.Event{Kind: syncer.EvaluationCancelled, EvaluationID: 9000001, Role: intra.RoleCorrected, BeginAt: h.eval})
	got := h.rows()
	reminder := "eval_reminder:u100001:e9000001:t" + itoa(h.eval.Unix()) + ":l60"
	if got[reminder] != "cancelled" || got["conflict:u100001:e9000001:t"+itoa(h.eval.Unix())] != "cancelled" {
		t.Errorf("after cancellation: %v", got)
	}
	if got["eval_cancelled:u100001:e9000001:t"+itoa(h.eval.Unix())] != "pending" {
		t.Errorf("no cancellation notice: %v", got)
	}
	var cancelledBody string
	if err := h.pool.QueryRow(context.Background(), `SELECT body FROM notifications WHERE kind = 'eval_cancelled'`).Scan(&cancelledBody); err != nil {
		t.Fatal(err)
	}
	if cancelledBody == "" {
		t.Error("empty cancellation body")
	}

	// It comes back (the vanish was a hiccup): the same keys are revived.
	if _, err := h.pool.Exec(context.Background(), `UPDATE evaluations SET cancelled_at = NULL WHERE id = 9000001`); err != nil {
		t.Fatal(err)
	}
	h.afterSync(syncer.Event{Kind: syncer.EvaluationCreated, EvaluationID: 9000001, Role: intra.RoleCorrected, BeginAt: h.eval})
	got = h.rows()
	if got[reminder] != "pending" {
		t.Errorf("reminder not revived: %v", got)
	}
	// The created notice already exists (sent or pending): not duplicated.
	var n int
	if err := h.pool.QueryRow(context.Background(), `SELECT count(*) FROM notifications WHERE kind = 'eval_created'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Errorf("created notices: %d", n)
	}
}

// The all-day flag reaches the planner: all-day events under the
// evaluation and the window plan no conflict notice, a timed event does.
func TestHookLeavesAllDayEventsOutOfConflicts(t *testing.T) {
	h := newHookHarness(t)
	ctx := context.Background()
	exec := func(stmt string, args ...any) {
		t.Helper()
		if _, err := h.pool.Exec(ctx, stmt, args...); err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}
	// Drop the harness's class and dentist; put one all-day event on the
	// evaluation's local day and one spanning three days from it (which
	// covers tomorrow's window).
	exec(`DELETE FROM timetable_item_times`)
	exec(`DELETE FROM personal_events`)
	le := h.eval.In(mustZone("Asia/Seoul"))
	day := time.Date(le.Year(), le.Month(), le.Day(), 0, 0, 0, 0, le.Location())
	exec(`INSERT INTO personal_events (user_id, title, starts_at, ends_at, all_day) VALUES (100001, '휴가', $1, $2, true), (100001, '추석 연휴', $1, $3, true)`,
		day, day.AddDate(0, 0, 1), day.AddDate(0, 0, 3))
	h.afterSync(syncer.Event{Kind: syncer.EvaluationCreated, EvaluationID: 9000001, Role: intra.RoleCorrected, BeginAt: h.eval})
	got := h.rows()
	for k := range got {
		if strings.HasPrefix(k, "conflict:") {
			t.Errorf("conflict notice over all-day events: %s", k)
		}
	}
	if got["slot_reminder:u100001:t"+itoa(h.eval.Add(24*time.Hour).Unix())+":l30"] != "pending" {
		t.Errorf("the window was not planned at all: %v", got)
	}

	// A timed event at the evaluation's time is a conflict, named alone.
	exec(`INSERT INTO personal_events (user_id, title, starts_at, ends_at) VALUES (100001, '면접', $1, $2)`, h.eval, h.eval.Add(30*time.Minute))
	h.afterSync()
	key := "conflict:u100001:e9000001:t" + itoa(h.eval.Unix())
	if got := h.rows(); got[key] != "pending" || got["conflict:u100001:w"+itoa(h.eval.Add(24*time.Hour).Unix())] != "" {
		t.Errorf("after the timed event: %v", got)
	}
	var body string
	if err := h.pool.QueryRow(ctx, `SELECT body FROM notifications WHERE dedupe_key = $1`, key).Scan(&body); err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(body, ": 면접") {
		t.Errorf("conflict body: %q", body)
	}
}

func TestHookTokenInvalidNeedsNoMirror(t *testing.T) {
	h := newHookHarness(t)
	h.afterSync(syncer.Event{Kind: syncer.TokenInvalid})
	got := h.rows()
	day := h.now.In(mustZone("Asia/Seoul")).Format("2006-01-02")
	if got["intra_token_invalid:u100001:d"+day] != "pending" {
		t.Errorf("rows: %v", got)
	}
}

func mustZone(name string) *time.Location {
	loc, err := time.LoadLocation(name)
	if err != nil {
		panic(err)
	}
	return loc
}

// A pending slot reminder (and window conflict notice) whose window is no
// longer open after a sync is cancelled: the user closed the slot, or its
// first chunks (the window then begins later and gets its own row). A
// window that only lost its last chunks keeps its row; one that comes
// back revives it.
func TestHookCancelsRowsOfClosedWindows(t *testing.T) {
	h := newHookHarness(t)
	h.afterSync(syncer.Event{Kind: syncer.EvaluationCreated, EvaluationID: 9000001, Role: intra.RoleCorrected, BeginAt: h.eval})
	w := h.eval.Add(24 * time.Hour)
	reminder := "slot_reminder:u100001:t" + itoa(w.Unix()) + ":l30"
	conflict := "conflict:u100001:w" + itoa(w.Unix())
	exec := func(stmt string, args ...any) {
		t.Helper()
		if _, err := h.pool.Exec(context.Background(), stmt, args...); err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}

	// The last two chunks are closed: same window, still pending.
	exec(`UPDATE slots SET deleted_at = now() WHERE id IN (7000007, 7000008)`)
	h.afterSync()
	if got := h.rows(); got[reminder] != "pending" || got[conflict] != "pending" {
		t.Errorf("after shortening the end: %v", got)
	}

	// The first two chunks are closed: the window now begins 30 minutes
	// later — the old rows go, new ones come.
	exec(`UPDATE slots SET deleted_at = now() WHERE id IN (7000001, 7000002)`)
	h.afterSync()
	later := w.Add(30 * time.Minute)
	got := h.rows()
	if got[reminder] != "cancelled" || got[conflict] != "cancelled" {
		t.Errorf("after shortening the start: %v", got)
	}
	if got["slot_reminder:u100001:t"+itoa(later.Unix())+":l30"] != "pending" || got["conflict:u100001:w"+itoa(later.Unix())] != "pending" {
		t.Errorf("new window not planned: %v", got)
	}

	// The whole window is closed: its rows go; the evaluation's stay.
	exec(`UPDATE slots SET deleted_at = now() WHERE user_id = 100001`)
	h.afterSync()
	got = h.rows()
	if got["slot_reminder:u100001:t"+itoa(later.Unix())+":l30"] != "cancelled" || got["conflict:u100001:w"+itoa(later.Unix())] != "cancelled" {
		t.Errorf("after closing the window: %v", got)
	}
	if got["eval_reminder:u100001:e9000001:t"+itoa(h.eval.Unix())+":l15"] != "pending" {
		t.Errorf("evaluation rows touched: %v", got)
	}

	// The original window is back (the user opened it again, or the
	// intra hiccuped): the same keys are revived.
	exec(`UPDATE slots SET deleted_at = NULL WHERE user_id = 100001`)
	h.afterSync()
	got = h.rows()
	if got[reminder] != "pending" || got[conflict] != "pending" {
		t.Errorf("after reopening: %v", got)
	}
	if got["slot_reminder:u100001:t"+itoa(later.Unix())+":l30"] != "cancelled" {
		t.Errorf("the later window's row came back: %v", got)
	}
}
