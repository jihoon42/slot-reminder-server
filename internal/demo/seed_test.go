package demo

import (
	"context"
	"testing"
	"time"

	"github.com/jihoon42/slot-reminder-server/internal/dbgen"
	"github.com/jihoon42/slot-reminder-server/internal/store"
	"github.com/jihoon42/slot-reminder-server/internal/testdb"
)

func count(t *testing.T, pool *store.Pool, query string, args ...any) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(context.Background(), query, args...).Scan(&n); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	return n
}

func TestSeedIsRelativeAndRepeatable(t *testing.T) {
	pool := testdb.New(t)
	ctx := context.Background()
	q := dbgen.New(pool)
	// A real user with data of their own must never be touched.
	for _, stmt := range []string{
		`INSERT INTO intra_users (id, login) VALUES (100001, 'user01')`,
		`INSERT INTO users (id, timezone, locale) VALUES (100001, 'Asia/Seoul', 'ko')`,
		`INSERT INTO timetables (user_id, name, valid_from, valid_to) VALUES (100001, 'mine', '2026-01-01', '2026-12-31')`,
		`INSERT INTO evaluations (id, team_id, begin_at, duration_seconds, end_at) VALUES (9000001, 8000001, now(), 1800, now() + interval '30 minutes')`,
		`INSERT INTO evaluation_participants (evaluation_id, intra_user_id, role) VALUES (9000001, 100001, 'corrected')`,
		`INSERT INTO slots (id, user_id, begin_at, end_at, booking) VALUES (7000001, 100001, now(), now() + interval '15 minutes', 'free')`,
	} {
		if _, err := pool.Exec(ctx, stmt); err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}

	now := time.Now()
	s, err := Seed(ctx, pool, Options{Now: now})
	if err != nil {
		t.Fatal(err)
	}
	if s.Timetables != 1 || s.Items != 3 || s.Events != 3 || s.Evaluations != 5 || s.Slots != 24 || s.Exams != 1 || s.Notifications == 0 {
		t.Errorf("summary: %+v", s)
	}
	// Logtime: the month so far, one row per day but Sundays, today
	// included, nothing in the future.
	seoul, _ := time.LoadLocation(DefaultTimezone)
	if today := now.In(seoul).Day(); s.LogtimeDays < today-today/7-1 || s.LogtimeDays > today {
		t.Errorf("logtime days: %d for day %d of the month", s.LogtimeDays, today)
	}
	if n := count(t, pool, `SELECT count(*) FROM logtime_days WHERE user_id = $1`, UserID); n != s.LogtimeDays {
		t.Errorf("logtime_days rows: %d, want %d", n, s.LogtimeDays)
	}
	if n := count(t, pool, `SELECT count(*) FROM campuses c JOIN intra_users iu ON iu.campus_id = c.id WHERE iu.id = $1 AND c.id = $2 AND c.time_zone = $3`, UserID, CampusID, DefaultTimezone); n != 1 {
		t.Errorf("the demo account should sit on the synthetic campus %d in %s", CampusID, DefaultTimezone)
	}
	if n := count(t, pool, `SELECT count(*) FROM logtime_days WHERE user_id = $1 AND (day > $2::date OR extract(isodow FROM day) = 7 OR seconds <= 0)`, UserID,
		time.Date(now.In(seoul).Year(), now.In(seoul).Month(), now.In(seoul).Day(), 0, 0, 0, 0, time.UTC)); n != 0 {
		t.Errorf("logtime rows in the future, on a Sunday or empty: %d", n)
	}
	// One day over a 12-hour cap, before today, unless the month has no
	// such day yet (TestSeedLongDay pins the dates).
	if n := count(t, pool, `SELECT count(*) FROM logtime_days WHERE user_id = $1 AND seconds > 12 * 3600`, UserID); n > 1 || (n == 0 && now.In(seoul).Day() >= 3) {
		t.Errorf("days over 12 hours: %d on day %d of the month", n, now.In(seoul).Day())
	}

	// The account: is_demo, no 42 tokens, no sync state, settings present.
	u, err := q.GetUser(ctx, UserID)
	if err != nil || !u.IsDemo || u.Login != Login || u.Timezone != DefaultTimezone || u.Locale != DefaultLocale || u.DisplayName == nil {
		t.Errorf("user: %+v %v", u, err)
	}
	if n := count(t, pool, `SELECT count(*) FROM intra_tokens WHERE user_id = $1`, UserID); n != 0 {
		t.Errorf("demo user has intra tokens")
	}
	if n := count(t, pool, `SELECT count(*) FROM sync_states WHERE user_id = $1`, UserID); n != 0 {
		t.Errorf("demo user has a sync state")
	}
	if n := count(t, pool, `SELECT count(*) FROM notification_settings WHERE user_id = $1`, UserID); n != 1 {
		t.Errorf("no settings row")
	}
	// Everything synthetic is negative.
	if n := count(t, pool, `SELECT count(*) FROM evaluation_participants WHERE evaluation_id < 0 AND intra_user_id >= 0`); n != 0 {
		t.Errorf("a synthetic evaluation has a real participant")
	}
	if n := count(t, pool, `SELECT count(*) FROM evaluations WHERE id < 0 AND project_id >= 0`); n != 0 {
		t.Errorf("a synthetic evaluation points at a real project")
	}

	// Evaluations relative to now: three upcoming, one completed, one cancelled;
	// the hidden-evaluator one has no corrector row.
	evals, err := q.ListUserEvaluations(ctx, dbgen.ListUserEvaluationsParams{UserID: UserID, FromTs: now.Add(-30 * 24 * time.Hour), ToTs: now.Add(30 * 24 * time.Hour), IncludeCancelled: true})
	if err != nil {
		t.Fatal(err)
	}
	var upcoming, completed, cancelled, hidden, asCorrector int
	for _, e := range evals {
		switch {
		case e.CancelledAt != nil:
			cancelled++
		case e.FilledAt != nil:
			completed++
			if e.FinalMark == nil || *e.FinalMark != 100 || e.BeginAt.After(now) {
				t.Errorf("completed evaluation: %+v", e)
			}
		default:
			upcoming++
			if !e.BeginAt.After(now) || e.BeginAt.After(now.Add(7*24*time.Hour)) {
				t.Errorf("upcoming evaluation not inside the coming week: %v", e.BeginAt)
			}
		}
		if e.CorrectorLogin == "" && e.CancelledAt == nil && e.FilledAt == nil {
			hidden++
		}
		if e.Role == "corrector" {
			asCorrector++
		}
		if e.ProjectName == nil {
			t.Errorf("evaluation %d without project", e.ID)
		}
	}
	if upcoming != 3 || completed != 1 || cancelled != 1 || hidden != 1 || asCorrector != 1 {
		t.Errorf("evaluations: upcoming %d completed %d cancelled %d hidden %d as corrector %d", upcoming, completed, cancelled, hidden, asCorrector)
	}

	// Slots: 3 booked chunks on the minishell evaluation, and the booked run
	// splits day 2 into two open windows (4 windows in all).
	if n := count(t, pool, `SELECT count(*) FROM slots WHERE user_id = $1 AND booking = 'booked' AND evaluation_id = -2`, UserID); n != 3 {
		t.Errorf("booked chunks: %d", n)
	}
	windows, err := q.ListOpenSlotWindows(ctx, dbgen.ListOpenSlotWindowsParams{UserID: UserID, FromTs: now, ToTs: now.Add(7 * 24 * time.Hour)})
	if err != nil || len(windows) != 4 {
		t.Errorf("open windows: %d %v", len(windows), err)
	}

	// The minishell evaluation (as corrector) sits inside Operating Systems.
	var minishell dbgen.ListUserEvaluationsRow
	for _, e := range evals {
		if e.ID == -2 {
			minishell = e
		}
	}
	loc, _ := time.LoadLocation(DefaultTimezone)
	lb := minishell.BeginAt.In(loc)
	d := time.Date(lb.Year(), lb.Month(), lb.Day(), 0, 0, 0, 0, time.UTC)
	classes, err := q.ListTimetableOccurrences(ctx, dbgen.ListTimetableOccurrencesParams{UserID: UserID, FromDate: d, ToDate: d})
	if err != nil {
		t.Fatal(err)
	}
	conflict := false
	for _, c := range classes {
		if c.Title == "Operating Systems" && c.StartsAt.Before(minishell.EndAt) && minishell.BeginAt.Before(c.EndsAt) {
			conflict = true
		}
	}
	if !conflict {
		t.Errorf("minishell evaluation at %v does not overlap Operating Systems: %+v", minishell.BeginAt, classes)
	}

	// The exam: tomorrow 15:00–18:00 local, registered, over the dentist
	// (16:00–17:00) and the open slots (16:00–18:00) of that afternoon.
	exams, err := q.ListUserExams(ctx, dbgen.ListUserExamsParams{UserID: UserID, FromTs: now, ToTs: now.Add(7 * 24 * time.Hour)})
	if err != nil || len(exams) != 1 {
		t.Fatalf("exams: %v %v", exams, err)
	}
	if x := exams[0]; x.ID != -1 || x.Name == "" || x.Location == nil || x.CampusID == nil || *x.CampusID != CampusID ||
		x.BeginAt.In(loc).Hour() != 15 || x.EndAt.Sub(x.BeginAt) != 3*time.Hour || !x.BeginAt.After(now) || x.BeginAt.After(now.Add(48*time.Hour)) {
		t.Errorf("exam: %+v", x)
	}
	if n := count(t, pool, `SELECT count(*) FROM open_slot_windows w JOIN exams e ON e.id = -1 WHERE w.user_id = $1 AND w.begin_at < e.end_at AND e.begin_at < w.end_at`, UserID); n == 0 {
		t.Error("the demo should have a slot open during its exam")
	}

	// Notifications came through the planner: scheduled/cancelled notices now,
	// reminders and a conflict notice later. The exam kinds are not among
	// them: the review account gets none unless Options.ExamNotices.
	countKinds := func() map[string]int {
		t.Helper()
		kinds := map[string]int{}
		rows, err := q.ListNotificationHistory(ctx, dbgen.ListNotificationHistoryParams{UserID: UserID, MaxRows: 100})
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range rows {
			kinds[r.Kind]++
		}
		return kinds
	}
	examKinds := []string{"exam_reminder", "exam_conflict", "exam_slot_open"}
	kinds := countKinds()
	for _, k := range []string{"eval_created", "eval_cancelled", "eval_reminder", "conflict", "slot_reminder"} {
		if kinds[k] == 0 {
			t.Errorf("no %s notification: %v", k, kinds)
		}
	}
	for _, k := range examKinds {
		if kinds[k] != 0 {
			t.Errorf("%s planned for the demo account: %v", k, kinds)
		}
	}
	// An install on app 1.1.0 changes nothing while the switch is off:
	// reviewers on 1.0 sign in after the seed, and one exam row would
	// break their history until the next seed.
	if _, err := pool.Exec(ctx, `INSERT INTO devices (user_id, install_id, platform, app_version) VALUES ($1, '11111111-2222-4333-8444-555555555555', 'ios', '1.1.0 (7)')`, UserID); err != nil {
		t.Fatal(err)
	}
	if _, err := Seed(ctx, pool, Options{Now: now}); err != nil {
		t.Fatal(err)
	}
	kinds = countKinds()
	for _, k := range examKinds {
		if kinds[k] != 0 {
			t.Errorf("%s planned with the switch off: %v", k, kinds)
		}
	}
	// With the switch on, the device rule: the 1.1 install alone gets
	// them (the reminders, the conflict with the dentist, the slot open
	// during the exam) ...
	if _, err := Seed(ctx, pool, Options{Now: now, ExamNotices: true}); err != nil {
		t.Fatal(err)
	}
	kinds = countKinds()
	if kinds["exam_reminder"] == 0 || kinds["exam_conflict"] != 1 || kinds["exam_slot_open"] == 0 {
		t.Errorf("exam notifications with the switch on and a 1.1 device: %v", kinds)
	}
	// ... and a reviewer who signs in on the 1.0 app as well takes them
	// away from the next seed on, until that install has not been opened
	// for two weeks.
	if _, err := pool.Exec(ctx, `INSERT INTO devices (user_id, install_id, platform, app_version) VALUES ($1, '22222222-2222-4333-8444-555555555555', 'ios', '1.0.0 (5)')`, UserID); err != nil {
		t.Fatal(err)
	}
	if _, err := Seed(ctx, pool, Options{Now: now, ExamNotices: true}); err != nil {
		t.Fatal(err)
	}
	kinds = countKinds()
	for _, k := range examKinds {
		if kinds[k] != 0 {
			t.Errorf("%s planned next to a recent 1.0 device: %v", k, kinds)
		}
	}

	// Running again replaces the demo data, keeps the session, and leaves
	// the real user alone.
	if _, err := pool.Exec(ctx, `INSERT INTO sessions (user_id, token_hash, platform, expires_at) VALUES ($1, '\x01', 'web', now() + interval '1 day')`, UserID); err != nil {
		t.Fatal(err)
	}
	again, err := Seed(ctx, pool, Options{Now: now.Add(24 * time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	if again.Timetables != s.Timetables || again.Items != s.Items || again.Events != s.Events || again.Evaluations != s.Evaluations || again.Slots != s.Slots {
		t.Errorf("second run: %+v, first %+v", again, s)
	}
	// A day later the month so far is a day longer (or a new month): the
	// previous run's days are gone, not added to.
	if n := count(t, pool, `SELECT count(*) FROM logtime_days WHERE user_id = $1`, UserID); n != again.LogtimeDays || again.LogtimeDays == 0 {
		t.Errorf("logtime_days after the second run: %d rows, summary %d", n, again.LogtimeDays)
	}
	for table, want := range map[string]int{
		"users WHERE id = -1": 1, "intra_users WHERE id < 0": 4, "timetables WHERE user_id = -1": 1, "personal_events WHERE user_id = -1": 3,
		"evaluations WHERE id < 0": 5, "slots WHERE user_id = -1": 24, "sessions WHERE user_id = -1": 1,
		"exams WHERE id < 0": 1, "exam_registrations WHERE user_id = -1": 1, "devices WHERE user_id = -1": 2,
		"timetables WHERE user_id = 100001": 1, "evaluations WHERE id = 9000001": 1, "slots WHERE user_id = 100001": 1,
		"evaluation_participants WHERE evaluation_id = 9000001": 1,
	} {
		if n := count(t, pool, "SELECT count(*) FROM "+table); n != want {
			t.Errorf("%s: %d rows, want %d", table, n, want)
		}
	}
	// The data moved with the new anchor: tomorrow's evaluation is now the day after.
	moved, err := q.ListUserEvaluations(ctx, dbgen.ListUserEvaluationsParams{UserID: UserID, FromTs: now, ToTs: now.Add(30 * 24 * time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range moved {
		if e.ID == -1 && e.BeginAt.Before(now.Add(24*time.Hour)) {
			t.Errorf("evaluation -1 was not re-anchored: %v", e.BeginAt)
		}
	}

	// Options are validated.
	if _, err := Seed(ctx, pool, Options{Locale: "ja"}); err == nil {
		t.Error("unsupported locale accepted")
	}
	if _, err := Seed(ctx, pool, Options{Timezone: "Mars/Olympus"}); err == nil {
		t.Error("unknown time zone accepted")
	}
}

// The seed's one long day, over a 12-hour daily cap, is the nearest day
// before today that is not a Sunday; the rest of the month stays under
// seven hours, and a month with no such day yet has none.
func TestSeedLongDay(t *testing.T) {
	pool := testdb.New(t)
	ctx := context.Background()
	seoul, _ := time.LoadLocation(DefaultTimezone)
	for _, c := range []struct {
		name    string
		today   time.Time
		longDay string // "" = none
	}{
		{"a Wednesday mid-month: Tuesday", time.Date(2026, 10, 14, 10, 0, 0, 0, seoul), "2026-10-13"},
		{"a Monday after a Sunday: Saturday", time.Date(2026, 10, 5, 10, 0, 0, 0, seoul), "2026-10-03"},
		{"the 1st: none", time.Date(2026, 10, 1, 10, 0, 0, 0, seoul), ""},
		{"the 2nd after a Sunday the 1st: none", time.Date(2026, 11, 2, 10, 0, 0, 0, seoul), ""},
		{"the 2nd after a weekday the 1st", time.Date(2026, 10, 2, 10, 0, 0, 0, seoul), "2026-10-01"},
	} {
		if _, err := Seed(ctx, pool, Options{Now: c.today}); err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		var long []string
		rows, err := pool.Query(ctx, `SELECT to_char(day, 'YYYY-MM-DD'), seconds FROM logtime_days WHERE user_id = $1 ORDER BY day`, UserID)
		if err != nil {
			t.Fatal(err)
		}
		for rows.Next() {
			var day string
			var seconds int32
			if err := rows.Scan(&day, &seconds); err != nil {
				t.Fatal(err)
			}
			switch {
			case seconds == int32(longDayHours*3600):
				long = append(long, day)
			case seconds > 7*3600:
				t.Errorf("%s: %s has %d seconds, neither a normal day nor the long one", c.name, day, seconds)
			}
		}
		rows.Close()
		switch {
		case c.longDay == "" && len(long) != 0:
			t.Errorf("%s: want no long day, got %v", c.name, long)
		case c.longDay != "" && (len(long) != 1 || long[0] != c.longDay):
			t.Errorf("%s: want the long day on %s, got %v", c.name, c.longDay, long)
		}
	}
}
