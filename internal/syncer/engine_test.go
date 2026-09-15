package syncer

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/jihoon42/slot-reminder-server/internal/auth"
	"github.com/jihoon42/slot-reminder-server/internal/dbgen"
	"github.com/jihoon42/slot-reminder-server/internal/intra"
	"github.com/jihoon42/slot-reminder-server/internal/store"
	"github.com/jihoon42/slot-reminder-server/internal/testdb"
)

const userID = 100001 // the fixture user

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

type unauthorizedSource struct{}

func (unauthorizedSource) err() error {
	return &intra.Error{Kind: intra.KindUnauthorized, Op: "GET", Status: 401}
}
func (u unauthorizedSource) Me(context.Context) (intra.Me, error) { return intra.Me{}, u.err() }
func (u unauthorizedSource) ScaleTeams(context.Context, int64, time.Time, time.Time) (intra.List[intra.ScaleTeam], error) {
	return intra.List[intra.ScaleTeam]{}, u.err()
}
func (u unauthorizedSource) Slots(context.Context, time.Time, time.Time) (intra.List[intra.Slot], error) {
	return intra.List[intra.Slot]{}, u.err()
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

	// Three evaluations the user takes part in: one in 90 minutes, one in two
	// days, one that ended an hour ago (still inside the look-behind).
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
	if !r.First || len(r.Events) != 0 || len(r.Evaluations) != 3 || len(r.Slots) != 6 || r.Truncated {
		t.Errorf("result: first=%v events=%v evals=%d slots=%d", r.First, r.Events, len(r.Evaluations), len(r.Slots))
	}
	if r.NextIn != IntervalSoon {
		t.Errorf("next interval %v, want %v (evaluation in 90 minutes)", r.NextIn, IntervalSoon)
	}
	// Two list calls plus one project lookup per distinct project.
	projects := map[int64]bool{}
	for _, tm := range h.teams {
		projects[tm.Team.ProjectID] = true
	}
	if r.Calls != 2+len(projects) {
		t.Errorf("calls %d, want %d", r.Calls, 2+len(projects))
	}

	if n := h.count(`SELECT count(*) FROM evaluations`); n != 3 {
		t.Errorf("evaluations: %d", n)
	}
	if n := h.count(`SELECT count(*) FROM evaluations WHERE project_id IS NULL`); n != 0 {
		t.Errorf("evaluations without project: %d", n)
	}
	if n := h.count(`SELECT count(*) FROM projects`); n != len(projects) {
		t.Errorf("projects: %d", n)
	}
	if n := h.count(`SELECT count(*) FROM evaluation_participants WHERE intra_user_id = $1`, int64(userID)); n != 3 {
		t.Errorf("participant rows for the user: %d", n)
	}
	if n := h.count(`SELECT count(*) FROM evaluation_participants ep JOIN intra_users iu ON iu.id = ep.intra_user_id`); n < 6 {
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
	if r.First || len(r.Events) != 0 || r.Calls != 2 {
		t.Errorf("second sync: first=%v events=%v calls=%d", r.First, r.Events, r.Calls)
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
	if h.fake.refreshCalls != 2 || h.storedAccessToken() != "at-2" || len(r.Evaluations) != 3 {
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
	if n := h.count(`SELECT count(*) FROM evaluations`); n != 3 {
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
