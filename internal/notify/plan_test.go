package notify

import (
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"
)

var seoul = func() *time.Location {
	loc, err := time.LoadLocation("Asia/Seoul")
	if err != nil {
		panic(err)
	}
	return loc
}()

// Tuesday 2026-09-15 10:00 KST.
var now = time.Date(2026, 9, 15, 10, 0, 0, 0, seoul)

func defaultSettings() Settings {
	return Settings{
		EvalReminderLeads:   []time.Duration{24 * time.Hour, time.Hour, 15 * time.Minute},
		SlotReminderLeads:   []time.Duration{30 * time.Minute},
		NotifyEvalCreated:   true,
		NotifyEvalCancelled: true,
		NotifyConflict:      true,
	}
}

func baseInput() Input {
	return Input{UserID: 212606, Now: now, Location: seoul, Locale: "ko", Settings: defaultSettings()}
}

func minute(m int) *int { return &m }

func find(t *testing.T, out Output, kind Kind) []Candidate {
	t.Helper()
	var cs []Candidate
	for _, c := range out.Candidates {
		if c.Kind == kind {
			cs = append(cs, c)
		}
	}
	return cs
}

func keys(out Output) []string {
	var ks []string
	for _, c := range out.Candidates {
		ks = append(ks, c.DedupeKey)
	}
	return ks
}

func TestCreatedEventRendersByRole(t *testing.T) {
	begin := now.Add(3 * time.Hour) // today 13:00
	in := baseInput()
	in.Evaluations = []Evaluation{
		{ID: 9000001, Role: RoleCorrector, BeginAt: begin, EndAt: begin.Add(30 * time.Minute), Project: "get_next_line", Correcteds: []string{"user05", "user06"}},
		{ID: 9000002, Role: RoleCorrected, BeginAt: begin, EndAt: begin.Add(30 * time.Minute), Project: "Philosophers"},
	}
	in.Events = []Event{
		{Kind: EventEvaluationCreated, EvaluationID: 9000001, Role: RoleCorrector, BeginAt: begin},
		{Kind: EventEvaluationCreated, EvaluationID: 9000002, Role: RoleCorrected, BeginAt: begin},
	}
	out := Plan(in)
	cs := find(t, out, KindEvalCreated)
	if len(cs) != 2 {
		t.Fatalf("created candidates: %d (%v)", len(cs), keys(out))
	}
	if cs[0].DedupeKey != "eval_created:u212606:e9000001" || cs[0].Title != "평가 예약됨" ||
		cs[0].Body != "오늘 13:00 · get_next_line — user05, user06 팀을 평가합니다" {
		t.Errorf("corrector text: %+v", cs[0])
	}
	if cs[1].Title != "평가 잡힘" || cs[1].Body != "오늘 13:00 · Philosophers — 평가자 미공개" {
		t.Errorf("corrected text with hidden corrector: %+v", cs[1])
	}
	if !cs[0].ScheduledFor.Equal(now) || *cs[0].EvaluationID != 9000001 || cs[0].Data["evaluation_id"] != int64(9000001) {
		t.Errorf("scheduling/data: %+v", cs[0])
	}
	if len(out.CancelEvaluations) != 0 {
		t.Errorf("created must not cancel anything: %v", out.CancelEvaluations)
	}
}

func TestCreatedEventInEnglishFallsBackToGenericProject(t *testing.T) {
	in := baseInput()
	in.Locale = "en"
	begin := now.Add(26 * time.Hour) // tomorrow 12:00
	in.Events = []Event{{Kind: EventEvaluationCreated, EvaluationID: 42, Role: RoleCorrected, BeginAt: begin}}
	// The evaluation is not in the list at all (project unknown, corrector unknown).
	out := Plan(in)
	cs := find(t, out, KindEvalCreated)
	if len(cs) != 1 || cs[0].Title != "Evaluation scheduled" || cs[0].Body != "tomorrow 12:00 PM · evaluation — evaluator: hidden" {
		t.Errorf("got %+v", cs)
	}
}

func TestCancelledAndRescheduledEvents(t *testing.T) {
	old := now.Add(5 * time.Hour)
	moved := now.Add(30 * time.Hour)
	in := baseInput()
	in.Settings.QuietHours = &QuietHours{Start: 0, End: 1439} // nearly always quiet: must not defer these
	in.Evaluations = []Evaluation{
		{ID: 1, Role: RoleCorrected, BeginAt: old, EndAt: old.Add(time.Hour), Project: "minishell", Cancelled: true},
		{ID: 2, Role: RoleCorrector, BeginAt: moved, EndAt: moved.Add(time.Hour), Project: "cub3d", Correcteds: []string{"user09"}},
	}
	in.Events = []Event{
		{Kind: EventEvaluationCancelled, EvaluationID: 1, Role: RoleCorrected, BeginAt: old},
		{Kind: EventEvaluationRescheduled, EvaluationID: 2, Role: RoleCorrector, BeginAt: moved, PreviousBeginAt: old},
	}
	out := Plan(in)
	if !reflect.DeepEqual(out.CancelEvaluations, []int64{1, 2}) {
		t.Errorf("cancel list: %v", out.CancelEvaluations)
	}
	c := find(t, out, KindEvalCancelled)
	if len(c) != 1 || c[0].DedupeKey != "eval_cancelled:u212606:e1:t"+itoa(old.Unix()) ||
		c[0].Body != "오늘 15:00 · minishell 평가가 취소됐습니다" || !c[0].ScheduledFor.Equal(now) {
		t.Errorf("cancelled: %+v", c)
	}
	r := find(t, out, KindEvalRescheduled)
	if len(r) != 1 || r[0].DedupeKey != "eval_rescheduled:u212606:e2:t"+itoa(moved.Unix()) ||
		r[0].Body != "cub3d 평가 시간이 바뀌었습니다: 오늘 15:00 → 내일 16:00" || !r[0].ScheduledFor.Equal(now) {
		t.Errorf("rescheduled: %+v", r)
	}
	// The moved evaluation is upcoming: its reminders are planned with the new time.
	rem := find(t, out, KindEvalReminder)
	for _, x := range rem {
		if !strings.Contains(x.DedupeKey, ":t"+itoa(moved.Unix())+":") {
			t.Errorf("reminder keyed on the old time: %s", x.DedupeKey)
		}
	}
	if len(rem) != 3 {
		t.Errorf("reminders for the moved evaluation: %d (%v)", len(rem), keys(out))
	}
}

func TestTogglesSilenceEventsButStillCancelReminders(t *testing.T) {
	in := baseInput()
	in.Settings.NotifyEvalCreated, in.Settings.NotifyEvalCancelled, in.Settings.NotifyConflict = false, false, false
	begin := now.Add(2 * time.Hour)
	in.Evaluations = []Evaluation{{ID: 7, Role: RoleCorrected, BeginAt: begin, EndAt: begin.Add(time.Hour)}}
	in.Busy = []Busy{{Title: "운영체제", StartsAt: begin, EndsAt: begin.Add(time.Hour)}}
	in.Events = []Event{
		{Kind: EventEvaluationCreated, EvaluationID: 7, Role: RoleCorrected, BeginAt: begin},
		{Kind: EventEvaluationCancelled, EvaluationID: 8, Role: RoleCorrected, BeginAt: begin},
		{Kind: EventEvaluationRescheduled, EvaluationID: 9, Role: RoleCorrected, BeginAt: begin, PreviousBeginAt: now},
	}
	out := Plan(in)
	for _, k := range []Kind{KindEvalCreated, KindEvalCancelled, KindEvalRescheduled, KindConflict} {
		if n := len(find(t, out, k)); n != 0 {
			t.Errorf("%s: %d candidates with the toggle off", k, n)
		}
	}
	if !reflect.DeepEqual(out.CancelEvaluations, []int64{8, 9}) {
		t.Errorf("cancel list: %v", out.CancelEvaluations)
	}
	// Reminders are governed by the lead list, not the toggles.
	if n := len(find(t, out, KindEvalReminder)); n != 2 { // 60 and 15 minutes; the 24 h lead is already past
		t.Errorf("reminders: %d", n)
	}
}

func TestRemindersFollowLeadsAndHorizon(t *testing.T) {
	in := baseInput()
	soon := now.Add(2 * time.Hour)
	far := now.Add(3 * 24 * time.Hour)
	tooFar := now.Add(8 * 24 * time.Hour)
	past := now.Add(-time.Hour)
	in.Evaluations = []Evaluation{
		{ID: 1, Role: RoleCorrector, BeginAt: soon, EndAt: soon.Add(time.Hour), Project: "A", Correcteds: []string{"x"}},
		{ID: 2, Role: RoleCorrected, BeginAt: far, EndAt: far.Add(time.Hour), Project: "B", Corrector: "y"},
		{ID: 3, Role: RoleCorrected, BeginAt: tooFar, EndAt: tooFar.Add(time.Hour), Project: "C"},
		{ID: 4, Role: RoleCorrected, BeginAt: past, EndAt: past.Add(time.Hour), Project: "D"},
		{ID: 5, Role: RoleCorrected, BeginAt: far, EndAt: far.Add(time.Hour), Project: "E", Cancelled: true},
	}
	out := Plan(in)
	got := keys(out)
	want := []string{
		"eval_reminder:u212606:e1:t" + itoa(soon.Unix()) + ":l60",
		"eval_reminder:u212606:e1:t" + itoa(soon.Unix()) + ":l15",
		"eval_reminder:u212606:e2:t" + itoa(far.Unix()) + ":l1440",
		"eval_reminder:u212606:e2:t" + itoa(far.Unix()) + ":l60",
		"eval_reminder:u212606:e2:t" + itoa(far.Unix()) + ":l15",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("keys:\n got %v\nwant %v", got, want)
	}
	c := out.Candidates[0]
	if !c.ScheduledFor.Equal(soon.Add(-time.Hour)) || c.Title != "1시간 뒤 평가" || c.Body != "오늘 12:00 · A — x 팀을 평가합니다" {
		t.Errorf("first reminder: %+v", c)
	}
	c = out.Candidates[2]
	if !c.ScheduledFor.Equal(far.Add(-24*time.Hour)) || c.Title != "하루 뒤 평가" || c.Body != "금요일 10:00 · B — 평가자 y" {
		t.Errorf("day-ahead reminder: %+v", c)
	}
}

func TestSlotReminders(t *testing.T) {
	in := baseInput()
	in.Locale = "en"
	w1 := now.Add(5 * time.Hour)
	w2 := now.Add(3 * 24 * time.Hour) // beyond 48 h
	w3 := now.Add(10 * time.Minute)   // lead already passed
	in.Windows = []Window{
		{BeginAt: w1, EndAt: w1.Add(2 * time.Hour), Chunks: 8},
		{BeginAt: w2, EndAt: w2.Add(time.Hour), Chunks: 4},
		{BeginAt: w3, EndAt: w3.Add(time.Hour), Chunks: 4},
	}
	out := Plan(in)
	cs := find(t, out, KindSlotReminder)
	if len(cs) != 1 {
		t.Fatalf("slot reminders: %v", keys(out))
	}
	c := cs[0]
	if c.DedupeKey != "slot_reminder:u212606:t"+itoa(w1.Unix())+":l30" || !c.ScheduledFor.Equal(w1.Add(-30*time.Minute)) ||
		c.Title != "Your open slot starts in 30 min" || c.Body != "You have a slot open for 2 h from today 3:00 PM. If you can't be at the cluster, close it now." ||
		c.EvaluationID != nil || c.Data["window_begin"] != w1.UTC().Format(time.RFC3339) {
		t.Errorf("slot reminder: %+v", c)
	}
}

func TestConflicts(t *testing.T) {
	in := baseInput()
	eval := now.Add(4 * time.Hour) // 14:00–15:00
	in.Evaluations = []Evaluation{{ID: 1, Role: RoleCorrected, BeginAt: eval, EndAt: eval.Add(time.Hour), Project: "cub3d", Corrector: "z"}}
	w := now.Add(26 * time.Hour) // tomorrow 12:00–14:00
	in.Windows = []Window{{BeginAt: w, EndAt: w.Add(2 * time.Hour), Chunks: 8}}
	in.Busy = []Busy{
		{Title: "운영체제", StartsAt: eval.Add(-30 * time.Minute), EndsAt: eval.Add(30 * time.Minute)}, // overlaps the evaluation
		{Title: "알고리즘", StartsAt: eval.Add(time.Hour), EndsAt: eval.Add(2 * time.Hour)},            // touches its end: no overlap
		{Title: "치과", StartsAt: w.Add(time.Hour), EndsAt: w.Add(3 * time.Hour)},                    // overlaps the window
		{Title: "운영체제", StartsAt: eval.Add(45 * time.Minute), EndsAt: eval.Add(50 * time.Minute)},  // same title twice: listed once
	}
	out := Plan(in)
	cs := find(t, out, KindConflict)
	if len(cs) != 2 {
		t.Fatalf("conflicts: %v", keys(out))
	}
	if cs[0].DedupeKey != "conflict:u212606:e1:t"+itoa(eval.Unix()) || cs[0].Body != "오늘 14:00 cub3d 평가가 다른 일정과 겹칩니다: 운영체제" {
		t.Errorf("evaluation conflict: %+v", cs[0])
	}
	if cs[1].DedupeKey != "conflict:u212606:w"+itoa(w.Unix()) || cs[1].Body != "내일 12:00에 열어 둔 슬롯이 다른 일정과 겹칩니다: 치과" {
		t.Errorf("window conflict: %+v", cs[1])
	}
	in.Settings.NotifyConflict = false
	if n := len(find(t, Plan(in), KindConflict)); n != 0 {
		t.Errorf("toggle off: %d conflicts", n)
	}
}

func TestConflictsLeaveOutAllDayEvents(t *testing.T) {
	eval := now.Add(4 * time.Hour) // today 14:00–15:00
	w := now.Add(26 * time.Hour)   // tomorrow 12:00–14:00
	// Local midnight n days from today: the bounds of an all-day event.
	day := func(n int) time.Time { return time.Date(2026, 9, 15+n, 0, 0, 0, 0, seoul) }
	const evalBody, windowBody = "오늘 14:00 cub3d 평가가 다른 일정과 겹칩니다: ", "내일 12:00에 열어 둔 슬롯이 다른 일정과 겹칩니다: "
	cases := []struct {
		name string
		busy []Busy
		want []string // conflict notice bodies
	}{
		{"all-day today and tomorrow", []Busy{
			{Title: "휴가", StartsAt: day(0), EndsAt: day(1), AllDay: true},
			{Title: "워크숍", StartsAt: day(1), EndsAt: day(2), AllDay: true},
		}, nil},
		{"all-day over several days", []Busy{{Title: "추석 연휴", StartsAt: day(-1), EndsAt: day(3), AllDay: true}}, nil},
		{"the same days as timed events", []Busy{
			{Title: "휴가", StartsAt: day(0), EndsAt: day(1)},
			{Title: "워크숍", StartsAt: day(1), EndsAt: day(2)},
		}, []string{evalBody + "휴가", windowBody + "워크숍"}},
		{"several days as a timed event", []Busy{{Title: "추석 연휴", StartsAt: day(-1), EndsAt: day(3)}},
			[]string{evalBody + "추석 연휴", windowBody + "추석 연휴"}},
		{"next to a class, only the class is named", []Busy{
			{Title: "휴가", StartsAt: day(0), EndsAt: day(1), AllDay: true},
			{Title: "운영체제", StartsAt: eval, EndsAt: eval.Add(time.Hour)},
		}, []string{evalBody + "운영체제"}},
	}
	for _, c := range cases {
		in := baseInput()
		in.Evaluations = []Evaluation{{ID: 1, Role: RoleCorrected, BeginAt: eval, EndAt: eval.Add(time.Hour), Project: "cub3d", Corrector: "z"}}
		in.Windows = []Window{{BeginAt: w, EndAt: w.Add(2 * time.Hour), Chunks: 8}}
		in.Busy = c.busy
		var got []string
		for _, cand := range find(t, Plan(in), KindConflict) {
			got = append(got, cand.Body)
		}
		if !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: conflict notices %q, want %q", c.name, got, c.want)
		}
	}
}

func TestDailyDigest(t *testing.T) {
	in := baseInput()
	in.Settings.DailyDigestMinute = minute(10*60 + 30) // 10:30, in 30 minutes
	e1 := now.Add(4 * time.Hour)
	e2 := now.Add(28 * time.Hour) // tomorrow: not in today's digest
	in.Evaluations = []Evaluation{
		{ID: 1, Role: RoleCorrector, BeginAt: e1, EndAt: e1.Add(time.Hour), Project: "cub3d", Correcteds: []string{"a"}},
		{ID: 2, Role: RoleCorrected, BeginAt: e2, EndAt: e2.Add(time.Hour), Project: "ft_irc"},
	}
	w := now.Add(2 * time.Hour)
	in.Windows = []Window{{BeginAt: w, EndAt: w.Add(90 * time.Minute), Chunks: 6}}
	out := Plan(in)
	cs := find(t, out, KindDailyDigest)
	if len(cs) != 1 {
		t.Fatalf("digest: %v", keys(out))
	}
	c := cs[0]
	wantBody := "평가 1건 · 열린 슬롯 1개\n12:00 열린 슬롯 (1시간 30분)\n14:00 cub3d (평가자)"
	if c.DedupeKey != "daily_digest:u212606:d2026-09-15" || c.Title != "오늘 일정" || c.Body != wantBody ||
		!c.ScheduledFor.Equal(time.Date(2026, 9, 15, 10, 30, 0, 0, seoul)) {
		t.Errorf("digest: %+v", c)
	}

	// Too early: the row is only created close to its send time.
	in.Settings.DailyDigestMinute = minute(18 * 60)
	if n := len(find(t, Plan(in), KindDailyDigest)); n != 0 {
		t.Errorf("digest planned %d hours early", 8)
	}
	// Nothing on that day: no digest.
	in.Settings.DailyDigestMinute = minute(10*60 + 30)
	in.Evaluations, in.Windows = nil, nil
	if n := len(find(t, Plan(in), KindDailyDigest)); n != 0 {
		t.Error("empty digest was planned")
	}
	// Digest time already passed today: it is tomorrow's, keyed on tomorrow.
	late := baseInput()
	late.Now = time.Date(2026, 9, 15, 23, 50, 0, 0, seoul)
	late.Settings.DailyDigestMinute = minute(10) // 00:10
	tomorrow := time.Date(2026, 9, 16, 9, 0, 0, 0, seoul)
	late.Evaluations = []Evaluation{{ID: 3, Role: RoleCorrected, BeginAt: tomorrow, EndAt: tomorrow.Add(time.Hour), Project: "x"}}
	cs = find(t, Plan(late), KindDailyDigest)
	if len(cs) != 1 || cs[0].DedupeKey != "daily_digest:u212606:d2026-09-16" ||
		!cs[0].ScheduledFor.Equal(time.Date(2026, 9, 16, 0, 10, 0, 0, seoul)) {
		t.Errorf("tomorrow's digest: %+v", cs)
	}
}

func TestTokenInvalidOncePerLocalDay(t *testing.T) {
	in := baseInput()
	in.Locale = "fr"
	in.Events = []Event{{Kind: EventTokenInvalid}}
	out := Plan(in)
	cs := find(t, out, KindIntraTokenInvalid)
	if len(cs) != 1 || cs[0].DedupeKey != "intra_token_invalid:u212606:d2026-09-15" || cs[0].Title != "Connexion 42 requise" {
		t.Errorf("token invalid: %+v", cs)
	}
}

func TestQuietHours(t *testing.T) {
	at := func(h, m int) time.Time { return time.Date(2026, 9, 15, h, m, 0, 0, seoul) }
	cases := []struct {
		name  string
		quiet QuietHours
		now   time.Time
		want  time.Time
	}{
		{"wrap, in the small hours", QuietHours{23 * 60, 8 * 60}, at(2, 0), at(8, 0)},
		{"wrap, late evening", QuietHours{23 * 60, 8 * 60}, at(23, 30), at(8, 0).AddDate(0, 0, 1)},
		{"wrap, daytime untouched", QuietHours{23 * 60, 8 * 60}, at(12, 0), at(12, 0)},
		{"same day, inside", QuietHours{13 * 60, 14 * 60}, at(13, 30), at(14, 0)},
		{"same day, at the end", QuietHours{13 * 60, 14 * 60}, at(14, 0), at(14, 0)},
		{"same day, at the start", QuietHours{13 * 60, 14 * 60}, at(13, 0), at(14, 0)},
	}
	for _, c := range cases {
		in := baseInput()
		in.Now = c.now
		in.Settings.QuietHours = &c.quiet
		begin := c.now.Add(3 * 24 * time.Hour)
		in.Events = []Event{{Kind: EventEvaluationCreated, EvaluationID: 1, Role: RoleCorrected, BeginAt: begin}}
		in.Evaluations = []Evaluation{{ID: 1, Role: RoleCorrected, BeginAt: begin, EndAt: begin.Add(time.Hour)}}
		out := Plan(in)
		created := find(t, out, KindEvalCreated)
		if len(created) != 1 || !created[0].ScheduledFor.Equal(c.want) {
			t.Errorf("%s: created scheduled for %v, want %v", c.name, created[0].ScheduledFor, c.want)
		}
		// Reminders never move.
		for _, r := range find(t, out, KindEvalReminder) {
			if lead := begin.Sub(r.ScheduledFor); lead != 24*time.Hour && lead != time.Hour && lead != 15*time.Minute {
				t.Errorf("%s: reminder moved to %v", c.name, r.ScheduledFor)
			}
		}
	}
}

func TestPlanIsDeterministicAndPureOnEmptyInput(t *testing.T) {
	in := baseInput()
	if out := Plan(in); len(out.Candidates) != 0 || len(out.CancelEvaluations) != 0 {
		t.Errorf("empty input produced %+v", out)
	}
	begin := now.Add(2 * time.Hour)
	in.Evaluations = []Evaluation{{ID: 1, Role: RoleCorrected, BeginAt: begin, EndAt: begin.Add(time.Hour), Project: "p", Corrector: "c"}}
	in.Events = []Event{{Kind: EventEvaluationCreated, EvaluationID: 1, Role: RoleCorrected, BeginAt: begin}}
	a, b := Plan(in), Plan(in)
	if !reflect.DeepEqual(a, b) {
		t.Error("two runs differ")
	}
	// No nil location: falls back to UTC rather than panicking.
	in.Location = nil
	if out := Plan(in); len(out.Candidates) == 0 {
		t.Error("nil location produced nothing")
	}
}

func itoa(n int64) string { return strconv.FormatInt(n, 10) }
