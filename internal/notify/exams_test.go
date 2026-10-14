package notify

import (
	"context"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jihoon42/slot-reminder-server/internal/dbgen"
	"github.com/jihoon42/slot-reminder-server/internal/syncer"
)

// ---------------------------------------------------------------- versions

func TestVersionAtLeast(t *testing.T) {
	for _, c := range []struct {
		v    string
		want bool
	}{
		{"1.1.0 (3)", true}, {"1.1.0", true}, {"1.1", true}, {"1.10", true}, {"1.1.1 (12)", true}, {"2", true}, {"2.0.0", true}, {"10.0", true},
		{"1.0.0 (1)", false}, {"1.0.9", false}, {"1.0", false}, {"1", false}, {"0.9.9", false}, {"", false}, {"dev", false}, {"v1.1.0", false}, {".1", false},
	} {
		if got := versionAtLeast(c.v, examNoticesMinVersion); got != c.want {
			t.Errorf("versionAtLeast(%q) = %v, want %v", c.v, got, c.want)
		}
	}
}

// The gate: at least one recent install (not invalidated, seen within
// fourteen days), and every recent one on 1.1 or later.
func TestExamNoticesEnabled(t *testing.T) {
	now := time.Date(2026, 10, 14, 12, 0, 0, 0, time.UTC)
	day := 24 * time.Hour
	device := func(version string, seenAgo time.Duration) dbgen.ListDeviceAppVersionsRow {
		d := dbgen.ListDeviceAppVersionsRow{LastSeenAt: now.Add(-seenAgo)}
		if version != "none" {
			d.AppVersion = &version
		}
		return d
	}
	invalidated := func(d dbgen.ListDeviceAppVersionsRow) dbgen.ListDeviceAppVersionsRow {
		at := now.Add(-time.Hour)
		d.InvalidatedAt = &at
		return d
	}
	type rows = []dbgen.ListDeviceAppVersionsRow
	for _, c := range []struct {
		name    string
		devices rows
		want    bool
	}{
		{"no devices", nil, false},
		{"one recent install on 1.1", rows{device("1.1.0 (3)", time.Hour)}, true},
		{"every recent install on 1.1 or later", rows{device("1.1.0 (3)", time.Hour), device("1.1.1 (12)", 13*day), device("2.0", 0)}, true},
		{"one recent install on 1.0", rows{device("1.0.0 (1)", time.Hour)}, false},
		{"mixed: a 1.0 opened two days ago next to a 1.1", rows{device("1.1.0 (3)", 0), device("1.0.0 (1)", 2*day)}, false},
		{"a 1.0 seen exactly fourteen days ago still counts", rows{device("1.1.0 (3)", 0), device("1.0.0 (1)", 14*day)}, false},
		{"a 1.0 not seen for fifteen days is ignored", rows{device("1.1.0 (3)", 0), device("1.0.0 (1)", 15*day)}, true},
		{"an invalidated 1.0 is ignored", rows{device("1.1.0 (3)", 0), invalidated(device("1.0.0 (1)", 0))}, true},
		{"no recent install: all stale", rows{device("1.1.0 (3)", 20*day)}, false},
		{"no recent install: all invalidated", rows{invalidated(device("1.1.0 (3)", 0))}, false},
		{"a recent install that never reported a version counts as older", rows{device("1.1.0 (3)", 0), device("none", 0)}, false},
		{"a recent install with an empty version counts as older", rows{device("1.1.0 (3)", 0), device("", 0)}, false},
		{"a stale install without a version is ignored", rows{device("1.1.0 (3)", 0), device("none", 30*day)}, true},
	} {
		if got := examNoticesEnabled(c.devices, now); got != c.want {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
}

// ---------------------------------------------------------------- plan

func TestParseKeyExams(t *testing.T) {
	at := time.Date(2026, 9, 16, 5, 0, 0, 0, time.UTC)
	epoch := itoa(at.Unix())
	for _, c := range []struct {
		key  string
		want keyParts
	}{
		{"exam_reminder:u212606:x20001:t" + epoch + ":l60", keyParts{At: at, ExamID: 20001, Lead: time.Hour}},
		{"exam_conflict:u212606:x20001:t" + epoch, keyParts{At: at, ExamID: 20001}},
		{"exam_slot_open:u212606:x20001:w" + epoch, keyParts{At: at, ExamID: 20001}},
		{"exam_slot_open:u212606:xnope:w" + epoch, keyParts{At: at}},
		{"eval_reminder:u212606:e9000001:t" + epoch + ":l15", keyParts{At: at, Lead: 15 * time.Minute}},
	} {
		if got := parseKey(c.key); !got.At.Equal(c.want.At) || got.ExamID != c.want.ExamID || got.Lead != c.want.Lead || got.Day != c.want.Day {
			t.Errorf("parseKey(%q) = %+v, want %+v", c.key, got, c.want)
		}
	}
}

// The exam rows: reminders on the evaluation leads, a conflict notice, the
// notice about a slot open during the exam (one per window, keyed on the
// window), and an exam line in the digest. Nothing of it without an app
// that knows the kinds.
func TestPlanExamRows(t *testing.T) {
	in := baseInput()
	exam := now.Add(26 * time.Hour) // tomorrow 12:00
	far := now.Add(10 * 24 * time.Hour)
	in.Exams = []Exam{
		{ID: 20001, Name: "EXAM", BeginAt: exam, EndAt: exam.Add(3 * time.Hour), Location: "cluster3"},
		{ID: 20002, Name: "C Piscine Exam 00", BeginAt: far, EndAt: far.Add(4 * time.Hour)}, // beyond the reminder horizon, not the slot one
	}
	in.Windows = []Window{
		{BeginAt: exam.Add(-30 * time.Minute), EndAt: exam.Add(30 * time.Minute), Chunks: 4}, // across the exam's start
		{BeginAt: exam.Add(4 * time.Hour), EndAt: exam.Add(5 * time.Hour), Chunks: 4},        // after it
		{BeginAt: far.Add(time.Hour), EndAt: far.Add(2 * time.Hour), Chunks: 4},              // during the far exam
	}
	in.Busy = []Busy{
		{Title: "운영체제", StartsAt: exam.Add(time.Hour), EndsAt: exam.Add(2 * time.Hour)},
		{Title: "휴가", StartsAt: exam.Add(-12 * time.Hour), EndsAt: exam.Add(12 * time.Hour), AllDay: true},
	}

	// Without a 1.1 device: no exam row at all, the rest as usual.
	out := Plan(in)
	for _, c := range out.Candidates {
		if strings.HasPrefix(string(c.Kind), "exam_") {
			t.Errorf("exam row planned without ExamNotices: %s", c.DedupeKey)
		}
	}
	if !reflect.DeepEqual(out.Exams, in.Exams) || !reflect.DeepEqual(out.Windows, in.Windows) {
		t.Errorf("the plan should hand back what it saw: %+v %+v", out.Exams, out.Windows)
	}

	in.ExamNotices = true
	out = Plan(in)
	want := []string{
		"slot_reminder:u212606:t" + itoa(exam.Add(-30*time.Minute).Unix()) + ":l30",
		"slot_reminder:u212606:t" + itoa(exam.Add(4*time.Hour).Unix()) + ":l30",
		"exam_reminder:u212606:x20001:t" + itoa(exam.Unix()) + ":l1440",
		"exam_reminder:u212606:x20001:t" + itoa(exam.Unix()) + ":l60",
		"exam_reminder:u212606:x20001:t" + itoa(exam.Unix()) + ":l15",
		"exam_conflict:u212606:x20001:t" + itoa(exam.Unix()),
		"exam_slot_open:u212606:x20001:w" + itoa(exam.Add(-30*time.Minute).Unix()),
		"exam_slot_open:u212606:x20002:w" + itoa(far.Add(time.Hour).Unix()),
	}
	if got := keys(out); !reflect.DeepEqual(got, want) {
		t.Fatalf("keys:\n got %v\nwant %v", got, want)
	}
	rem := find(t, out, KindExamReminder)
	if !rem[0].ScheduledFor.Equal(exam.Add(-24*time.Hour)) || rem[0].Title != "하루 뒤 시험" || rem[0].Body != "내일 12:00 · EXAM · cluster3" ||
		rem[0].Data["exam_id"] != int64(20001) || rem[0].EvaluationID != nil {
		t.Errorf("day-ahead reminder: %+v", rem[0])
	}
	if rem[2].Title != "15분 뒤 시험" || !rem[2].ScheduledFor.Equal(exam.Add(-15*time.Minute)) {
		t.Errorf("15-minute reminder: %+v", rem[2])
	}
	conflict := find(t, out, KindExamConflict)[0]
	if conflict.Title != "일정 겹침" || conflict.Body != "내일 12:00 EXAM 시험이 다른 일정과 겹칩니다: 운영체제" || !conflict.ScheduledFor.Equal(now) {
		t.Errorf("conflict (the all-day event never is one): %+v", conflict)
	}
	open := find(t, out, KindExamSlotOpen)
	if open[0].Title != "시험 시간에 열린 슬롯" ||
		open[0].Body != "내일 12:00 EXAM 시험 시간에 열어 둔 슬롯이 있습니다(11:30부터 1시간). 예약되면 평가를 취소해야 하니 지금 닫아 주세요." ||
		!open[0].ScheduledFor.Equal(now) || open[0].Data["exam_id"] != int64(20001) ||
		open[0].Data["window_begin"] != exam.Add(-30*time.Minute).UTC().Format(time.RFC3339) || open[0].Data["window_end"] != exam.Add(30*time.Minute).UTC().Format(time.RFC3339) {
		t.Errorf("slot open: %+v", open[0])
	}
	if open[1].Data["exam_id"] != int64(20002) {
		t.Errorf("the far exam's open slot is noticed too: %+v", open[1])
	}

	// In English, and with the conflict toggle off, and a place the intra
	// did not name.
	in.Locale, in.Settings.NotifyConflict = "en", false
	in.Exams[0].Location = ""
	out = Plan(in)
	if n := len(find(t, out, KindExamConflict)); n != 0 {
		t.Errorf("conflict rows with the toggle off: %d", n)
	}
	rem = find(t, out, KindExamReminder)
	if rem[0].Title != "Exam in 1 day" || rem[0].Body != "tomorrow 12:00 PM · EXAM · location to be announced" {
		t.Errorf("english reminder: %+v", rem[0])
	}
	open = find(t, out, KindExamSlotOpen)
	if open[0].Title != "Open slot during your exam" || open[0].Body != "You have a slot open during EXAM at tomorrow 12:00 PM (1 h from 11:30 AM). Close it now, or you will have to cancel the evaluation." {
		t.Errorf("english slot open: %+v", open[0])
	}

	// An exam already running still gets the slot notice for the windows
	// left over it (the window's own reminder is past its lead by now);
	// one that is over, nothing.
	in.Locale = "ko"
	running := now.Add(-time.Hour)
	in.Exams = []Exam{{ID: 20003, Name: "EXAM", BeginAt: running, EndAt: running.Add(3 * time.Hour)}}
	in.Windows = []Window{{BeginAt: now.Add(30 * time.Minute), EndAt: now.Add(90 * time.Minute), Chunks: 4}}
	out = Plan(in)
	if got := keys(out); !reflect.DeepEqual(got, []string{"exam_slot_open:u212606:x20003:w" + itoa(now.Add(30*time.Minute).Unix())}) {
		t.Errorf("running exam: %v", got)
	}
	in.Exams[0].BeginAt, in.Exams[0].EndAt = now.Add(-4*time.Hour), now.Add(-time.Hour)
	in.Windows = nil
	if out := Plan(in); len(out.Candidates) != 0 {
		t.Errorf("an exam that is over plans nothing: %v", keys(out))
	}
}

// The digest lists the day's exams next to the evaluations and windows.
func TestDigestListsExams(t *testing.T) {
	in := baseInput()
	in.Settings.DailyDigestMinute = minute(11 * 60) // 11:00, an hour from now
	exam := now.Add(4 * time.Hour)
	in.Exams = []Exam{{ID: 20001, Name: "EXAM", BeginAt: exam, EndAt: exam.Add(3 * time.Hour)}}
	out := Plan(in)
	d := find(t, out, KindDailyDigest)
	if len(d) != 1 || d[0].Body != "평가 0건 · 열린 슬롯 0개\n14:00 EXAM (시험)" {
		t.Errorf("digest: %+v", d)
	}
	// Whatever the app version: the digest kind is known to every app.
	if in.ExamNotices {
		t.Fatal("the test means to run without exam notices")
	}
}

// ---------------------------------------------------------------- cancellation

func TestVanishedExamRows(t *testing.T) {
	b := time.Date(2026, 9, 16, 5, 0, 0, 0, time.UTC)
	w := b.Add(-30 * time.Minute)
	exams := []Exam{{ID: 1, BeginAt: b, EndAt: b.Add(3 * time.Hour)}}
	windows := []Window{{BeginAt: w, EndAt: w.Add(time.Hour)}, {BeginAt: b.Add(5 * time.Hour), EndAt: b.Add(6 * time.Hour)}}
	rows := []dbgen.ListPendingExamNotificationsRow{
		{ID: 1, Kind: "exam_reminder", DedupeKey: "exam_reminder:u1:x1:t" + itoa(b.Unix()) + ":l60"},
		{ID: 2, Kind: "exam_conflict", DedupeKey: "exam_conflict:u1:x1:t" + itoa(b.Unix())},
		{ID: 3, Kind: "exam_slot_open", DedupeKey: "exam_slot_open:u1:x1:w" + itoa(w.Unix())},
		{ID: 4, Kind: "exam_reminder", DedupeKey: "exam_reminder:u1:x2:t" + itoa(b.Unix()) + ":l60"},                // exam 2: not registered
		{ID: 5, Kind: "exam_reminder", DedupeKey: "exam_reminder:u1:x1:t" + itoa(b.Add(time.Hour).Unix()) + ":l60"}, // the exam's old time
		{ID: 6, Kind: "exam_slot_open", DedupeKey: "exam_slot_open:u1:x1:w" + itoa(b.Add(5*time.Hour).Unix())},      // a window after the exam
		{ID: 7, Kind: "exam_slot_open", DedupeKey: "exam_slot_open:u1:x1:broken"},                                   // cannot be judged
	}
	cases := []struct {
		name    string
		exams   []Exam
		windows []Window
		want    []int64
	}{
		{"all there", exams, windows, []int64{4, 5, 6}},
		{"the window closed", exams, windows[1:], []int64{3, 4, 5, 6}},
		{"the window begins later now", exams, []Window{{BeginAt: w.Add(15 * time.Minute), EndAt: w.Add(time.Hour)}}, []int64{3, 4, 5, 6}},
		{"the exam moved past the window", []Exam{{ID: 1, BeginAt: b.Add(time.Hour), EndAt: b.Add(4 * time.Hour)}}, windows, []int64{1, 2, 3, 4, 6}},
		{"the exam moved, the window still over it", []Exam{{ID: 1, BeginAt: b.Add(15 * time.Minute), EndAt: b.Add(3 * time.Hour)}}, windows, []int64{1, 2, 4, 5, 6}},
		{"the registration withdrawn", nil, windows, []int64{1, 2, 3, 4, 5, 6, 7}},
		{"another zone", []Exam{{ID: 1, BeginAt: b.In(seoul), EndAt: b.Add(3 * time.Hour)}}, []Window{{BeginAt: w.In(seoul), EndAt: w.Add(time.Hour)}}, []int64{4, 5, 6}},
	}
	for _, c := range cases {
		if got := vanishedExamRows(rows, c.exams, c.windows); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
}

// ---------------------------------------------------------------- hook

// The hook plans the exam rows from the registrations for an account whose
// recent installs all run 1.1, cancels them when the registration is
// withdrawn, the exam moves or the slot over it is closed, and never plans
// them while a 1.0 install was opened within fourteen days.
func TestHookPlansAndCancelsExamRows(t *testing.T) {
	h := newHookHarness(t)
	ctx := context.Background()
	exec := func(stmt string, args ...any) {
		t.Helper()
		if _, err := h.pool.Exec(ctx, stmt, args...); err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}
	// An exam tomorrow at the window's time, three hours long: the window
	// (two hours from then) is open over it, the dentist (an hour in) and
	// the all-day class overlap it.
	exam := h.eval.Add(24 * time.Hour)
	exec(`INSERT INTO exams (id, name, begin_at, end_at, location, campus_id) VALUES (20001, 'EXAM', $1, $2, 'cluster3', 69)`, exam, exam.Add(3*time.Hour))
	exec(`INSERT INTO exam_registrations (user_id, exam_id) VALUES (100001, 20001)`)
	exec(`INSERT INTO devices (user_id, install_id, platform, app_version, last_seen_at) VALUES (100001, '11111111-2222-4333-8444-555555555555', 'ios', '1.0.0 (1)', $1)`, h.now)
	noExamRows := func(when string) {
		t.Helper()
		for k := range h.rows() {
			if strings.HasPrefix(k, "exam_") {
				t.Errorf("exam row %s: %s", when, k)
			}
		}
	}

	// A 1.0 install only: nothing about exams.
	h.afterSync()
	noExamRows("for a 1.0 account")

	// A 1.1 install next to it, the 1.0 one opened two days ago: still
	// nothing, or the 1.0 history screen would break.
	exec(`INSERT INTO devices (user_id, install_id, platform, app_version, last_seen_at) VALUES (100001, '22222222-2222-4333-8444-555555555555', 'ios', '1.1.0 (3)', $1)`, h.now)
	exec(`UPDATE devices SET last_seen_at = $1 WHERE app_version = '1.0.0 (1)'`, h.now.Add(-2*24*time.Hour))
	h.afterSync()
	noExamRows("next to a 1.0 install opened two days ago")

	// The 1.0 install was last opened fifteen days ago: the rows come.
	exec(`UPDATE devices SET last_seen_at = $1 WHERE app_version = '1.0.0 (1)'`, h.now.Add(-15*24*time.Hour))
	h.afterSync()
	got := h.rows()
	reminder := "exam_reminder:u100001:x20001:t" + itoa(exam.Unix()) + ":l1440"
	conflict := "exam_conflict:u100001:x20001:t" + itoa(exam.Unix())
	open := "exam_slot_open:u100001:x20001:w" + itoa(exam.Unix())
	for _, k := range []string{reminder, "exam_reminder:u100001:x20001:t" + itoa(exam.Unix()) + ":l60", conflict, open} {
		if got[k] != "pending" {
			t.Errorf("missing or not pending: %s (%q): %v", k, got[k], got)
		}
	}
	var body string
	if err := h.pool.QueryRow(ctx, `SELECT body FROM notifications WHERE dedupe_key = $1`, conflict).Scan(&body); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(body, "EXAM") || !strings.Contains(body, "운영체제") || !strings.Contains(body, "치과") {
		t.Errorf("conflict body: %q", body)
	}
	if err := h.pool.QueryRow(ctx, `SELECT body FROM notifications WHERE dedupe_key = $1`, open).Scan(&body); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(body, "EXAM") || !strings.Contains(body, "2시간") {
		t.Errorf("slot open body: %q", body)
	}

	// The slot over the exam is closed: its notice goes, the rest stays.
	exec(`UPDATE slots SET deleted_at = now() WHERE user_id = 100001`)
	h.afterSync()
	if got := h.rows(); got[open] != "cancelled" || got[reminder] != "pending" || got[conflict] != "pending" {
		t.Errorf("after closing the slot: %v", got)
	}
	// Opened again: revived.
	exec(`UPDATE slots SET deleted_at = NULL WHERE user_id = 100001`)
	h.afterSync()
	if got := h.rows(); got[open] != "pending" {
		t.Errorf("after reopening: %v", got)
	}

	// The exam moves by an hour: the rows keyed on the old time go, new
	// ones come under the new time; the slot notice stays (same window,
	// still over the exam).
	exec(`UPDATE exams SET begin_at = begin_at + interval '1 hour', end_at = end_at + interval '1 hour' WHERE id = 20001`)
	h.afterSync()
	got = h.rows()
	moved := exam.Add(time.Hour)
	if got[reminder] != "cancelled" || got[conflict] != "cancelled" || got[open] != "pending" {
		t.Errorf("after the move: %v", got)
	}
	if got["exam_reminder:u100001:x20001:t"+itoa(moved.Unix())+":l1440"] != "pending" || got["exam_conflict:u100001:x20001:t"+itoa(moved.Unix())] != "pending" {
		t.Errorf("rows under the new time: %v", got)
	}

	// The registration is withdrawn (the sync deleted it): everything about
	// the exam goes, the evaluation's and the window's own rows stay.
	exec(`DELETE FROM exam_registrations WHERE user_id = 100001`)
	h.afterSync()
	got = h.rows()
	for k, status := range got {
		if strings.HasPrefix(k, "exam_") && status != "cancelled" {
			t.Errorf("exam row after the withdrawal: %s %s", k, status)
		}
	}
	if got["slot_reminder:u100001:t"+itoa(exam.Unix())+":l30"] != "pending" || got["eval_reminder:u100001:e9000001:t"+itoa(h.eval.Unix())+":l15"] != "pending" {
		t.Errorf("other rows touched: %v", got)
	}
}

// The review account gets no exam rows whatever its installs unless the
// hook was built with WithDemoExamNotices; then the device rule applies
// to it like to every account.
func TestHookKeepsExamRowsOffTheDemoAccount(t *testing.T) {
	h := newHookHarness(t)
	ctx := context.Background()
	exec := func(stmt string, args ...any) {
		t.Helper()
		if _, err := h.pool.Exec(ctx, stmt, args...); err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}
	exec(`INSERT INTO intra_users (id, login) VALUES (-1, 'demo')`)
	exec(`INSERT INTO users (id, is_demo, timezone, locale) VALUES (-1, true, 'Asia/Seoul', 'ko')`)
	exec(`INSERT INTO notification_settings (user_id) VALUES (-1)`)
	exam := h.eval.Add(24 * time.Hour)
	exec(`INSERT INTO exams (id, name, begin_at, end_at, location) VALUES (20001, 'EXAM', $1, $2, 'cluster3')`, exam, exam.Add(3*time.Hour))
	exec(`INSERT INTO exam_registrations (user_id, exam_id) VALUES (-1, 20001)`)
	exec(`INSERT INTO devices (user_id, install_id, platform, app_version, last_seen_at) VALUES (-1, '11111111-2222-4333-8444-555555555555', 'ios', '1.1.0 (3)', $1)`, h.now)
	demoSync := func() {
		t.Helper()
		if err := h.hook.AfterSync(ctx, h.q, &syncer.Result{UserID: -1}); err != nil {
			t.Fatalf("AfterSync: %v", err)
		}
	}
	examRows := func() []string {
		var keys []string
		for k, status := range h.rows() {
			if strings.HasPrefix(k, "exam_") && status == "pending" {
				keys = append(keys, k)
			}
		}
		return keys
	}

	// Off (the default): a 1.1 install only, still nothing.
	demoSync()
	if keys := examRows(); len(keys) != 0 {
		t.Errorf("exam rows for the demo account without the switch: %v", keys)
	}

	// On: the device rule. A reviewer's 1.0 install opened today holds
	// the rows back; once it has not been opened for fifteen days they come.
	h.hook = NewHook(nil, WithDemoExamNotices(true))
	h.hook.now = func() time.Time { return h.now }
	exec(`INSERT INTO devices (user_id, install_id, platform, app_version, last_seen_at) VALUES (-1, '22222222-2222-4333-8444-555555555555', 'ios', '1.0.0 (5)', $1)`, h.now)
	demoSync()
	if keys := examRows(); len(keys) != 0 {
		t.Errorf("exam rows next to a reviewer's 1.0 install: %v", keys)
	}
	exec(`UPDATE devices SET last_seen_at = $1 WHERE app_version = '1.0.0 (5)'`, h.now.Add(-15*24*time.Hour))
	demoSync()
	if keys := examRows(); len(keys) == 0 {
		t.Error("no exam rows for the demo account with the switch on and only a 1.1 install recent")
	}
}

// ---------------------------------------------------------------- dispatch

// At send time the exam rows are rendered again from the mirror, or
// cancelled when their subject is gone.
func TestDispatchRefreshesExamRows(t *testing.T) {
	h := newDispatchHarness(t)
	ctx := context.Background()
	now := time.Now().Truncate(time.Minute)
	h.d.now = func() time.Time { return now }
	exam := now.Add(2 * time.Hour)
	w := exam.Add(-30 * time.Minute)
	h.exec(`INSERT INTO exams (id, name, begin_at, end_at, location) VALUES (20001, 'EXAM', $1, $2, 'cluster3'), (20002, 'EXAM', $1, $2, NULL)`, exam, exam.Add(3*time.Hour))
	h.exec(`INSERT INTO exam_registrations (user_id, exam_id) VALUES (100001, 20001)`)
	h.window(100001, 7000001, w, 4)
	h.exec(`INSERT INTO personal_events (user_id, title, starts_at, ends_at) VALUES (100001, '치과', $1, $2)`, exam, exam.Add(time.Hour))
	h.device(100001, "11111111-2222-4333-8444-555555555555", "ios", "ok", ptr("sandbox"))

	stale := "stale text"
	reminder := h.row(100001, KindExamReminder, "exam_reminder:u100001:x20001:t"+itoa(exam.Unix())+":l60", nil, stale, stale, `{"exam_id":20001}`)
	conflict := h.row(100001, KindExamConflict, "exam_conflict:u100001:x20001:t"+itoa(exam.Unix()), nil, stale, stale, `{"exam_id":20001}`)
	open := h.row(100001, KindExamSlotOpen, "exam_slot_open:u100001:x20001:w"+itoa(w.Unix()), nil, stale, stale, `{"exam_id":20001}`)
	movedKey := h.row(100001, KindExamReminder, "exam_reminder:u100001:x20001:t"+itoa(exam.Add(time.Hour).Unix())+":l60", nil, stale, stale, `{"exam_id":20001}`)
	unregistered := h.row(100001, KindExamReminder, "exam_reminder:u100001:x20002:t"+itoa(exam.Unix())+":l60", nil, stale, stale, `{"exam_id":20002}`)
	closedWindow := h.row(100001, KindExamSlotOpen, "exam_slot_open:u100001:x20001:w"+itoa(exam.Add(5*time.Hour).Unix()), nil, stale, stale, `{"exam_id":20001}`)
	if _, err := h.d.Once(ctx); err != nil {
		t.Fatal(err)
	}
	status := func(id int64) (string, string, string) {
		t.Helper()
		var s, title, body string
		if err := h.pool.QueryRow(ctx, `SELECT status, title, body FROM notifications WHERE id = $1`, id).Scan(&s, &title, &body); err != nil {
			t.Fatal(err)
		}
		return s, title, body
	}
	if s, title, body := status(reminder); s != "sent" || title != "1시간 뒤 시험" || body != "오늘 "+exam.In(seoul).Format("15:04")+" · EXAM · cluster3" {
		t.Errorf("reminder: %s %q %q", s, title, body)
	}
	if s, _, body := status(conflict); s != "sent" || !strings.HasSuffix(body, ": 치과") {
		t.Errorf("conflict: %s %q", s, body)
	}
	if s, title, body := status(open); s != "sent" || title != "시험 시간에 열린 슬롯" || !strings.Contains(body, w.In(seoul).Format("15:04")+"부터 1시간") {
		t.Errorf("slot open: %s %q %q", s, title, body)
	}
	for id, name := range map[int64]string{movedKey: "the exam's old time", unregistered: "a withdrawn registration", closedWindow: "a window not open over the exam"} {
		if s, _, _ := status(id); s != "cancelled" {
			t.Errorf("%s: %s, want cancelled", name, s)
		}
	}
	if n := len(h.apns.calls); n != 3 {
		t.Errorf("pushes: %d, want the three live rows", n)
	}

	// Over: cancelled rather than sent.
	late := h.row(100001, KindExamReminder, "exam_reminder:u100001:x20001:t"+itoa(exam.Unix())+":l15", nil, stale, stale, `{"exam_id":20001}`)
	h.d.now = func() time.Time { return exam.Add(4 * time.Hour) }
	if _, err := h.d.Once(ctx); err != nil {
		t.Fatal(err)
	}
	if s, _, _ := status(late); s != "cancelled" {
		t.Errorf("an exam that is over: %s", s)
	}
}
