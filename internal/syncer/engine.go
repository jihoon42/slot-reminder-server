package syncer

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/jihoon42/slot-reminder-server/internal/dbgen"
	"github.com/jihoon42/slot-reminder-server/internal/intra"
	"github.com/jihoon42/slot-reminder-server/internal/store"
)

// Intra is what the engine needs from internal/intra.
type Intra interface {
	Refresh(ctx context.Context, refreshToken string) (intra.Token, error)
	WithToken(accessToken string) intra.Source
}

// Cipher decrypts the stored tokens and encrypts rotated ones
// (*auth.TokenCipher).
type Cipher interface {
	Encrypt(userID int64, plaintext string) (ciphertext []byte, version uint8, err error)
	Decrypt(userID int64, version uint8, ciphertext []byte) (string, error)
}

// Notifier turns what a sync found into notification rows (notify.Plan,
// architecture.md §5.3). It runs inside the sync's transaction, after the
// mirror has been written, with a transaction-bound Queries; on the
// token-invalid path it runs outside any transaction.
type Notifier interface {
	AfterSync(ctx context.Context, q *dbgen.Queries, r *Result) error
}

// NopNotifier plans nothing.
type NopNotifier struct{}

func (NopNotifier) AfterSync(context.Context, *dbgen.Queries, *Result) error { return nil }

// EventKind is what changed for the user since the previous sync.
type EventKind string

const (
	EvaluationCreated     EventKind = "evaluation_created"
	EvaluationCancelled   EventKind = "evaluation_cancelled"
	EvaluationRescheduled EventKind = "evaluation_rescheduled"
	TokenInvalid          EventKind = "token_invalid"
)

// Event is one change. Role is the user's own role in the evaluation.
type Event struct {
	Kind            EventKind
	EvaluationID    int64
	Role            intra.Role
	BeginAt         time.Time
	PreviousBeginAt time.Time // EvaluationRescheduled only
}

// Result is what one sync observed and did.
type Result struct {
	UserID int64
	// First is true when the user had never been synced successfully: the
	// mirror is being bootstrapped, so nothing counts as "new".
	First       bool
	Evaluations []intra.ScaleTeam // the upcoming list, plus the recent completed ones when they were asked for
	Slots       []intra.Slot
	Events      []Event
	Calls       int  // intra calls made, for the budget log
	RecentCall  bool // /v2/users/{id}/scale_teams was asked (an unfilled evaluation had begun recently)
	Truncated   bool
	NextIn      time.Duration
	Duration    time.Duration
}

// ErrTokenInvalid means the intra rejected the refresh token (or none is
// stored): the sync is paused until the user logs in again.
var ErrTokenInvalid = errors.New("syncer: intra token invalid, login required")

// Options tunes the engine. Zero values take the defaults below.
type Options struct {
	SlotHorizonDays int           // /v2/me/slots window: [now, now+days)
	EvalLookBehind  time.Duration // /v2/users/{id}/scale_teams window: [now-this, now), asked only while an evaluation that began in it is unfilled
	RefreshLeeway   time.Duration // refresh when the access token expires within this
	VanishMargin    time.Duration // evaluations beginning within this after the sync started are never cancelled
	Notifier        Notifier
	Logger          *slog.Logger
}

const (
	DefaultSlotHorizonDays = 30
	DefaultEvalLookBehind  = 2 * time.Hour
	DefaultRefreshLeeway   = 5 * time.Minute
	DefaultVanishMargin    = 2 * time.Minute
)

// Engine syncs one user at a time per call; calls for different users may
// run concurrently. The scheduler guarantees one call per user at a time
// (the lease), which is what keeps token refreshes from racing.
type Engine struct {
	pool   *store.Pool
	q      *dbgen.Queries
	intra  Intra
	cipher Cipher
	o      Options
	log    *slog.Logger
	now    func() time.Time

	mu       sync.Mutex
	projects map[int64]struct{} // project ids known to be in the projects table
}

// New wires an engine.
func New(pool *store.Pool, ic Intra, cipher Cipher, o Options) *Engine {
	if o.SlotHorizonDays <= 0 {
		o.SlotHorizonDays = DefaultSlotHorizonDays
	}
	if o.EvalLookBehind <= 0 {
		o.EvalLookBehind = DefaultEvalLookBehind
	}
	if o.RefreshLeeway <= 0 {
		o.RefreshLeeway = DefaultRefreshLeeway
	}
	if o.VanishMargin <= 0 {
		o.VanishMargin = DefaultVanishMargin
	}
	if o.Notifier == nil {
		o.Notifier = NopNotifier{}
	}
	if o.Logger == nil {
		o.Logger = slog.Default()
	}
	return &Engine{pool: pool, q: dbgen.New(pool), intra: ic, cipher: cipher, o: o, log: o.Logger,
		now: time.Now, projects: map[int64]struct{}{}}
}

// Sync runs one full sync for a user whose lease the caller holds, and
// records the outcome in sync_states either way. The returned error is the
// failure the state now carries (nil on success).
func (e *Engine) Sync(ctx context.Context, userID int64) (*Result, error) {
	start := e.now()
	r := &Result{UserID: userID}
	state, err := e.q.GetSyncState(ctx, userID)
	if err != nil {
		return r, fmt.Errorf("sync state: %w", err)
	}
	r.First = state.LastSuccessAt == nil

	err = e.run(ctx, userID, r, start)
	r.Duration = e.now().Sub(start)
	if err != nil {
		paused := errors.Is(err, ErrTokenInvalid)
		retry := Backoff(err, state.ConsecutiveFailures)
		if paused {
			retry = backoffMax
			r.Events = append(r.Events, Event{Kind: TokenInvalid})
			if nerr := e.o.Notifier.AfterSync(ctx, e.q, r); nerr != nil {
				e.log.Error("sync: notifier after token invalidation", "user_id", userID, "err", nerr)
			}
		}
		if ferr := e.q.FinishSyncFailed(ctx, dbgen.FinishSyncFailedParams{
			UserID: userID, Error: truncate(err.Error(), 500), RetryInSeconds: int32(retry / time.Second), Pause: paused,
		}); ferr != nil {
			e.log.Error("sync: record failure", "user_id", userID, "err", ferr)
		}
		e.log.Warn("sync failed", "user_id", userID, "err", err, "calls", r.Calls,
			"retry_in", retry, "paused", paused, "duration_ms", r.Duration.Milliseconds())
		return r, err
	}
	if ferr := e.q.FinishSyncOK(ctx, dbgen.FinishSyncOKParams{UserID: userID, NextInSeconds: int32(r.NextIn / time.Second)}); ferr != nil {
		e.log.Error("sync: record success", "user_id", userID, "err", ferr)
		return r, fmt.Errorf("record success: %w", ferr)
	}
	e.log.Info("sync", "user_id", userID, "calls", r.Calls, "evaluations", len(r.Evaluations), "slots", len(r.Slots),
		"events", len(r.Events), "first", r.First, "recent_call", r.RecentCall, "truncated", r.Truncated,
		"next_in", r.NextIn, "duration_ms", r.Duration.Milliseconds())
	return r, nil
}

// creds is the user's live token pair while a sync runs.
type creds struct {
	access, refresh string
	expiresAt       time.Time
	refreshed       bool
}

func (e *Engine) run(ctx context.Context, userID int64, r *Result, start time.Time) error {
	c, err := e.loadCreds(ctx, userID)
	if err != nil {
		return err
	}
	if c.expiresAt.Sub(e.now()) < e.o.RefreshLeeway {
		if err := e.refresh(ctx, userID, c, r); err != nil {
			return err
		}
	}

	now := e.now()
	slotFrom, slotTo := now, now.Add(time.Duration(e.o.SlotHorizonDays)*24*time.Hour)

	// A. The upcoming evaluations, both roles, no horizon: the only list
	// that has them (probe 2026-10-08). The vanished pass below judges by it.
	upcoming, err := withRetry(ctx, e, userID, c, r, func(src intra.Source) (intra.List[intra.ScaleTeam], error) {
		return src.UpcomingScaleTeams(ctx)
	})
	if err != nil {
		return fmt.Errorf("upcoming scale teams: %w", err)
	}
	// B. The completed ones, only while the mirror holds an evaluation that
	// began inside the look-behind and has no result yet: the completed
	// object carries the team, the mark and the flag that the upcoming one
	// lacks. Most syncs skip this call (data-model.md §5, budget).
	recentFrom, recentTo := now.Add(-e.o.EvalLookBehind), now
	var recent intra.List[intra.ScaleTeam]
	unfilled, err := e.q.CountUnfilledEvaluations(ctx, dbgen.CountUnfilledEvaluationsParams{UserID: userID, FromTs: recentFrom, ToTs: recentTo})
	if err != nil {
		return fmt.Errorf("unfilled evaluations: %w", err)
	}
	if unfilled > 0 {
		r.RecentCall = true
		recent, err = withRetry(ctx, e, userID, c, r, func(src intra.Source) (intra.List[intra.ScaleTeam], error) {
			return src.ScaleTeams(ctx, userID, recentFrom, recentTo)
		})
		if err != nil {
			return fmt.Errorf("recent scale teams: %w", err)
		}
	}
	// C. The slots.
	slots, err := withRetry(ctx, e, userID, c, r, func(src intra.Source) (intra.List[intra.Slot], error) {
		return src.Slots(ctx, slotFrom, slotTo)
	})
	if err != nil {
		return fmt.Errorf("slots: %w", err)
	}
	// Upcoming first, completed last: an evaluation the intra filled between
	// the two calls is written twice and the completed object wins.
	teams := intra.List[intra.ScaleTeam]{Truncated: upcoming.Truncated}
	teams.Items = append(append(make([]intra.ScaleTeam, 0, len(upcoming.Items)+len(recent.Items)), upcoming.Items...), recent.Items...)
	r.Evaluations, r.Slots = teams.Items, slots.Items
	r.Truncated = teams.Truncated || slots.Truncated
	if r.Truncated {
		e.log.Warn("sync: intra list truncated, skipping the vanished pass", "user_id", userID,
			"evaluations", teams.Truncated, "slots", slots.Truncated)
	}

	resolved := e.resolveProjects(ctx, e.intra.WithToken(c.access), teams.Items, r)

	if err := e.pool.Tx(ctx, func(tx pgx.Tx) error {
		q := e.q.WithTx(tx)
		if err := e.writeEvaluations(ctx, q, userID, r, teams, resolved, start); err != nil {
			return err
		}
		if err := e.writeSlots(ctx, q, userID, r, slots, slotFrom, slotTo); err != nil {
			return err
		}
		return e.o.Notifier.AfterSync(ctx, q, r)
	}); err != nil {
		return fmt.Errorf("write mirror: %w", err)
	}

	var instants []time.Time
	for _, t := range teams.Items {
		instants = append(instants, t.BeginAt)
	}
	for _, s := range slots.Items {
		if s.Booking == intra.BookingFree {
			instants = append(instants, s.BeginAt)
		}
	}
	r.NextIn = NextInterval(instants, e.now())
	return nil
}

// ---------------------------------------------------------------- tokens

func (e *Engine) loadCreds(ctx context.Context, userID int64) (*creds, error) {
	row, err := e.q.GetIntraToken(ctx, userID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, fmt.Errorf("%w: no tokens stored", ErrTokenInvalid)
	}
	if err != nil {
		return nil, fmt.Errorf("load tokens: %w", err)
	}
	if row.InvalidSince != nil {
		return nil, fmt.Errorf("%w: invalid since %s", ErrTokenInvalid, row.InvalidSince.Format(time.RFC3339))
	}
	access, err := e.cipher.Decrypt(userID, uint8(row.KeyVersion), row.AccessTokenEnc)
	if err != nil {
		return nil, &intra.Error{Kind: intra.KindPermanent, Op: "decrypt access token", Err: err}
	}
	refresh, err := e.cipher.Decrypt(userID, uint8(row.KeyVersion), row.RefreshTokenEnc)
	if err != nil {
		return nil, &intra.Error{Kind: intra.KindPermanent, Op: "decrypt refresh token", Err: err}
	}
	return &creds{access: access, refresh: refresh, expiresAt: row.AccessTokenExpiresAt}, nil
}

// refresh rotates the token pair and stores the new one before it is used:
// the intra invalidates the old access token at once and the old refresh
// token is single-use, so a pair that is not persisted is a pair lost.
func (e *Engine) refresh(ctx context.Context, userID int64, c *creds, r *Result) error {
	r.Calls++
	tok, err := e.intra.Refresh(ctx, c.refresh)
	if errors.Is(err, intra.ErrInvalidGrant) {
		e.invalidate(ctx, userID)
		return fmt.Errorf("%w: %v", ErrTokenInvalid, err)
	}
	if err != nil {
		return fmt.Errorf("refresh: %w", err)
	}
	if err := e.storeToken(ctx, userID, tok); err != nil {
		// The intra has already rotated: without the new pair on disk the
		// user cannot be synced again. Say so rather than pretend.
		e.log.Error("sync: rotated token could not be stored, user must log in again", "user_id", userID, "err", err)
		e.invalidate(ctx, userID)
		return fmt.Errorf("%w: storing rotated token: %v", ErrTokenInvalid, err)
	}
	c.access, c.refresh, c.expiresAt, c.refreshed = tok.AccessToken, tok.RefreshToken, tok.ExpiresAt, true
	return nil
}

func (e *Engine) storeToken(ctx context.Context, userID int64, tok intra.Token) error {
	accessEnc, version, err := e.cipher.Encrypt(userID, tok.AccessToken)
	if err != nil {
		return err
	}
	refreshEnc, _, err := e.cipher.Encrypt(userID, tok.RefreshToken)
	if err != nil {
		return err
	}
	params := dbgen.UpsertIntraTokenParams{UserID: userID, AccessTokenEnc: accessEnc, RefreshTokenEnc: refreshEnc,
		KeyVersion: int16(version), Scope: tok.Scope, AccessTokenExpiresAt: tok.ExpiresAt}
	for attempt := 0; ; attempt++ {
		err = e.q.UpsertIntraToken(ctx, params)
		if err == nil || attempt == 2 || ctx.Err() != nil {
			return err
		}
		time.Sleep(time.Duration(attempt+1) * 200 * time.Millisecond)
	}
}

func (e *Engine) invalidate(ctx context.Context, userID int64) {
	if err := e.q.MarkIntraTokenInvalid(ctx, userID); err != nil {
		e.log.Error("sync: mark token invalid", "user_id", userID, "err", err)
	}
}

// withRetry runs one intra call and, on a 401, refreshes the token once and
// tries again.
func withRetry[T any](ctx context.Context, e *Engine, userID int64, c *creds, r *Result, call func(intra.Source) (T, error)) (T, error) {
	r.Calls++
	v, err := call(e.intra.WithToken(c.access))
	if errors.Is(err, intra.ErrUnauthorized) && !c.refreshed {
		if rerr := e.refresh(ctx, userID, c, r); rerr != nil {
			var zero T
			return zero, rerr
		}
		r.Calls++
		v, err = call(e.intra.WithToken(c.access))
	}
	return v, err
}

// ---------------------------------------------------------------- projects

// resolveProjects makes sure every project an evaluation refers to has a
// row, looking unknown ones up on the intra (one call each, remembered for
// the process's lifetime). Lookups that fail leave project_id NULL for now.
func (e *Engine) resolveProjects(ctx context.Context, src intra.Source, teams []intra.ScaleTeam, r *Result) map[int64]intra.Project {
	fetched := map[int64]intra.Project{}
	var unknown []int64
	e.mu.Lock()
	for _, t := range teams {
		id := t.Team.ProjectID
		if id == 0 {
			continue
		}
		if _, ok := e.projects[id]; !ok {
			unknown = append(unknown, id)
		}
	}
	e.mu.Unlock()
	if len(unknown) == 0 {
		return fetched
	}
	known, err := e.q.ListKnownProjectIDs(ctx, unknown)
	if err != nil {
		e.log.Warn("sync: list known projects", "err", err)
	}
	e.mu.Lock()
	for _, id := range known {
		e.projects[id] = struct{}{}
	}
	e.mu.Unlock()
	seen := map[int64]bool{}
	for _, id := range unknown {
		e.mu.Lock()
		_, ok := e.projects[id]
		e.mu.Unlock()
		if ok || seen[id] {
			continue
		}
		seen[id] = true
		r.Calls++
		p, err := src.Project(ctx, id)
		if err != nil {
			e.log.Warn("sync: project lookup failed", "project_id", id, "err", err)
			continue
		}
		fetched[id] = p
	}
	return fetched
}

// ---------------------------------------------------------------- mirror

func (e *Engine) writeEvaluations(ctx context.Context, q *dbgen.Queries, userID int64, r *Result,
	teams intra.List[intra.ScaleTeam], fetched map[int64]intra.Project, start time.Time) error {
	for id, p := range fetched {
		if err := q.UpsertProject(ctx, dbgen.UpsertProjectParams{ID: id, Name: p.Name, Slug: p.Slug}); err != nil {
			return fmt.Errorf("project %d: %w", id, err)
		}
		e.mu.Lock()
		e.projects[id] = struct{}{}
		e.mu.Unlock()
	}

	ids := make([]int64, 0, len(teams.Items))
	for _, t := range teams.Items {
		ids = append(ids, t.ID)
	}
	before := map[int64]dbgen.ListEvaluationStatesRow{}
	if len(ids) > 0 {
		rows, err := q.ListEvaluationStates(ctx, ids)
		if err != nil {
			return fmt.Errorf("evaluation states: %w", err)
		}
		for _, row := range rows {
			before[row.ID] = row
		}
	}
	now := e.now()

	for _, t := range teams.Items {
		for _, p := range t.Participants() {
			if err := q.UpsertIntraUser(ctx, dbgen.UpsertIntraUserParams{ID: p.User.ID, Login: p.User.Login}); err != nil {
				return fmt.Errorf("intra user %d: %w", p.User.ID, err)
			}
		}
		var projectID *int64
		if t.Team.ProjectID != 0 {
			e.mu.Lock()
			_, known := e.projects[t.Team.ProjectID]
			e.mu.Unlock()
			if known {
				id := t.Team.ProjectID
				projectID = &id
			}
		}
		var finalMark *int32
		if t.FinalMark != nil {
			m := int32(*t.FinalMark)
			finalMark = &m
		}
		if err := q.UpsertEvaluation(ctx, dbgen.UpsertEvaluationParams{
			ID: t.ID, TeamID: nonZero(t.Team.ID), TeamName: nonEmpty(t.Team.Name), ProjectID: projectID, ScaleID: nonZero(t.ScaleID),
			BeginAt: t.BeginAt, DurationSeconds: int32(t.Duration / time.Second), EndAt: t.EndAt,
			FilledAt: t.FilledAt, FinalMark: finalMark, FlagName: nonEmpty(t.FlagName),
			IntraCreatedAt: nonZeroTime(t.CreatedAt), IntraUpdatedAt: nonZeroTime(t.UpdatedAt), Raw: t.Raw,
		}); err != nil {
			return fmt.Errorf("evaluation %d: %w", t.ID, err)
		}
		if err := q.DeleteEvaluationParticipants(ctx, t.ID); err != nil {
			return fmt.Errorf("participants %d: %w", t.ID, err)
		}
		var userIDs []int64
		var roles []string
		for _, p := range t.Participants() {
			userIDs = append(userIDs, p.User.ID)
			roles = append(roles, string(p.Role))
		}
		if len(userIDs) > 0 {
			if err := q.InsertEvaluationParticipants(ctx, dbgen.InsertEvaluationParticipantsParams{
				EvaluationID: t.ID, UserIds: userIDs, Roles: roles,
			}); err != nil {
				return fmt.Errorf("participants %d: %w", t.ID, err)
			}
		}

		// Events: only for upcoming evaluations, and never on the bootstrap sync.
		if r.First || !t.BeginAt.After(now) {
			continue
		}
		role := roleOf(t, userID)
		prev, existed := before[t.ID]
		switch {
		case !existed || prev.CancelledAt != nil:
			r.Events = append(r.Events, Event{Kind: EvaluationCreated, EvaluationID: t.ID, Role: role, BeginAt: t.BeginAt})
		case !prev.BeginAt.Equal(t.BeginAt):
			r.Events = append(r.Events, Event{Kind: EvaluationRescheduled, EvaluationID: t.ID, Role: role,
				BeginAt: t.BeginAt, PreviousBeginAt: prev.BeginAt})
		}
	}

	// Upcoming evaluations the list no longer has are cancelled: lower bound
	// just after the sync started (one that began meanwhile is not gone),
	// no upper bound (the list has none).
	if teams.Truncated {
		return nil
	}
	cancelled, err := q.CancelVanishedEvaluations(ctx, dbgen.CancelVanishedEvaluationsParams{
		UserID: userID, NotBefore: start.Add(e.o.VanishMargin), SeenIds: ids,
	})
	if err != nil {
		return fmt.Errorf("vanished evaluations: %w", err)
	}
	for _, c := range cancelled {
		r.Events = append(r.Events, Event{Kind: EvaluationCancelled, EvaluationID: c.ID, Role: intra.Role(c.Role), BeginAt: c.BeginAt})
	}
	return nil
}

func (e *Engine) writeSlots(ctx context.Context, q *dbgen.Queries, userID int64, r *Result,
	slots intra.List[intra.Slot], from, to time.Time) error {
	observed := map[int64]bool{}
	for _, t := range r.Evaluations {
		observed[t.ID] = true
	}
	ids := make([]int64, 0, len(slots.Items))
	for _, s := range slots.Items {
		ids = append(ids, s.ID)
		var evaluationID *int64
		if s.Booking == intra.BookingBooked && observed[s.ScaleTeamID] {
			id := s.ScaleTeamID
			evaluationID = &id
		}
		if err := q.UpsertSlot(ctx, dbgen.UpsertSlotParams{
			ID: s.ID, UserID: userID, BeginAt: s.BeginAt, EndAt: s.EndAt, Booking: string(s.Booking), EvaluationID: evaluationID,
		}); err != nil {
			return fmt.Errorf("slot %d: %w", s.ID, err)
		}
	}
	if slots.Truncated {
		return nil
	}
	if _, err := q.MarkVanishedSlots(ctx, dbgen.MarkVanishedSlotsParams{UserID: userID, FromTs: from, ToTs: to, SeenIds: ids}); err != nil {
		return fmt.Errorf("vanished slots: %w", err)
	}
	return nil
}

func roleOf(t intra.ScaleTeam, userID int64) intra.Role {
	if t.Corrector != nil && t.Corrector.ID == userID {
		return intra.RoleCorrector
	}
	return intra.RoleCorrected
}

func nonEmpty(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

func nonZero(n int64) *int64 {
	if n == 0 {
		return nil
	}
	return &n
}

func nonZeroTime(t time.Time) *time.Time {
	if t.IsZero() {
		return nil
	}
	return &t
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n]
}
