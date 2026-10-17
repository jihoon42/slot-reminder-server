package syncer

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jihoon42/slot-reminder-server/internal/intra"
)

var seoul = mustZone("Asia/Seoul")

func mustZone(name string) *time.Location {
	loc, err := time.LoadLocation(name)
	if err != nil {
		panic(err)
	}
	return loc
}

func ptr[T any](v T) *T { return &v }

// Ported from tools/intra-probe (item 16).
func TestPerDaySplitsAtLocalMidnight(t *testing.T) {
	// 07:00–10:00 KST on the 13th = 22:00 (12th) – 01:00 (13th) UTC
	closed := intra.Location{ID: 1, BeginAt: time.Date(2026, 9, 12, 22, 0, 0, 0, time.UTC), EndAt: ptr(time.Date(2026, 9, 13, 1, 0, 0, 0, time.UTC))}
	open := intra.Location{ID: 2, BeginAt: time.Date(2026, 9, 14, 1, 0, 0, 0, time.UTC)} // 10:00 KST on the 14th, still logged in
	until := time.Date(2026, 9, 14, 3, 0, 0, 0, time.UTC)                                // 12:00 KST
	ss := []intra.Location{closed, open}

	camp := perDay(ss, seoul, until)
	if camp["2026-09-13"] != 3*time.Hour || camp["2026-09-14"] != 2*time.Hour || len(camp) != 2 {
		t.Errorf("campus days: %v", camp)
	}
	utc := perDay(ss, time.UTC, until)
	if utc["2026-09-12"] != 2*time.Hour || utc["2026-09-13"] != time.Hour || utc["2026-09-14"] != 2*time.Hour {
		t.Errorf("utc days: %v", utc)
	}
	// Nothing after `until` counts, even for a closed session.
	late := []intra.Location{{ID: 3, BeginAt: until.Add(-time.Hour), EndAt: ptr(until.Add(time.Hour))}}
	if got := perDay(late, time.UTC, until); got["2026-09-14"] != time.Hour || len(got) != 1 {
		t.Errorf("clipped at until: %v", got)
	}
	// A session that begins after `until` (or is empty) adds nothing.
	future := []intra.Location{{ID: 4, BeginAt: until.Add(time.Minute)}, {ID: 5, BeginAt: until, EndAt: ptr(until)}}
	if got := perDay(future, time.UTC, until); len(got) != 0 {
		t.Errorf("future: %v", got)
	}
	// A session spanning several days lands on each of them.
	long := []intra.Location{{ID: 6, BeginAt: time.Date(2026, 9, 10, 14, 0, 0, 0, time.UTC), EndAt: ptr(time.Date(2026, 9, 12, 16, 0, 0, 0, time.UTC))}}
	got := perDay(long, seoul, until)
	if got["2026-09-10"] != time.Hour || got["2026-09-11"] != 24*time.Hour || got["2026-09-12"] != 24*time.Hour || got["2026-09-13"] != time.Hour {
		t.Errorf("multi-day: %v", got)
	}
}

// At the turn of a month the read reaches two days back, rewrites from the
// previous month's last day, counts the open session up to now, and leaves
// out the day before the rewritten span and the days after today.
func TestLogtimeRangeAndReduceAtTheMonthBoundary(t *testing.T) {
	now := time.Date(2026, 9, 30, 15, 30, 0, 0, time.UTC) // 2026-10-01 00:30 KST
	from, to, first := logtimeRange(now, seoul)
	if !from.Equal(time.Date(2026, 9, 29, 0, 0, 0, 0, seoul)) || !to.Equal(now.Add(24*time.Hour)) || !first.Equal(time.Date(2026, 9, 30, 0, 0, 0, 0, time.UTC)) {
		t.Errorf("range: from %s to %s first %s", from, to, first)
	}
	kst := func(d, h, m int) time.Time { return time.Date(2026, 9, d, h, m, 0, 0, seoul) }
	sessions := []intra.Location{
		{ID: 1, BeginAt: kst(28, 23, 0), EndAt: ptr(kst(29, 2, 0))},  // before the span: 09-29 is not rewritten
		{ID: 2, BeginAt: kst(30, 22, 0), EndAt: ptr(kst(31, 1, 0))},  // crosses the month: 2h on 09-30, 30m on 10-01 (cut at now)
		{ID: 3, BeginAt: kst(30, 23, 50)},                            // open: 10m on 09-30, 30m on 10-01
		{ID: 4, BeginAt: kst(31, 9, 0), EndAt: ptr(kst(31, 10, 0))},  // later today: nothing yet
		{ID: 5, BeginAt: kst(29, 10, 0), EndAt: ptr(kst(29, 10, 0))}, // empty
	}
	got := reduceLogtime(sessions, seoul, first, now)
	if !got.first.Equal(first) || !got.last.Equal(time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)) || !got.asOf.Equal(now) {
		t.Errorf("span: first %s last %s as_of %s", got.first, got.last, got.asOf)
	}
	if len(got.days) != 2 || len(got.seconds) != 2 ||
		!got.days[0].Equal(time.Date(2026, 9, 30, 0, 0, 0, 0, time.UTC)) || got.seconds[0] != 2*3600+600 ||
		!got.days[1].Equal(time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)) || got.seconds[1] != 3600 {
		t.Errorf("days: %v seconds: %v", got.days, got.seconds)
	}
	// Mid-month, in a zone west of UTC: the day is the campus's, not UTC's.
	la := mustZone("America/Los_Angeles")
	now = time.Date(2026, 10, 14, 3, 0, 0, 0, time.UTC) // 2026-10-13 20:00 PDT
	from, _, first = logtimeRange(now, la)
	if !from.Equal(time.Date(2026, 9, 29, 0, 0, 0, 0, la)) || !first.Equal(time.Date(2026, 9, 30, 0, 0, 0, 0, time.UTC)) {
		t.Errorf("LA range: from %s first %s", from, first)
	}
	got = reduceLogtime([]intra.Location{{ID: 1, BeginAt: now.Add(-2 * time.Hour)}}, la, first, now)
	if len(got.days) != 1 || !got.days[0].Equal(time.Date(2026, 10, 13, 0, 0, 0, 0, time.UTC)) || got.seconds[0] != 7200 || !got.last.Equal(got.days[0]) {
		t.Errorf("LA days: %v seconds: %v last %s", got.days, got.seconds, got.last)
	}
	if got := reduceLogtime(nil, seoul, first, now); len(got.days) != 0 || got.days != nil {
		t.Errorf("no sessions: %+v", got)
	}
}

// ---------------------------------------------------------------- engine (E)

func (h *harness) logtimeEngine() {
	h.engine = New(h.pool, h.fake, h.cipher, Options{Notifier: h.notifier, Logtime: true})
	h.engine.now = func() time.Time { return h.now }
}

// campusAt is hh:mm on the campus day `days` from today (midnight in the
// fixture user's campus zone, Asia/Seoul). The sessions these tests script
// are anchored to campus days, never to the clock's time of day: a session
// "an hour ago to half an hour ago" lands on two days when the tests run
// between 00:30 and 01:00 KST, and the totals and row counts asserted below
// would change with the time of day. Only the dates follow the clock: the
// gates compare their stamps with the database's now().
func (h *harness) campusAt(days, hh, mm int) time.Time {
	n := h.now.In(seoul)
	return time.Date(n.Year(), n.Month(), n.Day()+days, hh, mm, 0, 0, seoul)
}

func (h *harness) backdateLogtimeAttempt(d time.Duration) {
	h.t.Helper()
	if _, err := h.pool.Exec(context.Background(),
		`UPDATE sync_states SET logtime_attempted_at = logtime_attempted_at - ($1::bigint * interval '1 second') WHERE user_id = $2`,
		int64(d/time.Second), int64(userID)); err != nil {
		h.t.Fatal(err)
	}
}

func (h *harness) logtimeRows() map[string]int32 {
	h.t.Helper()
	rows, err := h.pool.Query(context.Background(), `SELECT day::text, seconds FROM logtime_days WHERE user_id = $1 ORDER BY day`, int64(userID))
	if err != nil {
		h.t.Fatal(err)
	}
	defer rows.Close()
	out := map[string]int32{}
	for rows.Next() {
		var day string
		var seconds int32
		if err := rows.Scan(&day, &seconds); err != nil {
			h.t.Fatal(err)
		}
		out[day] = seconds
	}
	return out
}

func callsWithPrefix(calls []string, prefix string) int {
	n := 0
	for _, c := range calls {
		if strings.HasPrefix(c, prefix) {
			n++
		}
	}
	return n
}

// With the mirror on, a sync reads the month's sessions and writes the
// daily totals, cut in the campus zone: the first read asks /v2/me for the
// campus of an account that predates the campuses table and remembers it.
// The read is not repeated within the hour, is within the quarter hour
// once the app asked for a sync, and never counts the host.
func TestLogtimeIsMirroredWhenEnabled(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	fx := h.fake.fixture
	h.logtimeEngine()
	campus, ok := fx.User.PrimaryCampus()
	if !ok || campus.TimeZone != "Asia/Seoul" {
		t.Fatalf("fixture campus: %+v", campus)
	}
	at := h.campusAt
	fx.Sessions = []intra.Location{
		{ID: 1, BeginAt: at(-1, 22, 0), EndAt: ptr(at(0, 1, 0)), CampusID: campus.ID, Primary: true}, // crosses midnight: 2h yesterday, 1h today
		{ID: 2, BeginAt: h.now.Add(-30 * time.Minute), CampusID: campus.ID, Primary: true},           // still open: counted up to now
		{ID: 3, BeginAt: at(-3, 10, 0), EndAt: ptr(at(-3, 12, 0)), CampusID: campus.ID},              // three days ago (maybe last month: then not written)
		{ID: 4, BeginAt: at(1, 9, 0), EndAt: ptr(at(1, 10, 0)), CampusID: campus.ID},                 // tomorrow: nothing
		{ID: 5, BeginAt: at(-40, 9, 0), EndAt: ptr(at(-40, 10, 0)), CampusID: campus.ID},             // last month: outside the read
	}
	from, to, first := logtimeRange(h.now, seoul)
	want := reduceLogtime(fx.Sessions, seoul, first, h.now)
	if len(want.days) < 2 {
		t.Fatalf("the scripted sessions should give at least yesterday and today: %v", want.days)
	}
	projects := map[int64]bool{}
	for _, tm := range h.teams {
		projects[tm.Team.ProjectID] = true
	}

	r, err := h.engine.Sync(ctx, userID)
	if err != nil {
		t.Fatal(err)
	}
	// A, C, D, /v2/me (the campus), the locations, and the project lookups.
	if !r.LogtimeCall || r.LogtimeDays != len(want.days) || r.Calls != 5+len(projects) || len(r.Evaluations) != 2 || len(r.Slots) != 6 {
		t.Errorf("result: logtime=%v days=%d calls=%d (want %d) evals=%d slots=%d", r.LogtimeCall, r.LogtimeDays, r.Calls, 5+len(projects), len(r.Evaluations), len(r.Slots))
	}
	locationsCall := fmt.Sprintf("Locations(%d, %s, %s)", userID, from.UTC().Format(time.RFC3339), to.UTC().Format(time.RFC3339))
	if callsWithPrefix(fx.Calls, "Me(") != 1 || callsWithPrefix(fx.Calls, "Locations(") != 1 || !strings.Contains(strings.Join(fx.Calls, " "), locationsCall) {
		t.Errorf("intra calls: %v (want one Me and %s)", fx.Calls, locationsCall)
	}
	rows := h.logtimeRows()
	if len(rows) != len(want.days) {
		t.Errorf("logtime_days: %v, want %d days", rows, len(want.days))
	}
	for i, day := range want.days {
		if rows[day.Format(civilDate)] != want.seconds[i] {
			t.Errorf("%s: %d seconds, want %d", day.Format(civilDate), rows[day.Format(civilDate)], want.seconds[i])
		}
	}
	// The two hours before midnight are on yesterday, whatever the clock says now.
	if yesterday := at(-1, 0, 0).Format(civilDate); rows[yesterday] < 7200 {
		t.Errorf("yesterday %s: %d seconds, want at least 7200", yesterday, rows[yesterday])
	}
	st := h.state()
	if st.LogtimeSyncedAt == nil || !st.LogtimeSyncedAt.Equal(h.now) || st.LogtimeAttemptedAt == nil || st.LastSuccessAt == nil {
		t.Errorf("state: %+v", st)
	}
	if n := h.count(`SELECT count(*) FROM campuses WHERE id = $1 AND time_zone = 'Asia/Seoul'`, int32(campus.ID)); n != 1 {
		t.Errorf("campus row: %d", n)
	}
	if n := h.count(`SELECT count(*) FROM intra_users WHERE id = $1 AND campus_id = $2`, int64(userID), int32(campus.ID)); n != 1 {
		t.Error("the user's campus was not recorded")
	}
	if n := h.count(`SELECT count(*) FROM logtime_days WHERE day < $1`, first); n != 0 {
		t.Errorf("days before the rewritten span were written: %d", n)
	}

	// Right away again: within the hour, no read.
	r, err = h.engine.Sync(ctx, userID)
	if err != nil {
		t.Fatal(err)
	}
	if r.LogtimeCall || r.Calls != 2 || callsWithPrefix(fx.Calls, "Locations(") != 1 || callsWithPrefix(fx.Calls, "Me(") != 1 {
		t.Errorf("second sync: logtime=%v calls=%d intra=%v", r.LogtimeCall, r.Calls, fx.Calls)
	}
	// An hour later: read again, the campus known by now (no /v2/me), the
	// days rewritten in place.
	h.backdateLogtimeAttempt(2 * time.Hour)
	fx.Sessions[2].EndAt = ptr(at(-3, 13, 0)) // an hour more three days ago (if that day is in the span)
	want = reduceLogtime(fx.Sessions, seoul, first, h.now)
	r, err = h.engine.Sync(ctx, userID)
	if err != nil {
		t.Fatal(err)
	}
	if !r.LogtimeCall || r.Calls != 3 || callsWithPrefix(fx.Calls, "Me(") != 1 || callsWithPrefix(fx.Calls, "Locations(") != 2 {
		t.Errorf("hourly sync: logtime=%v calls=%d intra=%v", r.LogtimeCall, r.Calls, fx.Calls)
	}
	rows = h.logtimeRows()
	if len(rows) != len(want.days) {
		t.Errorf("logtime_days after the rewrite: %v, want %d days", rows, len(want.days))
	}
	for i, day := range want.days {
		if rows[day.Format(civilDate)] != want.seconds[i] {
			t.Errorf("%s after the rewrite: %d seconds, want %d", day.Format(civilDate), rows[day.Format(civilDate)], want.seconds[i])
		}
	}
	// A day that lost its sessions loses its row.
	fx.Sessions = fx.Sessions[:2]
	h.backdateLogtimeAttempt(2 * time.Hour)
	if _, err := h.engine.Sync(ctx, userID); err != nil {
		t.Fatal(err)
	}
	if rows := h.logtimeRows(); len(rows) != len(reduceLogtime(fx.Sessions, seoul, first, h.now).days) {
		t.Errorf("rows after a day emptied: %v", rows)
	}

	// Twenty minutes later: no read in the background, but one once the app
	// asked for a sync (POST /me/sync), and not another within the quarter hour.
	h.backdateLogtimeAttempt(20 * time.Minute)
	r, err = h.engine.Sync(ctx, userID)
	if err != nil {
		t.Fatal(err)
	}
	if r.LogtimeCall {
		t.Error("twenty minutes in the background should not read")
	}
	if _, err := h.pool.Exec(ctx, `UPDATE sync_states SET last_success_at = last_success_at - interval '1 minute' WHERE user_id = $1`, int64(userID)); err != nil {
		t.Fatal(err)
	}
	if _, err := h.q.RequestSyncNow(ctx, userID); err != nil {
		t.Fatal(err)
	}
	r, err = h.engine.Sync(ctx, userID)
	if err != nil {
		t.Fatal(err)
	}
	if !r.LogtimeCall || r.Calls != 3 {
		t.Errorf("requested sync twenty minutes in: logtime=%v calls=%d", r.LogtimeCall, r.Calls)
	}
	if _, err := h.pool.Exec(ctx, `UPDATE sync_states SET last_success_at = last_success_at - interval '1 minute' WHERE user_id = $1`, int64(userID)); err != nil {
		t.Fatal(err)
	}
	if _, err := h.q.RequestSyncNow(ctx, userID); err != nil {
		t.Fatal(err)
	}
	h.backdateLogtimeAttempt(10 * time.Minute)
	if r, err = h.engine.Sync(ctx, userID); err != nil || r.LogtimeCall {
		t.Errorf("requested sync ten minutes in: logtime=%v err=%v", r.LogtimeCall, err)
	}
}

// Like the harvest (D), a locations read that fails is not the sync's
// failure: A·C go through, the attempt is on record so the gate holds, and
// nothing is written or stamped until a read succeeds. The one exception
// is a token that dies on the way.
func TestFailedLogtimeReadIsNotTheSyncsFailure(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	fx := h.fake.fixture
	h.logtimeEngine()
	logs := h.captureLogs()
	h.engine.o.Logtime = true
	h.engine.now = func() time.Time { return h.now }
	// Yesterday 10:00-11:00 campus time: one day, 3600 s, at any time of day.
	fx.Sessions = []intra.Location{{ID: 1, BeginAt: h.campusAt(-1, 10, 0), EndAt: ptr(h.campusAt(-1, 11, 0))}}

	// /v2/me, asked for the campus, fails.
	fx.FailNext("Me", &intra.Error{Kind: intra.KindTransient, Op: "GET /v2/me", Status: 502})
	r, err := h.engine.Sync(ctx, userID)
	if err != nil {
		t.Fatalf("a failed campus lookup must not fail the sync: %v", err)
	}
	if !r.LogtimeCall || r.LogtimeDays != 0 || len(r.Evaluations) != 2 || len(r.Slots) != 6 || !r.First {
		t.Errorf("result: %+v", r)
	}
	if st := h.state(); st.LogtimeSyncedAt != nil || st.LogtimeAttemptedAt == nil || st.LastSuccessAt == nil {
		t.Errorf("state after the failed lookup: %+v", st)
	}
	if n := h.count(`SELECT count(*) FROM campuses`); n != 0 {
		t.Errorf("campuses after the failed lookup: %d", n)
	}
	if !strings.Contains(logs.String(), "campus zone unknown, logtime postponed") {
		t.Errorf("want a warning about the campus, got:\n%s", logs.String())
	}
	if n := h.count(`SELECT count(*) FROM logtime_days`); n != 0 {
		t.Errorf("logtime_days after the failed lookup: %d", n)
	}

	// Within the hour: nothing, whatever failed.
	r, err = h.engine.Sync(ctx, userID)
	if err != nil || r.LogtimeCall || callsWithPrefix(fx.Calls, "Me(") != 1 {
		t.Errorf("within the hour: logtime=%v err=%v intra=%v", r.LogtimeCall, err, fx.Calls)
	}

	// An hour later the campus lookup works and the locations fail.
	h.backdateLogtimeAttempt(2 * time.Hour)
	fx.FailNext("Locations", &intra.Error{Kind: intra.KindTransient, Op: "GET /v2/users/100001/locations", Status: 502})
	logs.Reset()
	r, err = h.engine.Sync(ctx, userID)
	if err != nil {
		t.Fatalf("a failed locations read must not fail the sync: %v", err)
	}
	if !r.LogtimeCall || r.LogtimeDays != 0 || r.Calls != 4 {
		t.Errorf("result: logtime=%v days=%d calls=%d (want A, C, /v2/me, locations)", r.LogtimeCall, r.LogtimeDays, r.Calls)
	}
	if n := h.count(`SELECT count(*) FROM campuses`); n == 0 {
		t.Error("the campus should be known now")
	}
	if st := h.state(); st.LogtimeSyncedAt != nil {
		t.Errorf("a failed read must not stamp as_of: %+v", st)
	}
	if !strings.Contains(logs.String(), "locations failed, logtime postponed") {
		t.Errorf("want a warning about the locations, got:\n%s", logs.String())
	}

	// An hour later it all works.
	h.backdateLogtimeAttempt(2 * time.Hour)
	r, err = h.engine.Sync(ctx, userID)
	if err != nil {
		t.Fatal(err)
	}
	if !r.LogtimeCall || r.LogtimeDays != 1 || r.Calls != 3 {
		t.Errorf("result: logtime=%v days=%d calls=%d", r.LogtimeCall, r.LogtimeDays, r.Calls)
	}
	if st := h.state(); st.LogtimeSyncedAt == nil {
		t.Errorf("state after the good read: %+v", st)
	}

	// A token that dies during the read pauses the sync like anywhere else.
	h.backdateLogtimeAttempt(2 * time.Hour)
	fx.FailNext("Locations", &intra.Error{Kind: intra.KindUnauthorized, Op: "GET /v2/users/100001/locations", Status: 401})
	h.fake.validRefresh = "rt-elsewhere" // the refresh is refused: invalid_grant
	if _, err := h.engine.Sync(ctx, userID); !errors.Is(err, ErrTokenInvalid) {
		t.Fatalf("want ErrTokenInvalid, got %v", err)
	}
	if st := h.state(); st.PausedReason == nil || *st.PausedReason != "token_invalid" {
		t.Errorf("state after the dead token: %+v", st)
	}
}

// Off (the default), the sync never touches the locations nor /v2/me, and
// leaves the gate alone.
func TestLogtimeIsOffByDefault(t *testing.T) {
	h := newHarness(t)
	fx := h.fake.fixture
	fx.Sessions = []intra.Location{{ID: 1, BeginAt: h.now.Add(-time.Hour)}}
	for i := 0; i < 2; i++ {
		r, err := h.engine.Sync(context.Background(), userID)
		if err != nil {
			t.Fatal(err)
		}
		if r.LogtimeCall || r.LogtimeDays != 0 {
			t.Errorf("sync %d: %+v", i, r)
		}
	}
	if callsWithPrefix(fx.Calls, "Locations(") != 0 || callsWithPrefix(fx.Calls, "Me(") != 0 {
		t.Errorf("intra calls: %v", fx.Calls)
	}
	if st := h.state(); st.LogtimeAttemptedAt != nil || st.LogtimeSyncedAt != nil {
		t.Errorf("state: %+v", st)
	}
	if n := h.count(`SELECT count(*) FROM logtime_days`); n != 0 {
		t.Errorf("logtime_days: %d", n)
	}
}

// A month of more than the page cap's worth of sessions would leave every
// total short: the read is dropped with a warning, the mirror untouched.
func TestTruncatedLocationsAreNotWritten(t *testing.T) {
	h := newHarness(t)
	fx := h.fake.fixture
	h.logtimeEngine()
	logs := h.captureLogs()
	h.engine.o.Logtime = true
	fx.Sessions = []intra.Location{{ID: 1, BeginAt: h.now.Add(-time.Hour), EndAt: ptr(h.now)}}
	fx.Truncated = true
	r, err := h.engine.Sync(context.Background(), userID)
	if err != nil {
		t.Fatal(err)
	}
	if !r.LogtimeCall || r.LogtimeDays != 0 || !r.Truncated {
		t.Errorf("result: %+v", r)
	}
	if st := h.state(); st.LogtimeSyncedAt != nil || st.LogtimeAttemptedAt == nil {
		t.Errorf("state: %+v", st)
	}
	if n := h.count(`SELECT count(*) FROM logtime_days`); n != 0 {
		t.Errorf("logtime_days: %d", n)
	}
	if !strings.Contains(logs.String(), "locations truncated, logtime not written") {
		t.Errorf("want a warning, got:\n%s", logs.String())
	}
}

// With the switch off, the pilot logins (LOGTIME_PILOT_LOGINS) still get
// the read; everyone else does not, and nothing of theirs is touched. The
// login is matched in lower case.
func TestLogtimePilotLoginsReadWithTheSwitchOff(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	fx := h.fake.fixture
	// Yesterday 10:00-11:00 campus time: one day, one row, at any time of day.
	fx.Sessions = []intra.Location{{ID: 1, BeginAt: h.campusAt(-1, 10, 0), EndAt: ptr(h.campusAt(-1, 11, 0))}}

	// Not a pilot: no /v2/me, no locations, the gate untouched.
	h.engine = New(h.pool, h.fake, h.cipher, Options{Notifier: h.notifier, LogtimePilotLogins: map[string]bool{"someone-else": true}})
	h.engine.now = func() time.Time { return h.now }
	r, err := h.engine.Sync(ctx, userID)
	if err != nil {
		t.Fatal(err)
	}
	if r.LogtimeCall || r.LogtimeDays != 0 || callsWithPrefix(fx.Calls, "Locations(") != 0 || callsWithPrefix(fx.Calls, "Me(") != 0 {
		t.Errorf("not a pilot: logtime=%v days=%d intra=%v", r.LogtimeCall, r.LogtimeDays, fx.Calls)
	}
	if st := h.state(); st.LogtimeAttemptedAt != nil || st.LogtimeSyncedAt != nil {
		t.Errorf("state: %+v", st)
	}

	// A pilot (the fixture user's login is user01): the read, as if the
	// switch were on.
	h.engine = New(h.pool, h.fake, h.cipher, Options{Notifier: h.notifier, LogtimePilotLogins: map[string]bool{"user01": true}})
	h.engine.now = func() time.Time { return h.now }
	r, err = h.engine.Sync(ctx, userID)
	if err != nil {
		t.Fatal(err)
	}
	if !r.LogtimeCall || r.LogtimeDays != 1 || callsWithPrefix(fx.Calls, "Locations(") != 1 {
		t.Errorf("pilot: logtime=%v days=%d intra=%v", r.LogtimeCall, r.LogtimeDays, fx.Calls)
	}
	if st := h.state(); st.LogtimeSyncedAt == nil || st.LogtimeAttemptedAt == nil {
		t.Errorf("state: %+v", st)
	}
	if n := h.count(`SELECT count(*) FROM logtime_days WHERE user_id = $1`, int64(userID)); n != 1 {
		t.Errorf("logtime_days: %d", n)
	}
}
