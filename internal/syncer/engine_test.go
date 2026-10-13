package syncer

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jihoon42/slot-reminder-server/internal/auth"
	"github.com/jihoon42/slot-reminder-server/internal/dbgen"
	"github.com/jihoon42/slot-reminder-server/internal/intra"
	"github.com/jihoon42/slot-reminder-server/internal/store"
	"github.com/jihoon42/slot-reminder-server/internal/testdb"
)

const (
	userID       = 100001 // the fixture user
	unknownScale = 99001  // a scale no completed evaluation carries
)

// fakeIntra serves the fixture behind a token check and scripts refreshes.
type fakeIntra struct {
	mu            sync.Mutex
	fixture       *intra.Fixture
	validAccess   string
	validRefresh  string
	refreshCalls  int
	refreshErr    error // returned by Refresh when set (once)
	tokensIssued  int
	lastRefreshed intra.Token
}

func (f *fakeIntra) Refresh(_ context.Context, refreshToken string) (intra.Token, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.refreshCalls++
	if f.refreshErr != nil {
		err := f.refreshErr
		f.refreshErr = nil
		return intra.Token{}, err
	}
	if refreshToken != f.validRefresh {
		return intra.Token{}, &intra.Error{Kind: intra.KindInvalidGrant, Op: "POST /oauth/token", Status: 400}
	}
	f.tokensIssued++
	f.validAccess = fmt.Sprintf("at-%d", f.tokensIssued)
	f.validRefresh = fmt.Sprintf("rt-%d", f.tokensIssued)
	f.lastRefreshed = intra.Token{AccessToken: f.validAccess, RefreshToken: f.validRefresh,
		ExpiresAt: time.Now().Add(2 * time.Hour), Scope: "public projects"}
	return f.lastRefreshed, nil
}

func (f *fakeIntra) WithToken(accessToken string) intra.Source {
	f.mu.Lock()
	ok := accessToken == f.validAccess
	f.mu.Unlock()
	if !ok {
		return unauthorizedSource{}
	}
	return f.fixture
}

// App is the application's view: the fixture, whose scripted failures
// stand in for a token the intra refuses or a permission it took away.
func (f *fakeIntra) App() intra.AppSource { return f.fixture }

type unauthorizedSource struct{}

func (unauthorizedSource) err() error {
	return &intra.Error{Kind: intra.KindUnauthorized, Op: "GET", Status: 401}
}
func (u unauthorizedSource) Me(context.Context) (intra.Me, error) { return intra.Me{}, u.err() }
func (u unauthorizedSource) UpcomingScaleTeams(context.Context) (intra.List[intra.ScaleTeam], error) {
	return intra.List[intra.ScaleTeam]{}, u.err()
}
func (u unauthorizedSource) ScaleTeams(context.Context, int64, time.Time, time.Time) (intra.List[intra.ScaleTeam], error) {
	return intra.List[intra.ScaleTeam]{}, u.err()
}
func (u unauthorizedSource) ScaleTeamHistory(context.Context, int64) (intra.List[intra.ScalePair], error) {
	return intra.List[intra.ScalePair]{}, u.err()
}
func (u unauthorizedSource) Slots(context.Context, time.Time, time.Time) (intra.List[intra.Slot], error) {
	return intra.List[intra.Slot]{}, u.err()
}
func (u unauthorizedSource) Locations(context.Context, int64, time.Time, time.Time) (intra.List[intra.Location], error) {
	return intra.List[intra.Location]{}, u.err()
}
func (u unauthorizedSource) Project(context.Context, int64) (intra.Project, error) {
	return intra.Project{}, u.err()
}

// recordingNotifier remembers every result it was handed.
type recordingNotifier struct {
	mu      sync.Mutex
	results []*Result
	fail    error
}

func (n *recordingNotifier) AfterSync(_ context.Context, _ *dbgen.Queries, r *Result) error {
	n.mu.Lock()
	defer n.mu.Unlock()
	cp := *r
	cp.Events = append([]Event(nil), r.Events...)
	n.results = append(n.results, &cp)
	return n.fail
}

type harness struct {
	t        *testing.T
	pool     *store.Pool
	q        *dbgen.Queries
	cipher   *auth.TokenCipher
	fake     *fakeIntra
	notifier *recordingNotifier
	engine   *Engine
	now      time.Time
	teams    []intra.ScaleTeam // the scripted upcoming evaluations
}

func newHarness(t *testing.T) *harness {
	t.Helper()
	pool := testdb.New(t)
	fx, err := intra.LoadFixture("../intra/testdata")
	if err != nil {
		t.Fatal(err)
	}
	cipher, err := auth.NewTokenCipher(map[uint8][]byte{1: []byte("0123456789abcdef0123456789abcdef")})
	if err != nil {
		t.Fatal(err)
	}
	h := &harness{t: t, pool: pool, q: dbgen.New(pool), cipher: cipher, now: time.Now().Truncate(time.Second),
		fake: &fakeIntra{fixture: fx, validAccess: "at-0", validRefresh: "rt-0"}, notifier: &recordingNotifier{}}

	// Three evaluations the user takes part in: one in 90 minutes and one in
	// two days (unfilled, so the upcoming list has them) and one that ended
	// an hour ago (filled: only /v2/users/{id}/scale_teams returns it, and
	// the engine asks for that list only while it holds an unfilled
	// evaluation that began recently — never on these first syncs).
	base := fx.Teams
	h.teams = []intra.ScaleTeam{base[0], base[1], base[2]}
	h.setBegin(0, h.now.Add(90*time.Minute))
	h.setBegin(1, h.now.Add(48*time.Hour))
	h.setBegin(2, h.now.Add(-90*time.Minute))
	fx.Teams = h.teams

	// Six chunks: four free ones from now+5h, two booked by evaluation 0.
	fx.Chunks = nil
	for i := 0; i < 4; i++ {
		b := h.now.Add(5*time.Hour + time.Duration(i)*15*time.Minute)
		fx.Chunks = append(fx.Chunks, intra.Slot{ID: 7000001 + int64(i), UserID: userID, BeginAt: b, EndAt: b.Add(15 * time.Minute), Booking: intra.BookingFree})
	}
	for i := 0; i < 2; i++ {
		b := h.teams[0].BeginAt.Add(time.Duration(i) * 15 * time.Minute)
		fx.Chunks = append(fx.Chunks, intra.Slot{ID: 7000101 + int64(i), UserID: userID, BeginAt: b, EndAt: b.Add(15 * time.Minute),
			Booking: intra.BookingBooked, ScaleTeamID: h.teams[0].ID})
	}

	h.seedUser(h.now.Add(90 * time.Minute))
	h.engine = New(pool, h.fake, cipher, Options{Notifier: h.notifier})
	return h
}

// hiddenTeam is h.teams[i] the way /v2/me/scale_teams shows an upcoming
// evaluation to its corrector: the user corrects, the correcteds are
// "invisible", there is no team and no result (data-model.md §9).
func (h *harness) hiddenTeam(i int) intra.ScaleTeam {
	s := h.teams[i]
	s.Corrector = &intra.UserRef{ID: userID, Login: "user01"}
	s.CorrectorHidden = false
	s.Correcteds, s.CorrectedsHidden = nil, true
	s.Team = intra.Team{}
	s.FilledAt, s.FinalMark, s.FlagName = nil, nil, ""
	s.Duration = 15 * time.Minute
	s.EndAt = s.BeginAt.Add(s.Duration)
	return s
}

func (h *harness) setBegin(i int, at time.Time) {
	h.teams[i].BeginAt = at
	h.teams[i].EndAt = at.Add(h.teams[i].Duration)
	// Upcoming evaluations have not been filled yet.
	if at.After(h.now) {
		h.teams[i].FilledAt, h.teams[i].FinalMark, h.teams[i].FlagName = nil, nil, ""
	}
}

// seedUser inserts what a login leaves behind, with tokens "at-0"/"rt-0".
func (h *harness) seedUser(expiresAt time.Time) {
	h.t.Helper()
	ctx := context.Background()
	for _, stmt := range []string{
		`INSERT INTO intra_users (id, login, display_name) VALUES ($1, 'user01', 'User 01')`,
		`INSERT INTO users (id, timezone, locale) VALUES ($1, 'Asia/Seoul', 'ko')`,
		`INSERT INTO notification_settings (user_id) VALUES ($1)`,
		`INSERT INTO sync_states (user_id, next_sync_at) VALUES ($1, now())`,
	} {
		if _, err := h.pool.Exec(ctx, stmt, int64(userID)); err != nil {
			h.t.Fatalf("%s: %v", stmt, err)
		}
	}
	h.storeTokens("at-0", "rt-0", expiresAt)
}

func (h *harness) storeTokens(access, refresh string, expiresAt time.Time) {
	h.t.Helper()
	a, v, _ := h.cipher.Encrypt(userID, access)
	r, _, _ := h.cipher.Encrypt(userID, refresh)
	if err := h.q.UpsertIntraToken(context.Background(), dbgen.UpsertIntraTokenParams{UserID: userID, AccessTokenEnc: a,
		RefreshTokenEnc: r, KeyVersion: int16(v), Scope: "public projects", AccessTokenExpiresAt: expiresAt}); err != nil {
		h.t.Fatal(err)
	}
}

func (h *harness) storedAccessToken() string {
	h.t.Helper()
	row, err := h.q.GetIntraToken(context.Background(), userID)
	if err != nil {
		h.t.Fatal(err)
	}
	at, err := h.cipher.Decrypt(userID, uint8(row.KeyVersion), row.AccessTokenEnc)
	if err != nil {
		h.t.Fatal(err)
	}
	return at
}

func (h *harness) count(query string, args ...any) int {
	h.t.Helper()
	var n int
	if err := h.pool.QueryRow(context.Background(), query, args...).Scan(&n); err != nil {
		h.t.Fatalf("%s: %v", query, err)
	}
	return n
}

func (h *harness) state() dbgen.SyncState {
	h.t.Helper()
	st, err := h.q.GetSyncState(context.Background(), userID)
	if err != nil {
		h.t.Fatal(err)
	}
	return st
}

// backdateHarvestAttempt moves the last history attempt d into the past, as
// if that much time had gone by (the claim compares it with the database's
// now(), so the engine's clock stays put).
func (h *harness) backdateHarvestAttempt(d time.Duration) {
	h.t.Helper()
	if _, err := h.pool.Exec(context.Background(),
		`UPDATE sync_states SET scales_harvest_attempted_at = scales_harvest_attempted_at - ($1::bigint * interval '1 second') WHERE user_id = $2`,
		int64(d/time.Second), int64(userID)); err != nil {
		h.t.Fatal(err)
	}
}

// captureLogs gives the engine a logger whose output the test can read.
func (h *harness) captureLogs() *bytes.Buffer {
	var buf bytes.Buffer
	h.engine = New(h.pool, h.fake, h.cipher, Options{Notifier: h.notifier, Logger: slog.New(slog.NewTextHandler(&buf, nil))})
	return &buf
}

func kinds(events []Event) map[EventKind]int {
	m := map[EventKind]int{}
	for _, e := range events {
		m[e.Kind]++
	}
	return m
}

func TestFirstSyncBootstrapsTheMirror(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()

	r, err := h.engine.Sync(ctx, userID)
	if err != nil {
		t.Fatal(err)
	}
	if !r.First || len(r.Events) != 0 || len(r.Evaluations) != 2 || len(r.Slots) != 6 || r.Truncated || r.RecentCall {
		t.Errorf("result: first=%v events=%v evals=%d slots=%d recent=%v", r.First, r.Events, len(r.Evaluations), len(r.Slots), r.RecentCall)
	}
	if r.NextIn != IntervalSoon {
		t.Errorf("next interval %v, want %v (evaluation in 90 minutes)", r.NextIn, IntervalSoon)
	}
	// Two list calls (upcoming evaluations, slots), the one-time history
	// read (D), plus one project lookup per distinct project seen — the
	// upcoming ones' and the harvested pairs'.
	projects := map[int64]bool{}
	for _, tm := range h.teams {
		projects[tm.Team.ProjectID] = true
	}
	if r.Calls != 3+len(projects) || !r.HarvestCall {
		t.Errorf("calls %d harvest=%v, want %d calls with the history read", r.Calls, r.HarvestCall, 3+len(projects))
	}
	if calls := h.fake.fixture.Calls; len(calls) < 2 || calls[0] != "UpcomingScaleTeams()" || !strings.HasPrefix(calls[1], "Slots(") {
		t.Errorf("intra calls: %v", calls)
	}

	// The past, completed evaluation is not fetched: the mirror holds only
	// what the upcoming list had.
	if n := h.count(`SELECT count(*) FROM evaluations`); n != 2 {
		t.Errorf("evaluations: %d", n)
	}
	if n := h.count(`SELECT count(*) FROM evaluations WHERE project_id IS NULL`); n != 0 {
		t.Errorf("evaluations without project: %d", n)
	}
	if n := h.count(`SELECT count(*) FROM projects`); n != len(projects) {
		t.Errorf("projects: %d", n)
	}
	if n := h.count(`SELECT count(*) FROM evaluation_participants WHERE intra_user_id = $1`, int64(userID)); n != 2 {
		t.Errorf("participant rows for the user: %d", n)
	}
	if n := h.count(`SELECT count(*) FROM evaluation_participants ep JOIN intra_users iu ON iu.id = ep.intra_user_id`); n < 4 {
		t.Errorf("participants must reference intra_users rows: %d", n)
	}
	if n := h.count(`SELECT count(*) FROM slots WHERE deleted_at IS NULL`); n != 6 {
		t.Errorf("slots: %d", n)
	}
	if n := h.count(`SELECT count(*) FROM slots WHERE booking = 'booked' AND evaluation_id = $1`, h.teams[0].ID); n != 2 {
		t.Errorf("booked chunks linked to the evaluation: %d", n)
	}
	if n := h.count(`SELECT count(*) FROM open_slot_windows WHERE user_id = $1 AND chunk_count = 4`, int64(userID)); n != 1 {
		t.Errorf("open window of 4 chunks: %d", n)
	}
	st := h.state()
	if st.LastSuccessAt == nil || st.LeaseUntil != nil || st.ConsecutiveFailures != 0 || st.LastError != nil {
		t.Errorf("state after success: %+v", st)
	}
	if d := time.Until(st.NextSyncAt); d < IntervalSoon-time.Minute || d > IntervalSoon+time.Minute {
		t.Errorf("next_sync_at in %v, want ~%v", d, IntervalSoon)
	}
	if len(h.notifier.results) != 1 || !h.notifier.results[0].First {
		t.Errorf("notifier: %+v", h.notifier.results)
	}
	if h.fake.refreshCalls != 0 {
		t.Errorf("no refresh expected with a fresh token, got %d", h.fake.refreshCalls)
	}

	// Syncing again with nothing changed is quiet and cheap: projects are
	// remembered, so only the two list calls happen.
	r, err = h.engine.Sync(ctx, userID)
	if err != nil {
		t.Fatal(err)
	}
	if r.First || len(r.Events) != 0 || r.Calls != 2 || r.RecentCall || r.HarvestCall {
		t.Errorf("second sync: first=%v events=%v calls=%d recent=%v harvest=%v", r.First, r.Events, r.Calls, r.RecentCall, r.HarvestCall)
	}
}

// An upcoming evaluation seen by its corrector has no team and hidden
// correcteds (the intra's shape, probe 2026-10-08): the row is mirrored
// without team, project or result, the user is its only participant, the
// booked chunk is linked, and the bootstrap sync raises no event.
func TestUpcomingEvaluationWithHiddenTeam(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	fx := h.fake.fixture
	hidden := h.hiddenTeam(0)
	// A scale nobody has completed: the harvest cannot name its project either.
	hidden.ScaleID, hidden.Scale.ID = unknownScale, unknownScale
	fx.Teams = []intra.ScaleTeam{hidden, h.teams[1]}

	r, err := h.engine.Sync(ctx, userID)
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Events) != 0 || len(r.Evaluations) != 2 || r.RecentCall {
		t.Errorf("result: events=%v evals=%d recent=%v", r.Events, len(r.Evaluations), r.RecentCall)
	}
	// Only the visible evaluation's project is looked up.
	if r.Calls != 4 {
		t.Errorf("calls %d, want 4 (upcoming, slots, history, one project)", r.Calls)
	}
	if n := h.count(`SELECT count(*) FROM evaluations WHERE id = $1 AND team_id IS NULL AND team_name IS NULL AND project_id IS NULL
		AND filled_at IS NULL AND final_mark IS NULL AND flag_name IS NULL AND cancelled_at IS NULL AND duration_seconds = 900`, hidden.ID); n != 1 {
		t.Error("hidden-team evaluation should be mirrored without team, project or result")
	}
	if n := h.count(`SELECT count(*) FROM evaluation_participants WHERE evaluation_id = $1`, hidden.ID); n != 1 {
		t.Errorf("participants of the hidden-team evaluation: %d, want the corrector only", n)
	}
	if n := h.count(`SELECT count(*) FROM evaluation_participants WHERE evaluation_id = $1 AND intra_user_id = $2 AND role = 'corrector'`, hidden.ID, int64(userID)); n != 1 {
		t.Error("the user should be the corrector")
	}
	if n := h.count(`SELECT count(*) FROM slots WHERE booking = 'booked' AND evaluation_id = $1`, hidden.ID); n != 2 {
		t.Errorf("booked chunks linked to the hidden-team evaluation: %d", n)
	}
	if n := h.count(`SELECT count(*) FROM user_evaluations WHERE user_id = $1 AND id = $2 AND role = 'corrector'`, int64(userID), hidden.ID); n != 1 {
		t.Error("the evaluation should be in the user's agenda view")
	}

	// A second sync with a new booking raises exactly one created event.
	extra := h.hiddenTeam(1)
	extra.ID = 9900002
	extra.BeginAt = h.now.Add(72 * time.Hour)
	extra.EndAt = extra.BeginAt.Add(extra.Duration)
	fx.Teams = []intra.ScaleTeam{hidden, h.teams[1], extra}
	r, err = h.engine.Sync(ctx, userID)
	if err != nil {
		t.Fatal(err)
	}
	if got := kinds(r.Events); got[EvaluationCreated] != 1 || len(r.Events) != 1 || r.Events[0].EvaluationID != extra.ID || r.Events[0].Role != intra.RoleCorrector {
		t.Errorf("events: %+v", r.Events)
	}
	if r.Calls != 2 {
		t.Errorf("calls %d, want 2 (nothing to look up for a hidden team)", r.Calls)
	}
}

// The captured upcoming objects (internal/intra/testdata/scale_teams_future.json,
// probe 2026-10-08) go through the decoder, the engine and the mirror as is.
func TestCapturedUpcomingEvaluationsAreMirrored(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	fx := h.fake.fixture
	captured, err := intra.LoadFixture("../intra/testdata")
	if err != nil {
		t.Fatal(err)
	}
	var upcoming []intra.ScaleTeam
	for _, s := range captured.Teams {
		if s.FilledAt == nil {
			upcoming = append(upcoming, s)
		}
	}
	if len(upcoming) != 2 {
		t.Fatalf("captured upcoming evaluations: %d", len(upcoming))
	}
	// Played as "in 3 hours" and "tomorrow", with the user's chunks booked by the first.
	for i := range upcoming {
		upcoming[i].BeginAt = h.now.Add(time.Duration(3+17*i) * time.Hour)
		upcoming[i].EndAt = upcoming[i].BeginAt.Add(upcoming[i].Duration)
	}
	fx.Teams = upcoming
	fx.Chunks = nil
	b := upcoming[0].BeginAt
	fx.Chunks = append(fx.Chunks, intra.Slot{ID: 7000201, UserID: userID, BeginAt: b, EndAt: b.Add(15 * time.Minute),
		Booking: intra.BookingBooked, ScaleTeamID: upcoming[0].ID})

	r, err := h.engine.Sync(ctx, userID)
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Evaluations) != 2 || len(r.Events) != 0 || r.Calls != 3 || r.RecentCall || r.NextIn != IntervalToday {
		t.Errorf("result: evals=%d events=%v calls=%d recent=%v next=%v", len(r.Evaluations), r.Events, r.Calls, r.RecentCall, r.NextIn)
	}
	if n := h.count(`SELECT count(*) FROM evaluations WHERE team_id IS NULL AND project_id IS NULL AND flag_name IS NULL AND final_mark IS NULL AND filled_at IS NULL`); n != 2 {
		t.Errorf("team-less upcoming rows: %d", n)
	}
	if n := h.count(`SELECT count(*) FROM evaluation_participants`); n != 2 {
		t.Errorf("participant rows: %d, want one corrector per evaluation", n)
	}
	if n := h.count(`SELECT count(*) FROM user_evaluations WHERE user_id = $1 AND role = 'corrector' AND cancelled_at IS NULL`, int64(userID)); n != 2 {
		t.Errorf("user's upcoming evaluations as corrector: %d", n)
	}
	if n := h.count(`SELECT count(*) FROM slots WHERE booking = 'booked' AND evaluation_id = $1`, upcoming[0].ID); n != 1 {
		t.Error("the booked chunk should be linked to the captured evaluation")
	}
	if n := h.count(`SELECT count(*) FROM evaluations WHERE raw->>'id' = id::text AND NOT (raw ? 'team')`); n != 2 {
		t.Errorf("raw should keep the captured object without a team key: %d", n)
	}
}

// /v2/users/{id}/scale_teams is asked only while an unfilled evaluation
// began inside the look-behind; its completed object fills in the team, the
// project and the result, and an unfilled object seen later does not blank
// them again.
func TestCompletedObjectFillsInWhatTheUpcomingOneLacks(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	fx := h.fake.fixture
	// The clock will move two hours ahead below; keep the token out of the
	// refresh leeway so the call counts stay those of the lists.
	h.storeTokens("at-0", "rt-0", h.now.Add(48*time.Hour))
	hidden := h.hiddenTeam(0) // in 90 minutes
	fx.Teams = []intra.ScaleTeam{hidden, h.teams[1]}
	if _, err := h.engine.Sync(ctx, userID); err != nil {
		t.Fatal(err)
	}
	noRecent := func(step string) {
		t.Helper()
		seen := len(fx.Calls)
		r, err := h.engine.Sync(ctx, userID)
		if err != nil {
			t.Fatalf("%s: %v", step, err)
		}
		if r.RecentCall || r.Calls != 2 {
			t.Errorf("%s: recent=%v calls=%d, want no recent call", step, r.RecentCall, r.Calls)
		}
		for _, c := range fx.Calls[seen:] {
			if strings.HasPrefix(c, "ScaleTeams(") {
				t.Errorf("%s: /v2/users/{id}/scale_teams was asked: %v", step, fx.Calls[seen:])
			}
		}
	}
	noRecent("nothing has begun yet")

	// Two hours later the evaluation has begun and has no result: the
	// completed list is asked for the look-behind window, and holds nothing
	// yet (the fixture's copy is still unfilled).
	later := h.now.Add(2 * time.Hour)
	h.engine.now = func() time.Time { return later }
	r, err := h.engine.Sync(ctx, userID)
	if err != nil {
		t.Fatal(err)
	}
	if !r.RecentCall || r.Calls != 3 {
		t.Errorf("recent=%v calls=%d, want the completed list asked", r.RecentCall, r.Calls)
	}
	want := fmt.Sprintf("ScaleTeams(%d, %s, %s)", userID, h.now.UTC().Format(time.RFC3339), later.UTC().Format(time.RFC3339))
	if n := len(fx.Calls); n < 2 || fx.Calls[n-2] != want {
		t.Errorf("completed-list call: %v, want %q second to last", fx.Calls, want)
	}
	if n := h.count(`SELECT count(*) FROM evaluations WHERE id = $1 AND filled_at IS NULL AND team_id IS NULL`, hidden.ID); n != 1 {
		t.Error("still unfilled and team-less")
	}

	// The corrector fills the form: the completed object (team, project,
	// mark, flag, visible correcteds) arrives through that list.
	completed := h.teams[0]
	filledAt := completed.BeginAt.Add(40 * time.Minute)
	mark := 100
	completed.FilledAt, completed.FinalMark, completed.FlagName = &filledAt, &mark, "Outstanding project"
	fx.Teams = []intra.ScaleTeam{completed, h.teams[1]}
	r, err = h.engine.Sync(ctx, userID)
	if err != nil {
		t.Fatal(err)
	}
	if !r.RecentCall || len(r.Events) != 0 {
		t.Errorf("recent=%v events=%v", r.RecentCall, r.Events)
	}
	if n := h.count(`SELECT count(*) FROM evaluations WHERE id = $1 AND team_id = $2 AND team_name = $3 AND project_id = $4
		AND filled_at = $5 AND final_mark = 100 AND flag_name = 'Outstanding project'`,
		completed.ID, completed.Team.ID, completed.Team.Name, completed.Team.ProjectID, filledAt); n != 1 {
		t.Error("completed object should fill in team, project and result")
	}
	if n := h.count(`SELECT count(*) FROM evaluation_participants WHERE evaluation_id = $1`, completed.ID); n != len(completed.Participants()) {
		t.Errorf("participants after completion: %d, want %d", n, len(completed.Participants()))
	}

	// Filled now: the completed list is not asked any more.
	noRecent("completed")

	// An unfilled copy showing up again (hidden team, no result) keeps what
	// the completed object brought.
	fx.Teams = []intra.ScaleTeam{hidden, h.teams[1]}
	if _, err := h.engine.Sync(ctx, userID); err != nil {
		t.Fatal(err)
	}
	if n := h.count(`SELECT count(*) FROM evaluations WHERE id = $1 AND team_id = $2 AND project_id = $3
		AND filled_at = $4 AND final_mark = 100 AND flag_name = 'Outstanding project'`,
		completed.ID, completed.Team.ID, completed.Team.ProjectID, filledAt); n != 1 {
		t.Error("an unfilled object must not blank the team, the project or the result")
	}

	// A cancelled evaluation that began recently does not trigger the call either.
	if _, err := h.pool.Exec(ctx, `UPDATE evaluations SET filled_at = NULL, cancelled_at = now() WHERE id = $1`, completed.ID); err != nil {
		t.Fatal(err)
	}
	fx.Teams = []intra.ScaleTeam{h.teams[1]}
	noRecent("cancelled")
}

// The upcoming list has no horizon, so neither has the vanished pass: an
// evaluation 45 days out that disappears is cancelled too.
func TestVanishedEvaluationBeyondTheSlotHorizonIsCancelled(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	fx := h.fake.fixture
	far := h.teams[1]
	far.ID, far.Team.ID = 9900045, 8800045
	far.BeginAt = h.now.Add(45 * 24 * time.Hour)
	far.EndAt = far.BeginAt.Add(far.Duration)
	fx.Teams = []intra.ScaleTeam{h.teams[0], h.teams[1], far}
	if r, err := h.engine.Sync(ctx, userID); err != nil || len(r.Evaluations) != 3 {
		t.Fatalf("first sync: %v %+v", err, r)
	}
	fx.Teams = []intra.ScaleTeam{h.teams[0], h.teams[1]}
	r, err := h.engine.Sync(ctx, userID)
	if err != nil {
		t.Fatal(err)
	}
	if got := kinds(r.Events); got[EvaluationCancelled] != 1 || len(r.Events) != 1 || r.Events[0].EvaluationID != far.ID {
		t.Errorf("events: %+v", r.Events)
	}
	if n := h.count(`SELECT count(*) FROM evaluations WHERE id = $1 AND cancelled_at IS NOT NULL`, far.ID); n != 1 {
		t.Error("the far evaluation should be cancelled")
	}
}

func TestChangesBecomeEvents(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	if _, err := h.engine.Sync(ctx, userID); err != nil {
		t.Fatal(err)
	}
	fx := h.fake.fixture

	// A new booking in three days, evaluation 1 moved by an hour,
	// evaluation 0 (in 90 minutes) gone, and the first free chunk closed.
	extra := fx.Teams[1]
	extra.ID, extra.Team.ID = 9900001, 8800001
	extra.BeginAt = h.now.Add(72 * time.Hour)
	extra.EndAt = extra.BeginAt.Add(extra.Duration)
	moved := h.teams[1]
	moved.BeginAt = moved.BeginAt.Add(time.Hour)
	moved.EndAt = moved.BeginAt.Add(moved.Duration)
	fx.Teams = []intra.ScaleTeam{moved, h.teams[2], extra}
	fx.Chunks = fx.Chunks[1:]

	r, err := h.engine.Sync(ctx, userID)
	if err != nil {
		t.Fatal(err)
	}
	if r.First {
		t.Error("second sync is not a bootstrap")
	}
	got := kinds(r.Events)
	if got[EvaluationCreated] != 1 || got[EvaluationRescheduled] != 1 || got[EvaluationCancelled] != 1 || len(r.Events) != 3 {
		t.Fatalf("events: %+v", r.Events)
	}
	for _, ev := range r.Events {
		switch ev.Kind {
		case EvaluationCreated:
			if ev.EvaluationID != extra.ID || !ev.BeginAt.Equal(extra.BeginAt) {
				t.Errorf("created: %+v", ev)
			}
		case EvaluationRescheduled:
			if ev.EvaluationID != moved.ID || !ev.BeginAt.Equal(moved.BeginAt) || !ev.PreviousBeginAt.Equal(h.teams[1].BeginAt) {
				t.Errorf("rescheduled: %+v (want previous %v)", ev, h.teams[1].BeginAt)
			}
		case EvaluationCancelled:
			if ev.EvaluationID != h.teams[0].ID || ev.Role != roleOf(h.teams[0], userID) {
				t.Errorf("cancelled: %+v", ev)
			}
		}
	}
	if n := h.count(`SELECT count(*) FROM evaluations WHERE cancelled_at IS NOT NULL`); n != 1 {
		t.Errorf("cancelled rows: %d", n)
	}
	if n := h.count(`SELECT count(*) FROM evaluations WHERE id = $1 AND begin_at = $2`, moved.ID, moved.BeginAt); n != 1 {
		t.Error("moved evaluation not updated")
	}
	if n := h.count(`SELECT count(*) FROM slots WHERE deleted_at IS NOT NULL`); n != 1 {
		t.Errorf("closed chunks: %d", n)
	}
	// The past evaluation (ended an hour ago) is untouched by the vanish
	// pass even if it disappeared: it is not upcoming.
	fx.Teams = []intra.ScaleTeam{moved, extra}
	r, err = h.engine.Sync(ctx, userID)
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Events) != 0 {
		t.Errorf("dropping a past evaluation must not produce events: %+v", r.Events)
	}

	// The cancelled evaluation comes back: created again.
	fx.Teams = []intra.ScaleTeam{moved, extra, h.teams[0]}
	r, err = h.engine.Sync(ctx, userID)
	if err != nil {
		t.Fatal(err)
	}
	if got := kinds(r.Events); got[EvaluationCreated] != 1 || len(r.Events) != 1 {
		t.Errorf("re-booked: %+v", r.Events)
	}
	if n := h.count(`SELECT count(*) FROM evaluations WHERE cancelled_at IS NOT NULL`); n != 0 {
		t.Errorf("still cancelled: %d", n)
	}
	if len(h.notifier.results) != 4 {
		t.Errorf("notifier called %d times", len(h.notifier.results))
	}
}

func TestTokenRefresh(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()

	// Expiring within the leeway: refreshed before the first call.
	h.storeTokens("at-0", "rt-0", h.now.Add(2*time.Minute))
	r, err := h.engine.Sync(ctx, userID)
	if err != nil {
		t.Fatal(err)
	}
	if h.fake.refreshCalls != 1 || h.storedAccessToken() != "at-1" {
		t.Errorf("pre-emptive refresh: calls=%d stored=%q", h.fake.refreshCalls, h.storedAccessToken())
	}
	if r.Calls < 3 {
		t.Errorf("calls should include the refresh: %d", r.Calls)
	}

	// The intra revokes the access token behind our back: 401 → refresh → retry.
	h.fake.mu.Lock()
	h.fake.validAccess = "revoked-elsewhere"
	h.fake.mu.Unlock()
	r, err = h.engine.Sync(ctx, userID)
	if err != nil {
		t.Fatal(err)
	}
	if h.fake.refreshCalls != 2 || h.storedAccessToken() != "at-2" || len(r.Evaluations) != 2 {
		t.Errorf("401 path: refreshes=%d stored=%q evals=%d", h.fake.refreshCalls, h.storedAccessToken(), len(r.Evaluations))
	}

	// A transient refresh failure is just a failed sync, nothing is invalidated.
	h.storeTokens("at-2", "rt-2", h.now.Add(time.Minute))
	h.fake.refreshErr = &intra.Error{Kind: intra.KindTransient, Op: "POST /oauth/token"}
	if _, err := h.engine.Sync(ctx, userID); !errors.Is(err, intra.ErrTransient) {
		t.Fatalf("transient refresh: %v", err)
	}
	if st := h.state(); st.PausedReason != nil || st.ConsecutiveFailures != 1 {
		t.Errorf("state after transient refresh failure: %+v", st)
	}

	// The refresh token is dead: paused, invalidated, notified.
	h.storeTokens("at-2", "stale-refresh", h.now.Add(time.Minute))
	_, err = h.engine.Sync(ctx, userID)
	if !errors.Is(err, ErrTokenInvalid) {
		t.Fatalf("dead refresh token: %v", err)
	}
	st := h.state()
	if st.PausedReason == nil || *st.PausedReason != "token_invalid" || st.LeaseUntil != nil {
		t.Errorf("state: %+v", st)
	}
	if row, _ := h.q.GetIntraToken(ctx, userID); row.InvalidSince == nil {
		t.Error("intra_tokens.invalid_since not set")
	}
	last := h.notifier.results[len(h.notifier.results)-1]
	if got := kinds(last.Events); got[TokenInvalid] != 1 {
		t.Errorf("notifier should see the token event: %+v", last.Events)
	}
	// While paused (and invalid) a forced sync fails the same way without
	// touching the intra.
	before := h.fake.refreshCalls
	if _, err := h.engine.Sync(ctx, userID); !errors.Is(err, ErrTokenInvalid) || h.fake.refreshCalls != before {
		t.Errorf("paused user: %v (refreshes %d → %d)", err, before, h.fake.refreshCalls)
	}
}

func TestFailuresBackOffAndLeaveTheMirrorAlone(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	if _, err := h.engine.Sync(ctx, userID); err != nil {
		t.Fatal(err)
	}
	fx := h.fake.fixture

	cases := []struct {
		name    string
		err     error
		wantMin time.Duration
		wantMax time.Duration
	}{
		{"transient", &intra.Error{Kind: intra.KindTransient, Op: "GET /v2/me/slots", Status: 502}, time.Minute, time.Minute},
		{"transient again doubles", &intra.Error{Kind: intra.KindTransient, Op: "GET /v2/me/slots", Status: 502}, 2 * time.Minute, 2 * time.Minute},
		{"rate limited honours Retry-After", &intra.Error{Kind: intra.KindRateLimited, Op: "GET /v2/me/slots", Status: 429, RetryAfter: 3 * time.Minute}, 3 * time.Minute, 3 * time.Minute},
		{"permanent waits an hour", &intra.Error{Kind: intra.KindPermanent, Op: "GET /v2/me/slots", Status: 403}, time.Hour, time.Hour},
	}
	// Meanwhile the fixture drops an evaluation; a failed sync must not
	// cancel it.
	fx.Teams = fx.Teams[1:]
	for i, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fx.FailNext("Slots", tc.err)
			_, err := h.engine.Sync(ctx, userID)
			if err == nil {
				t.Fatal("expected failure")
			}
			st := h.state()
			if st.ConsecutiveFailures != int32(i+1) || st.LastError == nil || st.LeaseUntil != nil {
				t.Errorf("state: %+v", st)
			}
			d := time.Until(st.NextSyncAt)
			if d < tc.wantMin-15*time.Second || d > tc.wantMax+15*time.Second {
				t.Errorf("retry in %v, want %v..%v", d, tc.wantMin, tc.wantMax)
			}
			if n := h.count(`SELECT count(*) FROM evaluations WHERE cancelled_at IS NOT NULL`); n != 0 {
				t.Errorf("a failed sync cancelled %d evaluations", n)
			}
		})
	}
	// Success resets the failure count and now applies the cancellation.
	r, err := h.engine.Sync(ctx, userID)
	if err != nil {
		t.Fatal(err)
	}
	if st := h.state(); st.ConsecutiveFailures != 0 || st.LastError != nil {
		t.Errorf("state after recovery: %+v", st)
	}
	if got := kinds(r.Events); got[EvaluationCancelled] != 1 {
		t.Errorf("recovery events: %+v", r.Events)
	}
}

func TestTruncatedListSkipsTheVanishPass(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	if _, err := h.engine.Sync(ctx, userID); err != nil {
		t.Fatal(err)
	}
	fx := h.fake.fixture
	fx.Teams = fx.Teams[1:]
	fx.Chunks = fx.Chunks[1:]
	fx.Truncated = true
	r, err := h.engine.Sync(ctx, userID)
	if err != nil {
		t.Fatal(err)
	}
	if !r.Truncated || len(r.Events) != 0 {
		t.Errorf("truncated sync: truncated=%v events=%+v", r.Truncated, r.Events)
	}
	if n := h.count(`SELECT count(*) FROM evaluations WHERE cancelled_at IS NOT NULL`); n != 0 {
		t.Errorf("cancelled despite truncation: %d", n)
	}
	if n := h.count(`SELECT count(*) FROM slots WHERE deleted_at IS NOT NULL`); n != 0 {
		t.Errorf("chunks deleted despite truncation: %d", n)
	}
}

func TestNotifierFailureRollsBackTheSync(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	h.notifier.fail = errors.New("planner exploded")
	if _, err := h.engine.Sync(ctx, userID); err == nil {
		t.Fatal("expected the sync to fail")
	}
	if n := h.count(`SELECT count(*) FROM evaluations`); n != 0 {
		t.Errorf("mirror written despite rollback: %d evaluations", n)
	}
	if st := h.state(); st.ConsecutiveFailures != 1 || st.LastSuccessAt != nil {
		t.Errorf("state: %+v", st)
	}
}

func TestUnknownProjectLeavesTheColumnNull(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	fx := h.fake.fixture
	fx.Teams[0].Team.ProjectID = 424242 // not in projects.json → fixture answers 404
	r, err := h.engine.Sync(ctx, userID)
	if err != nil {
		t.Fatal(err)
	}
	if n := h.count(`SELECT count(*) FROM evaluations WHERE id = $1 AND project_id IS NULL`, fx.Teams[0].ID); n != 1 {
		t.Error("evaluation should be stored without a project")
	}
	if n := h.count(`SELECT count(*) FROM evaluations`); n != 2 {
		t.Errorf("evaluations: %d", n)
	}
	if r.Calls < 3 {
		t.Errorf("the lookup should have been attempted: %d calls", r.Calls)
	}
}

func TestNextIntervalAndBackoff(t *testing.T) {
	now := time.Date(2026, 9, 14, 12, 0, 0, 0, time.UTC)
	cases := []struct {
		name string
		at   []time.Duration
		want time.Duration
	}{
		{"nothing", nil, IntervalIdle},
		{"only past", []time.Duration{-time.Hour}, IntervalIdle},
		{"in an hour", []time.Duration{time.Hour}, IntervalSoon},
		{"in 5 hours", []time.Duration{5 * time.Hour}, IntervalToday},
		{"in 3 days", []time.Duration{72 * time.Hour}, IntervalIdle},
		{"mixed", []time.Duration{72 * time.Hour, 5 * time.Hour, -time.Minute}, IntervalToday},
		{"soon wins", []time.Duration{5 * time.Hour, 30 * time.Minute}, IntervalSoon},
	}
	for _, tc := range cases {
		var ts []time.Time
		for _, d := range tc.at {
			ts = append(ts, now.Add(d))
		}
		if got := NextInterval(ts, now); got != tc.want {
			t.Errorf("%s: %v, want %v", tc.name, got, tc.want)
		}
	}

	transient := &intra.Error{Kind: intra.KindTransient}
	for n, want := range map[int32]time.Duration{0: time.Minute, 1: 2 * time.Minute, 3: 8 * time.Minute, 10: time.Hour} {
		if got := Backoff(transient, n); got != want {
			t.Errorf("transient after %d failures: %v, want %v", n, got, want)
		}
	}
	if got := Backoff(&intra.Error{Kind: intra.KindRateLimited, RetryAfter: 10 * time.Second}, 0); got != time.Minute {
		t.Errorf("rate limited floor: %v", got)
	}
	if got := Backoff(&intra.Error{Kind: intra.KindPermanent}, 0); got != time.Hour {
		t.Errorf("permanent: %v", got)
	}
	if got := Backoff(errors.New("db down"), 2); got != 4*time.Minute {
		t.Errorf("unknown error backs off like transient: %v", got)
	}
}

// historyCalls counts the one-time history reads (D) among the fixture's calls.
func historyCalls(calls []string) int {
	n := 0
	for _, c := range calls {
		if strings.HasPrefix(c, "ScaleTeamHistory(") {
			n++
		}
	}
	return n
}

// Every object with a team teaches a (scale, project) pair; an upcoming
// object without a team gets its project from the pairs, at write time or
// later, when the pair is learned — on any row of that scale, any user's,
// without an event.
func TestScaleProjectsAreHarvestedAndFillHiddenTeams(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	fx := h.fake.fixture
	h.storeTokens("at-0", "rt-0", h.now.Add(48*time.Hour)) // the clock moves 2h below; keep the token out of the leeway

	known := h.hiddenTeam(0) // scale 68180: the visible evaluation below carries the same scale
	unknown := h.hiddenTeam(1)
	unknown.ID = 9900002
	unknown.ScaleID, unknown.Scale.ID = unknownScale, unknownScale
	fx.Teams = []intra.ScaleTeam{known, h.teams[1], unknown}

	r, err := h.engine.Sync(ctx, userID)
	if err != nil {
		t.Fatal(err)
	}
	if !r.HarvestCall || len(r.Events) != 0 {
		t.Errorf("first sync: harvest=%v events=%v", r.HarvestCall, r.Events)
	}
	if n := h.count(`SELECT count(*) FROM scale_projects WHERE scale_id = $1 AND project_id = $2`, known.ScaleID, h.teams[1].Team.ProjectID); n != 1 {
		t.Error("the pair of the visible evaluation should be recorded")
	}
	if n := h.count(`SELECT count(*) FROM scale_projects`); n != 1 {
		t.Errorf("scale_projects rows: %d, want 1", n)
	}
	if n := h.count(`SELECT count(*) FROM evaluations WHERE id = $1 AND team_id IS NULL AND project_id = $2`, known.ID, h.teams[1].Team.ProjectID); n != 1 {
		t.Error("the hidden-team evaluation of a known scale should get its project from the pair")
	}
	if n := h.count(`SELECT count(*) FROM evaluations WHERE id = $1 AND team_id IS NULL AND project_id IS NULL`, unknown.ID); n != 1 {
		t.Error("the hidden-team evaluation of an unknown scale stays without project")
	}
	// A row of that scale that belongs to nobody we sync (another user's mirror).
	if _, err := h.pool.Exec(ctx, `INSERT INTO evaluations (id, scale_id, begin_at, duration_seconds, end_at)
		VALUES (9900009, $1, now() + interval '5 days', 900, now() + interval '5 days 15 minutes')`, int64(unknownScale)); err != nil {
		t.Fatal(err)
	}

	// Two hours later `known` has begun without a result, so the completed
	// list (B) is asked; it brings a completed object of the unknown scale.
	later := h.now.Add(2 * time.Hour)
	h.engine.now = func() time.Time { return later }
	done := h.teams[0]
	done.ID = 9900003
	done.ScaleID, done.Scale.ID = unknownScale, unknownScale
	done.Team.ID, done.Team.ProjectID, done.Team.Name = 9900, 1316, "someone's group"
	done.BeginAt = h.now.Add(30 * time.Minute)
	done.EndAt = done.BeginAt.Add(done.Duration)
	filledAt := done.BeginAt.Add(20 * time.Minute)
	mark := 100
	done.FilledAt, done.FinalMark, done.FlagName = &filledAt, &mark, "Ok"
	fx.Teams = []intra.ScaleTeam{known, h.teams[1], unknown, done}

	r, err = h.engine.Sync(ctx, userID)
	if err != nil {
		t.Fatal(err)
	}
	if !r.RecentCall || r.HarvestCall || len(r.Events) != 0 {
		t.Errorf("second sync: recent=%v harvest=%v events=%v", r.RecentCall, r.HarvestCall, r.Events)
	}
	if n := h.count(`SELECT count(*) FROM scale_projects WHERE scale_id = $1 AND project_id = 1316`, int64(unknownScale)); n != 1 {
		t.Error("the completed object's pair should be recorded")
	}
	for _, id := range []int64{unknown.ID, 9900009} {
		if n := h.count(`SELECT count(*) FROM evaluations WHERE id = $1 AND project_id = 1316`, id); n != 1 {
			t.Errorf("evaluation %d of the newly learned scale should be backfilled", id)
		}
	}
	if n := h.count(`SELECT count(*) FROM evaluations WHERE id = $1 AND project_id = $2`, known.ID, h.teams[1].Team.ProjectID); n != 1 {
		t.Error("a backfill must not touch rows of other scales")
	}
	if n := historyCalls(fx.Calls); n != 1 {
		t.Errorf("history reads: %d, want exactly one across the syncs", n)
	}
	if len(h.notifier.results) != 2 {
		t.Fatalf("notifier results: %d", len(h.notifier.results))
	}
	for _, res := range h.notifier.results {
		if len(res.Events) != 0 {
			t.Errorf("backfill must not produce events: %+v", res.Events)
		}
	}
}

// The completed history is read once per user — the first sync of a new
// user, or the next sync of an existing user whose sync_states row has
// scales_harvested_at NULL after the migration — and only its pairs are
// kept: the old evaluations are not mirrored.
func TestHistoryIsHarvestedOnceAndNotMirrored(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	fx := h.fake.fixture
	captured, err := intra.LoadFixture("../intra/testdata")
	if err != nil {
		t.Fatal(err)
	}
	// The whole capture: 42 completed evaluations (13 scales, 9 projects)
	// plus the 2 upcoming hidden-team ones, played as tomorrow.
	teams := captured.Teams
	pairs, projects := map[int64]int64{}, map[int64]bool{}
	upcoming := 0
	for i := range teams {
		if teams[i].FilledAt == nil {
			teams[i].BeginAt = h.now.Add(time.Duration(24+upcoming) * time.Hour)
			teams[i].EndAt = teams[i].BeginAt.Add(teams[i].Duration)
			upcoming++
			continue
		}
		pairs[teams[i].ScaleID] = teams[i].Team.ProjectID
		projects[teams[i].Team.ProjectID] = true
	}
	if upcoming != 2 || len(pairs) != 13 {
		t.Fatalf("capture: %d upcoming, %d pairs", upcoming, len(pairs))
	}
	fx.Teams = teams
	fx.Chunks = nil

	// A failed history read is not the sync's failure: the mirror is written
	// from A·C, the marker stays unset, and the read is tried again a day
	// later (TestFailedHistoryReadIsNotTheSyncsFailure has the details).
	fx.FailNext("ScaleTeamHistory", &intra.Error{Kind: intra.KindTransient, Op: "GET", Status: 502})
	r, err := h.engine.Sync(ctx, userID)
	if err != nil {
		t.Fatalf("a failed history read must not fail the sync: %v", err)
	}
	if !r.HarvestCall || r.Calls != 3 || len(r.Evaluations) != 2 {
		t.Errorf("failed-harvest sync: harvest=%v calls=%d evals=%d", r.HarvestCall, r.Calls, len(r.Evaluations))
	}
	if st := h.state(); st.ScalesHarvestedAt != nil || st.ScalesHarvestAttemptedAt == nil || st.LastSuccessAt == nil {
		t.Errorf("a failed harvest must leave the marker unset, the attempt on record and the sync a success: %+v", st)
	}
	if n := h.count(`SELECT count(*) FROM scale_projects`); n != 0 {
		t.Errorf("scale_projects after the failed read: %d", n)
	}
	if n := h.count(`SELECT count(*) FROM evaluations`); n != 2 {
		t.Errorf("evaluations after the failed read: %d, want the 2 upcoming", n)
	}
	h.backdateHarvestAttempt(25 * time.Hour)

	r, err = h.engine.Sync(ctx, userID)
	if err != nil {
		t.Fatal(err)
	}
	if !r.HarvestCall || r.Calls != 3+len(projects) || len(r.Evaluations) != 2 || len(r.Events) != 0 {
		t.Errorf("harvest sync: harvest=%v calls=%d (want %d) evals=%d events=%v", r.HarvestCall, r.Calls, 3+len(projects), len(r.Evaluations), r.Events)
	}
	if n := h.count(`SELECT count(*) FROM scale_projects`); n != len(pairs) {
		t.Errorf("scale_projects rows: %d, want %d", n, len(pairs))
	}
	for sid, pid := range pairs {
		if n := h.count(`SELECT count(*) FROM scale_projects WHERE scale_id = $1 AND project_id = $2`, sid, pid); n != 1 {
			t.Errorf("pair %d → %d missing", sid, pid)
		}
	}
	if n := h.count(`SELECT count(*) FROM evaluations`); n != 2 {
		t.Errorf("evaluations: %d, want the 2 upcoming only (history is not mirrored)", n)
	}
	// The captured upcoming scales (67240, 65851) were never completed: still unknown.
	if n := h.count(`SELECT count(*) FROM evaluations WHERE project_id IS NULL`); n != 2 {
		t.Errorf("upcoming rows without project: %d, want 2", n)
	}
	if n := h.count(`SELECT count(*) FROM projects`); n != len(projects) {
		t.Errorf("projects rows: %d, want %d (the pairs' projects are looked up)", n, len(projects))
	}
	st := h.state()
	if st.ScalesHarvestedAt == nil || st.LastSuccessAt == nil {
		t.Fatalf("state after the harvest: %+v", st)
	}

	// Next sync: no history read.
	r, err = h.engine.Sync(ctx, userID)
	if err != nil {
		t.Fatal(err)
	}
	if r.HarvestCall || r.Calls != 2 || historyCalls(fx.Calls) != 2 {
		t.Errorf("second sync: harvest=%v calls=%d history reads so far=%d (want 2: the failed one and the done one)", r.HarvestCall, r.Calls, historyCalls(fx.Calls))
	}

	// An existing user after the migrations: both columns are NULL although
	// the user has been synced before; the next sync harvests, quietly.
	if _, err := h.pool.Exec(ctx, `UPDATE sync_states SET scales_harvested_at = NULL, scales_harvest_attempted_at = NULL WHERE user_id = $1`, int64(userID)); err != nil {
		t.Fatal(err)
	}
	r, err = h.engine.Sync(ctx, userID)
	if err != nil {
		t.Fatal(err)
	}
	if !r.HarvestCall || r.First || r.Calls != 3 || len(r.Events) != 0 {
		t.Errorf("existing-user harvest: harvest=%v first=%v calls=%d events=%v", r.HarvestCall, r.First, r.Calls, r.Events)
	}
	if st := h.state(); st.ScalesHarvestedAt == nil {
		t.Error("harvest marker should be set again")
	}
	if n := h.count(`SELECT count(*) FROM scale_projects WHERE last_seen_at > first_seen_at`); n != len(pairs) {
		t.Errorf("a second sighting refreshes last_seen_at: %d rows, want %d", n, len(pairs))
	}
}

// The history read (D) is a nicety: when it fails the sync still goes
// through on A·C — the upcoming evaluations, the slots, the pairs A's
// visible teams carry — with the attempt on record and the marker unset.
// The read is not tried again within the retry interval; a day later it is,
// whatever kind of failure it was, and the marker is set once it succeeds.
func TestFailedHistoryReadIsNotTheSyncsFailure(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	fx := h.fake.fixture
	logs := h.captureLogs()
	// The harness teams share one scale and one project: A's visible
	// objects teach the pair even without the history.
	projects := map[int64]bool{}
	for _, tm := range h.teams {
		projects[tm.Team.ProjectID] = true
	}

	fx.FailNext("ScaleTeamHistory", &intra.Error{Kind: intra.KindTransient, Op: "GET /v2/users/100001/scale_teams", Status: 502})
	r, err := h.engine.Sync(ctx, userID)
	if err != nil {
		t.Fatalf("a failed history read must not fail the sync: %v", err)
	}
	// A, C, the failed D, and the project lookups of A's objects.
	if !r.HarvestCall || r.Calls != 3+len(projects) || len(r.Evaluations) != 2 || len(r.Slots) != 6 || !r.First || len(r.Events) != 0 {
		t.Errorf("result: harvest=%v calls=%d evals=%d slots=%d first=%v events=%v", r.HarvestCall, r.Calls, len(r.Evaluations), len(r.Slots), r.First, r.Events)
	}
	if n := h.count(`SELECT count(*) FROM evaluations WHERE cancelled_at IS NULL`); n != 2 {
		t.Errorf("evaluations: %d", n)
	}
	if n := h.count(`SELECT count(*) FROM slots WHERE deleted_at IS NULL`); n != 6 {
		t.Errorf("slots: %d", n)
	}
	if n := h.count(`SELECT count(*) FROM scale_projects`); n != 1 {
		t.Errorf("scale_projects (from A's visible teams): %d, want 1", n)
	}
	st := h.state()
	if st.LastSuccessAt == nil || st.ConsecutiveFailures != 0 || st.LastError != nil || st.LeaseUntil != nil {
		t.Errorf("the sync should be recorded as a success: %+v", st)
	}
	if st.ScalesHarvestedAt != nil || st.ScalesHarvestAttemptedAt == nil {
		t.Errorf("marker unset, attempt on record: harvested=%v attempted=%v", st.ScalesHarvestedAt, st.ScalesHarvestAttemptedAt)
	}
	if out := logs.String(); !strings.Contains(out, "scale team history failed") || !strings.Contains(out, "user_id=100001") || !strings.Contains(out, "HTTP 502") {
		t.Errorf("a warning with user_id and err is expected, got:\n%s", out)
	}
	if len(h.notifier.results) != 1 {
		t.Errorf("notifier results: %d", len(h.notifier.results))
	}

	// Within the retry interval the history is not asked again: the sync
	// costs its usual two calls.
	r, err = h.engine.Sync(ctx, userID)
	if err != nil {
		t.Fatal(err)
	}
	if r.HarvestCall || r.Calls != 2 || historyCalls(fx.Calls) != 1 {
		t.Errorf("within a day: harvest=%v calls=%d history reads=%d", r.HarvestCall, r.Calls, historyCalls(fx.Calls))
	}

	// A day later it is asked again. A permanent failure — the intra
	// refusing, a page that is not JSON — is postponed the same way, and
	// the attempt moves forward.
	h.backdateHarvestAttempt(25 * time.Hour)
	before := h.state().ScalesHarvestAttemptedAt
	fx.FailNext("ScaleTeamHistory", &intra.Error{Kind: intra.KindPermanent, Op: "GET /v2/users/100001/scale_teams", Status: 403})
	r, err = h.engine.Sync(ctx, userID)
	if err != nil {
		t.Fatalf("a permanent history failure must not fail the sync either: %v", err)
	}
	if !r.HarvestCall || r.Calls != 3 || historyCalls(fx.Calls) != 2 {
		t.Errorf("a day later: harvest=%v calls=%d history reads=%d", r.HarvestCall, r.Calls, historyCalls(fx.Calls))
	}
	if st := h.state(); st.ScalesHarvestedAt != nil || st.ScalesHarvestAttemptedAt == nil || !st.ScalesHarvestAttemptedAt.After(*before) || st.ConsecutiveFailures != 0 {
		t.Errorf("after the second failure: %+v (previous attempt %v)", st, before)
	}
	r, err = h.engine.Sync(ctx, userID)
	if err != nil || r.HarvestCall || historyCalls(fx.Calls) != 2 {
		t.Errorf("right after: err=%v harvest=%v history reads=%d", err, r.HarvestCall, historyCalls(fx.Calls))
	}

	// Another day, and it goes through: the marker is set, and from then on
	// the history is never asked again.
	h.backdateHarvestAttempt(25 * time.Hour)
	r, err = h.engine.Sync(ctx, userID)
	if err != nil {
		t.Fatal(err)
	}
	if !r.HarvestCall || r.Calls != 3 || historyCalls(fx.Calls) != 3 {
		t.Errorf("retry: harvest=%v calls=%d history reads=%d", r.HarvestCall, r.Calls, historyCalls(fx.Calls))
	}
	if st := h.state(); st.ScalesHarvestedAt == nil {
		t.Errorf("a read that went through should set the marker: %+v", st)
	}
	r, err = h.engine.Sync(ctx, userID)
	if err != nil || r.HarvestCall || r.Calls != 2 || historyCalls(fx.Calls) != 3 {
		t.Errorf("after the harvest: err=%v harvest=%v calls=%d history reads=%d", err, r.HarvestCall, r.Calls, historyCalls(fx.Calls))
	}
}

// Objects the harvest cannot use — a hidden team, no team, no scale — are
// skipped one by one (the lenient decoder), the pairs around them are
// harvested and the marker is set: one odd old object must not keep a user
// from ever being harvested. Objects without begin_at or a duration are
// fine, the history is not mirrored.
func TestHistoryObjectsWithoutAPairAreSkipped(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	fx := h.fake.fixture
	logs := h.captureLogs()
	fx.History = []json.RawMessage{
		json.RawMessage(`{"id": 1, "begin_at": "2025-01-01T00:00:00.000Z", "scale": {"id": 77001, "duration": 1800}, "team": {"id": 1, "project_id": 1316}}`),
		json.RawMessage(`{"id": 2, "begin_at": "2025-01-02T00:00:00.000Z", "scale": {"id": 77002, "duration": 1800}, "team": "invisible"}`),
		json.RawMessage(`{"id": 3, "begin_at": "2025-01-03T00:00:00.000Z", "scale": {"id": 77003, "duration": 1800}}`),
		json.RawMessage(`{"id": 4, "begin_at": "2025-01-04T00:00:00.000Z", "team": {"id": 4, "project_id": 1316}}`),
		json.RawMessage(`{"id": 5, "begin_at": null, "scale": {"id": 77005}, "team": {"id": 5, "project_id": 1314}}`),
	}

	r, err := h.engine.Sync(ctx, userID)
	if err != nil {
		t.Fatalf("odd history objects must not fail the sync: %v", err)
	}
	if !r.HarvestCall || len(r.Evaluations) != 2 || len(r.Slots) != 6 {
		t.Errorf("result: harvest=%v evals=%d slots=%d", r.HarvestCall, len(r.Evaluations), len(r.Slots))
	}
	for sid, pid := range map[int64]int64{77001: 1316, 77005: 1314} {
		if n := h.count(`SELECT count(*) FROM scale_projects WHERE scale_id = $1 AND project_id = $2`, sid, pid); n != 1 {
			t.Errorf("pair %d → %d should be harvested", sid, pid)
		}
	}
	for _, sid := range []int64{77002, 77003} {
		if n := h.count(`SELECT count(*) FROM scale_projects WHERE scale_id = $1`, sid); n != 0 {
			t.Errorf("scale %d had no usable pair and must not be in the table", sid)
		}
	}
	st := h.state()
	if st.ScalesHarvestedAt == nil || st.ScalesHarvestAttemptedAt == nil || st.LastSuccessAt == nil {
		t.Errorf("a read that skipped objects still counts as done: %+v", st)
	}
	if out := logs.String(); !strings.Contains(out, "skipped=3") || !strings.Contains(out, "user_id=100001") {
		t.Errorf("the skipped count should be logged with the user, got:\n%s", out)
	}
	if r, err := h.engine.Sync(ctx, userID); err != nil || r.HarvestCall || historyCalls(fx.Calls) != 1 {
		t.Errorf("next sync: err=%v harvest=%v history reads=%d", err, r.HarvestCall, historyCalls(fx.Calls))
	}
}
