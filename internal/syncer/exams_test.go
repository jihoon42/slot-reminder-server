package syncer

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jihoon42/slot-reminder-server/internal/intra"
)

func (h *harness) examsEngine() {
	h.engine = New(h.pool, h.fake, h.cipher, Options{Notifier: h.notifier, Exams: true})
	h.engine.now = func() time.Time { return h.now }
}

func (h *harness) backdateExamsAttempt(d time.Duration) {
	h.t.Helper()
	if _, err := h.pool.Exec(context.Background(),
		`UPDATE sync_states SET exams_attempted_at = exams_attempted_at - ($1::bigint * interval '1 second') WHERE user_id = $2`,
		int64(d/time.Second), int64(userID)); err != nil {
		h.t.Fatal(err)
	}
}

// registrations lists the user's registered exam ids, ascending.
func (h *harness) registrations() []int64 {
	h.t.Helper()
	rows, err := h.pool.Query(context.Background(), `SELECT exam_id FROM exam_registrations WHERE user_id = $1 ORDER BY exam_id`, int64(userID))
	if err != nil {
		h.t.Fatal(err)
	}
	defer rows.Close()
	var out []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			h.t.Fatal(err)
		}
		out = append(out, id)
	}
	return out
}

// scriptedExams is a set of registrations around now: one too old for the
// read, one that ended hours ago (inside the day of look-behind), one
// tomorrow afternoon, one in forty days and one beyond the sixty-day
// horizon.
func (h *harness) scriptedExams() []intra.Exam {
	at := func(d time.Duration, hours int) intra.Exam {
		b := h.now.Add(d)
		return intra.Exam{ID: 20000 + int64(d/time.Hour), Name: "EXAM", BeginAt: b, EndAt: b.Add(time.Duration(hours) * time.Hour),
			Location: "cluster3", CampusID: 69, CampusName: "Gyeongsan"}
	}
	return []intra.Exam{at(-48*time.Hour, 3), at(-12*time.Hour, 3), at(24*time.Hour, 3), at(40*24*time.Hour, 4), at(70*24*time.Hour, 3)}
}

// With the mirror on, a sync reads the registrations with the application
// token, a day back and sixty days ahead, and keeps the exams and the
// user's registrations; a registration gone from the next read is deleted,
// an exam that moved is updated. The read is not repeated within six hours,
// is within the quarter hour once the app asked for a sync.
func TestExamsAreMirroredWhenEnabled(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	fx := h.fake.fixture
	h.examsEngine()
	fx.Exams = h.scriptedExams()
	tomorrow, far := fx.Exams[2], fx.Exams[3]
	projects := map[int64]bool{}
	for _, tm := range h.teams {
		projects[tm.Team.ProjectID] = true
	}

	r, err := h.engine.Sync(ctx, userID)
	if err != nil {
		t.Fatal(err)
	}
	// A, C, D, the exams, and the project lookups.
	if !r.ExamsCall || r.Exams != 3 || r.Calls != 4+len(projects) || len(r.Evaluations) != 2 || len(r.Slots) != 6 {
		t.Errorf("result: exams_call=%v exams=%d calls=%d (want %d) evals=%d slots=%d", r.ExamsCall, r.Exams, r.Calls, 4+len(projects), len(r.Evaluations), len(r.Slots))
	}
	want := fmt.Sprintf("UserExams(%d, %s, %s)", userID, h.now.Add(-24*time.Hour).UTC().Format(time.RFC3339), h.now.Add(60*24*time.Hour).UTC().Format(time.RFC3339))
	if callsWithPrefix(fx.Calls, "UserExams(") != 1 || !strings.Contains(strings.Join(fx.Calls, " "), want) {
		t.Errorf("intra calls: %v (want %s)", fx.Calls, want)
	}
	if got := h.registrations(); len(got) != 3 || got[0] != fx.Exams[1].ID || got[1] != tomorrow.ID || got[2] != far.ID {
		t.Errorf("registrations: %v", got)
	}
	if n := h.count(`SELECT count(*) FROM exams WHERE id = $1 AND name = 'EXAM' AND location = 'cluster3' AND campus_id = 69 AND begin_at = $2 AND end_at = $3`,
		tomorrow.ID, tomorrow.BeginAt, tomorrow.EndAt); n != 1 {
		t.Error("tomorrow's exam should be mirrored with its time, place and campus")
	}
	st := h.state()
	if st.ExamsSyncedAt == nil || !st.ExamsSyncedAt.Equal(h.now) || st.ExamsAttemptedAt == nil || st.LastSuccessAt == nil {
		t.Errorf("state: %+v", st)
	}
	if len(h.notifier.results) != 1 || !h.notifier.results[0].ExamsCall {
		t.Errorf("the notifier should run after the exams were written: %+v", h.notifier.results)
	}

	// Right away again: within six hours, no read.
	r, err = h.engine.Sync(ctx, userID)
	if err != nil {
		t.Fatal(err)
	}
	if r.ExamsCall || r.Exams != 0 || r.Calls != 2 || callsWithPrefix(fx.Calls, "UserExams(") != 1 {
		t.Errorf("second sync: exams_call=%v calls=%d intra=%v", r.ExamsCall, r.Calls, fx.Calls)
	}

	// Seven hours later: read again. The far exam's registration was
	// withdrawn, tomorrow's exam moved by an hour and lost its location.
	h.backdateExamsAttempt(7 * time.Hour)
	moved := tomorrow
	moved.BeginAt, moved.EndAt, moved.Location = tomorrow.BeginAt.Add(time.Hour), tomorrow.EndAt.Add(time.Hour), ""
	fx.Exams = []intra.Exam{fx.Exams[0], fx.Exams[1], moved, fx.Exams[4]}
	r, err = h.engine.Sync(ctx, userID)
	if err != nil {
		t.Fatal(err)
	}
	if !r.ExamsCall || r.Exams != 2 || r.Calls != 3 {
		t.Errorf("third sync: exams_call=%v exams=%d calls=%d", r.ExamsCall, r.Exams, r.Calls)
	}
	if got := h.registrations(); len(got) != 2 || got[1] != tomorrow.ID {
		t.Errorf("registrations after the withdrawal: %v", got)
	}
	if n := h.count(`SELECT count(*) FROM exams WHERE id = $1`, far.ID); n != 1 {
		t.Error("the exam row outlives the registration (the cleanup deletes it a week after it ends)")
	}
	if n := h.count(`SELECT count(*) FROM exams WHERE id = $1 AND begin_at = $2 AND location IS NULL`, tomorrow.ID, moved.BeginAt); n != 1 {
		t.Error("the moved exam should be updated in place")
	}

	// Twenty minutes later: no read in the background, but one once the app
	// asked for a sync (POST /me/sync), and not another within the quarter hour.
	h.backdateExamsAttempt(20 * time.Minute)
	if r, err := h.engine.Sync(ctx, userID); err != nil || r.ExamsCall {
		t.Errorf("twenty minutes in the background: exams_call=%v err=%v", r.ExamsCall, err)
	}
	if _, err := h.pool.Exec(ctx, `UPDATE sync_states SET last_success_at = last_success_at - interval '1 minute' WHERE user_id = $1`, int64(userID)); err != nil {
		t.Fatal(err)
	}
	if _, err := h.q.RequestSyncNow(ctx, userID); err != nil {
		t.Fatal(err)
	}
	if r, err := h.engine.Sync(ctx, userID); err != nil || !r.ExamsCall || r.Calls != 3 {
		t.Errorf("requested sync twenty minutes in: exams_call=%v calls=%d err=%v", r.ExamsCall, r.Calls, err)
	}
	if _, err := h.pool.Exec(ctx, `UPDATE sync_states SET last_success_at = last_success_at - interval '1 minute' WHERE user_id = $1`, int64(userID)); err != nil {
		t.Fatal(err)
	}
	if _, err := h.q.RequestSyncNow(ctx, userID); err != nil {
		t.Fatal(err)
	}
	h.backdateExamsAttempt(10 * time.Minute)
	if r, err := h.engine.Sync(ctx, userID); err != nil || r.ExamsCall {
		t.Errorf("requested sync ten minutes in: exams_call=%v err=%v", r.ExamsCall, err)
	}
}

// A read that fails is not the sync's failure, a 403 included and
// repeated: the intra may take the permission away at any time. A·C go
// through, the attempt is on record so the gate holds, nothing is written
// or stamped until a read succeeds, and the user's registrations stay as
// they were.
func TestFailedExamsReadIsNotTheSyncsFailure(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	fx := h.fake.fixture
	h.examsEngine()
	logs := h.captureLogs()
	h.engine.o.Exams = true
	h.engine.now = func() time.Time { return h.now }
	fx.Exams = h.scriptedExams()

	fx.FailNext("UserExams", &intra.Error{Kind: intra.KindTransient, Op: "GET /v2/users/100001/exams", Status: 502})
	r, err := h.engine.Sync(ctx, userID)
	if err != nil {
		t.Fatalf("a failed exams read must not fail the sync: %v", err)
	}
	if !r.ExamsCall || r.Exams != 0 || len(r.Evaluations) != 2 || len(r.Slots) != 6 || !r.First {
		t.Errorf("result: %+v", r)
	}
	if st := h.state(); st.ExamsSyncedAt != nil || st.ExamsAttemptedAt == nil || st.LastSuccessAt == nil || st.LastError != nil {
		t.Errorf("state after the failed read: %+v", st)
	}
	if !strings.Contains(logs.String(), "exams failed, mirror postponed") || !strings.Contains(logs.String(), "status=502") {
		t.Errorf("want a warning about the exams, got:\n%s", logs.String())
	}
	if got := h.registrations(); len(got) != 0 {
		t.Errorf("registrations after the failed read: %v", got)
	}

	// Within six hours: nothing, whatever failed.
	if r, err := h.engine.Sync(ctx, userID); err != nil || r.ExamsCall || callsWithPrefix(fx.Calls, "UserExams(") != 1 {
		t.Errorf("within six hours: exams_call=%v err=%v intra=%v", r.ExamsCall, err, fx.Calls)
	}

	// The permission is gone: 403 after 403, each one a warning and a
	// normal sync, never a paused or failed state.
	for i := 0; i < 2; i++ {
		h.backdateExamsAttempt(7 * time.Hour)
		fx.FailNext("UserExams", &intra.Error{Kind: intra.KindPermanent, Op: "GET /v2/users/100001/exams", Status: 403, Body: "Access Denied"})
		logs.Reset()
		r, err := h.engine.Sync(ctx, userID)
		if err != nil {
			t.Fatalf("403 #%d must not fail the sync: %v", i+1, err)
		}
		if !r.ExamsCall || r.Exams != 0 || r.Calls != 3 {
			t.Errorf("403 #%d: exams_call=%v exams=%d calls=%d", i+1, r.ExamsCall, r.Exams, r.Calls)
		}
		if st := h.state(); st.ExamsSyncedAt != nil || st.PausedReason != nil || st.ConsecutiveFailures != 0 || st.LastError != nil {
			t.Errorf("403 #%d: state %+v", i+1, st)
		}
		if !strings.Contains(logs.String(), "status=403") || strings.Contains(logs.String(), "sync failed") {
			t.Errorf("403 #%d: want a warning only, got:\n%s", i+1, logs.String())
		}
	}

	// Registrations already mirrored survive a failed read untouched.
	h.backdateExamsAttempt(7 * time.Hour)
	if r, err := h.engine.Sync(ctx, userID); err != nil || r.Exams != 3 {
		t.Fatalf("the good read: %+v %v", r, err)
	}
	h.backdateExamsAttempt(7 * time.Hour)
	fx.FailNext("UserExams", &intra.Error{Kind: intra.KindRateLimited, Op: "GET /v2/users/100001/exams", Status: 429})
	fx.Exams = fx.Exams[:2] // what the next good read would withdraw
	if r, err := h.engine.Sync(ctx, userID); err != nil || r.Exams != 0 {
		t.Fatalf("the rate-limited read: %+v %v", r, err)
	}
	if got := h.registrations(); len(got) != 3 {
		t.Errorf("a failed read must not withdraw registrations: %v", got)
	}
	if st := h.state(); st.ExamsSyncedAt == nil {
		t.Errorf("the good read's stamp must stay: %+v", st)
	}
}

// Off (the default), the sync never asks for the exams and leaves the gate
// alone; with the switch off the pilot logins still get the read, nobody
// else does.
func TestExamsAreOffByDefaultAndOnForPilots(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	fx := h.fake.fixture
	fx.Exams = h.scriptedExams()
	for i := 0; i < 2; i++ {
		if r, err := h.engine.Sync(ctx, userID); err != nil || r.ExamsCall || r.Exams != 0 {
			t.Errorf("sync %d: %+v %v", i, r, err)
		}
	}
	if callsWithPrefix(fx.Calls, "UserExams(") != 0 {
		t.Errorf("intra calls: %v", fx.Calls)
	}
	if st := h.state(); st.ExamsAttemptedAt != nil || st.ExamsSyncedAt != nil {
		t.Errorf("state: %+v", st)
	}

	// Not a pilot: still nothing.
	h.engine = New(h.pool, h.fake, h.cipher, Options{Notifier: h.notifier, ExamPilotLogins: map[string]bool{"someone-else": true}})
	h.engine.now = func() time.Time { return h.now }
	if r, err := h.engine.Sync(ctx, userID); err != nil || r.ExamsCall || callsWithPrefix(fx.Calls, "UserExams(") != 0 {
		t.Errorf("not a pilot: %+v %v %v", r, err, fx.Calls)
	}
	if st := h.state(); st.ExamsAttemptedAt != nil {
		t.Errorf("state: %+v", st)
	}

	// A pilot (the fixture user's login is user01, matched in lower case):
	// the read, as if the switch were on.
	h.engine = New(h.pool, h.fake, h.cipher, Options{Notifier: h.notifier, ExamPilotLogins: map[string]bool{"user01": true}})
	h.engine.now = func() time.Time { return h.now }
	r, err := h.engine.Sync(ctx, userID)
	if err != nil {
		t.Fatal(err)
	}
	if !r.ExamsCall || r.Exams != 3 || callsWithPrefix(fx.Calls, "UserExams(") != 1 {
		t.Errorf("pilot: exams_call=%v exams=%d intra=%v", r.ExamsCall, r.Exams, fx.Calls)
	}
	if st := h.state(); st.ExamsSyncedAt == nil || st.ExamsAttemptedAt == nil {
		t.Errorf("state: %+v", st)
	}
	if got := h.registrations(); len(got) != 3 {
		t.Errorf("registrations: %v", got)
	}
}

// A list cut by the page cap is mirrored as far as it goes, but judges no
// withdrawal: a registration beyond the cut must not be deleted.
func TestTruncatedExamsSkipTheVanishedPass(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	fx := h.fake.fixture
	h.examsEngine()
	fx.Exams = h.scriptedExams()
	if _, err := h.engine.Sync(ctx, userID); err != nil {
		t.Fatal(err)
	}
	if got := h.registrations(); len(got) != 3 {
		t.Fatalf("registrations: %v", got)
	}
	h.backdateExamsAttempt(7 * time.Hour)
	fx.Exams = fx.Exams[:3] // the far exam is beyond what the (cut) list shows
	fx.Truncated = true
	r, err := h.engine.Sync(ctx, userID)
	if err != nil {
		t.Fatal(err)
	}
	if !r.ExamsCall || r.Exams != 2 || !r.Truncated {
		t.Errorf("result: %+v", r)
	}
	if got := h.registrations(); len(got) != 3 {
		t.Errorf("a truncated read must not withdraw registrations: %v", got)
	}
	if st := h.state(); st.ExamsSyncedAt == nil || !st.ExamsSyncedAt.Equal(h.now) {
		t.Errorf("what was read is still a read: %+v", st)
	}
	fx.Truncated = false
	h.backdateExamsAttempt(7 * time.Hour)
	if _, err := h.engine.Sync(ctx, userID); err != nil {
		t.Fatal(err)
	}
	if got := h.registrations(); len(got) != 2 {
		t.Errorf("the complete read withdraws it: %v", got)
	}
}
