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

// Intra is what the engine needs from internal/intra: the user's token
// refreshed and bound, and the application's own view (App) for the one
// read a student token cannot make, the exam registrations.
type Intra interface {
	Refresh(ctx context.Context, refreshToken string) (intra.Token, error)
	WithToken(accessToken string) intra.Source
	App() intra.AppSource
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
	HarvestCall bool // the completed history was read for scale → project pairs (D), whatever came of it
	LogtimeCall bool // the month's locations were read for the logtime mirror (E), whatever came of it
	LogtimeDays int  // logtime days written by E
	ExamsCall   bool // the exam registrations were read with the application token (F), whatever came of it
	Exams       int  // registrations written by F
	Truncated   bool
	NextIn      time.Duration
	Duration    time.Duration
}

// ErrTokenInvalid means the intra rejected the refresh token (or none is
// stored): the sync is paused until the user logs in again.
var ErrTokenInvalid = errors.New("syncer: intra token invalid, login required")

// Options tunes the engine. Zero values take the defaults below.
type Options struct {
	SlotHorizonDays         int             // /v2/me/slots window: [now, now+days)
	EvalLookBehind          time.Duration   // /v2/users/{id}/scale_teams window: [now-this, now), asked only while an evaluation that began in it is unfilled
	RefreshLeeway           time.Duration   // refresh when the access token expires within this
	VanishMargin            time.Duration   // evaluations beginning within this after the sync started are never cancelled
	HarvestRetry            time.Duration   // the history read (D) is not tried again within this of the previous attempt
	Logtime                 bool            // read the month's locations for the logtime mirror (E) for everyone (LOGTIME_ENABLED)...
	LogtimePilotLogins      map[string]bool // ...and for these 42 logins (lower case) whatever the switch (LOGTIME_PILOT_LOGINS)
	LogtimeRefresh          time.Duration   // the locations are not read again within this of the previous read...
	LogtimeRefreshRequested time.Duration   // ...or within this once the app asked for a sync (POST /me/sync)
	Exams                   bool            // read the exam registrations with the application token (F) for everyone (EXAMS_ENABLED)...
	ExamPilotLogins         map[string]bool // ...and for these 42 logins (lower case) whatever the switch (EXAMS_PILOT_LOGINS)
	ExamsRefresh            time.Duration   // the exams are not read again within this of the previous read...
	ExamsRefreshRequested   time.Duration   // ...or within this once the app asked for a sync
	Notifier                Notifier
	Logger                  *slog.Logger
}

const (
	DefaultSlotHorizonDays = 30
	DefaultEvalLookBehind  = 2 * time.Hour
	DefaultRefreshLeeway   = 5 * time.Minute
	DefaultVanishMargin    = 2 * time.Minute
	DefaultHarvestRetry    = 24 * time.Hour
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
	if o.HarvestRetry <= 0 {
		o.HarvestRetry = DefaultHarvestRetry
	}
	if o.LogtimeRefresh <= 0 {
		o.LogtimeRefresh = DefaultLogtimeRefresh
	}
	if o.LogtimeRefreshRequested <= 0 {
		o.LogtimeRefreshRequested = DefaultLogtimeRefreshRequested
	}
	if o.ExamsRefresh <= 0 {
		o.ExamsRefresh = DefaultExamsRefresh
	}
	if o.ExamsRefreshRequested <= 0 {
		o.ExamsRefreshRequested = DefaultExamsRefreshRequested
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
	// The app asked for a sync (POST /me/sync) since the last success: the
	// logtime may be refreshed sooner than the hourly cadence (E).
	requested := state.SyncRequestedAt != nil && (state.LastSuccessAt == nil || state.SyncRequestedAt.After(*state.LastSuccessAt))

	err = e.run(ctx, userID, r, start, state.ScalesHarvestedAt == nil, requested)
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
		"events", len(r.Events), "first", r.First, "recent_call", r.RecentCall, "harvest_call", r.HarvestCall,
		"logtime_call", r.LogtimeCall, "logtime_days", r.LogtimeDays, "exams_call", r.ExamsCall, "exams", r.Exams,
		"truncated", r.Truncated, "next_in", r.NextIn, "duration_ms", r.Duration.Milliseconds())
	return r, nil
}

// creds is the user's live token pair while a sync runs.
type creds struct {
	access, refresh string
	expiresAt       time.Time
	refreshed       bool
}

// run does the sync proper. harvest means the user's completed history has
// not been harvested for scale → project pairs yet (D may be read);
// requested that the app asked for this sync (E may refresh sooner).
func (e *Engine) run(ctx context.Context, userID int64, r *Result, start time.Time, harvest, requested bool) error {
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
	// D. Once per user: the whole completed history, only for its
	// (scale.id, team.project_id) pairs. Nothing in it is mirrored — old
	// evaluations are not what the app shows — and whatever the page cap
	// cut off is simply not harvested. The read is a nicety, so its failure
	// is not the sync's: A·B·C go through as usual (harvestHistory).
	var harvested []intra.ScalePair
	var harvestDone bool // the read succeeded: scales_harvested_at is set with the pairs
	if harvest {
		if harvested, harvestDone, err = e.harvestHistory(ctx, userID, c, r); err != nil {
			return err
		}
	}
	// E. The logtime mirror, for the accounts it is on for, when its
	// refresh is due: the campus month's sessions reduced to daily totals
	// (logtime.go). Like D, its failure is not the sync's.
	var logtime *logtimeRead
	if e.o.Logtime || len(e.o.LogtimePilotLogins) > 0 {
		if logtime, err = e.readLogtime(ctx, userID, c, r, requested, now); err != nil {
			return err
		}
	}
	// F. The exam registrations, for the accounts it is on for, when its
	// refresh is due: read with the application token, the one the intra
	// lets see them (exams.go). Like D and E, its failure is not the sync's.
	var exams *examsRead
	if e.o.Exams || len(e.o.ExamPilotLogins) > 0 {
		if exams, err = e.readExams(ctx, userID, r, requested, now); err != nil {
			return err
		}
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

	pairs := scaleProjectPairs(teams.Items, harvested)
	resolved := e.resolveProjects(ctx, e.intra.WithToken(c.access), projectIDs(teams.Items, pairs), r)

	if err := e.pool.Tx(ctx, func(tx pgx.Tx) error {
		q := e.q.WithTx(tx)
		if err := e.writeEvaluations(ctx, q, userID, r, teams, pairs, resolved, start, harvestDone); err != nil {
			return err
		}
		if err := e.writeSlots(ctx, q, userID, r, slots, slotFrom, slotTo); err != nil {
			return err
		}
		if logtime != nil {
			if err := e.writeLogtime(ctx, q, userID, r, logtime); err != nil {
				return err
			}
		}
		if exams != nil {
			if err := e.writeExams(ctx, q, userID, r, exams); err != nil {
				return err
			}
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

// harvestHistory is step D. It first records the attempt and asks whether
// to read at all (ClaimScalesHarvest: not within HarvestRetry of the last
// attempt), then reads the history and returns its pairs. A read that
// fails — a 5xx, a rate limit, a page that does not decode — returns no
// pairs and no error, only a warning: the harvest is a nicety the sync must
// not hang on, and the next try is a day away, not the next sync. done
// reports a read that succeeded, which is what sets scales_harvested_at.
// The one failure that is the sync's is a token that died meanwhile.
func (e *Engine) harvestHistory(ctx context.Context, userID int64, c *creds, r *Result) (pairs []intra.ScalePair, done bool, err error) {
	claimed, err := e.q.ClaimScalesHarvest(ctx, dbgen.ClaimScalesHarvestParams{UserID: userID, RetrySeconds: int32(e.o.HarvestRetry / time.Second)})
	if err != nil {
		return nil, false, fmt.Errorf("claim scales harvest: %w", err)
	}
	if claimed == 0 {
		return nil, false, nil // tried within HarvestRetry; not again yet
	}
	r.HarvestCall = true
	history, err := withRetry(ctx, e, userID, c, r, func(src intra.Source) (intra.List[intra.ScalePair], error) {
		return src.ScaleTeamHistory(ctx, userID)
	})
	if errors.Is(err, ErrTokenInvalid) {
		return nil, false, err
	}
	if err != nil {
		e.log.Warn("sync: scale team history failed, harvest postponed", "user_id", userID, "err", err, "retry_in", e.o.HarvestRetry)
		return nil, false, nil
	}
	if history.Skipped > 0 {
		e.log.Warn("sync: history objects without a usable scale/project pair skipped", "user_id", userID,
			"skipped", history.Skipped, "read", len(history.Items)+history.Skipped)
	}
	if history.Truncated {
		e.log.Warn("sync: history truncated, harvesting what was read", "user_id", userID,
			"read", len(history.Items)+history.Skipped, "total", history.Total)
	}
	return history.Items, true, nil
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

// scaleOf is the scale id of an object: scale_id, or scale.id when only
// the nested object carries it.
func scaleOf(t intra.ScaleTeam) int64 {
	if t.ScaleID != 0 {
		return t.ScaleID
	}
	return t.Scale.ID
}

// scaleProjectPairs collects scale → project from every object that carries
// both (a visible team), then from the harvested history. The pair is 1:1
// on the intra; the first project seen for a scale wins here, the table
// keeps the first ever seen.
func scaleProjectPairs(teams []intra.ScaleTeam, harvested []intra.ScalePair) map[int64]int64 {
	pairs := map[int64]int64{}
	add := func(sid, pid int64) {
		if sid == 0 || pid == 0 {
			return
		}
		if _, ok := pairs[sid]; !ok {
			pairs[sid] = pid
		}
	}
	for _, t := range teams {
		add(scaleOf(t), t.Team.ProjectID)
	}
	for _, p := range harvested {
		add(p.ScaleID, p.ProjectID)
	}
	return pairs
}

// projectIDs lists every project the mirror write will refer to: the teams'
// own and those of the harvested pairs (scale_projects has a FK on them).
func projectIDs(teams []intra.ScaleTeam, pairs map[int64]int64) []int64 {
	seen := map[int64]bool{}
	var out []int64
	add := func(id int64) {
		if id != 0 && !seen[id] {
			seen[id] = true
			out = append(out, id)
		}
	}
	for _, t := range teams {
		add(t.Team.ProjectID)
	}
	for _, pid := range pairs {
		add(pid)
	}
	return out
}

// resolveProjects makes sure every project in ids has a row, looking
// unknown ones up on the intra (one call each, remembered for the process's
// lifetime). Lookups that fail leave project_id NULL for now.
func (e *Engine) resolveProjects(ctx context.Context, src intra.Source, ids []int64, r *Result) map[int64]intra.Project {
	fetched := map[int64]intra.Project{}
	var unknown []int64
	e.mu.Lock()
	for _, id := range ids {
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
	teams intra.List[intra.ScaleTeam], pairs map[int64]int64, fetched map[int64]intra.Project, start time.Time, harvested bool) error {
	for id, p := range fetched {
		if err := q.UpsertProject(ctx, dbgen.UpsertProjectParams{ID: id, Name: p.Name, Slug: p.Slug}); err != nil {
			return fmt.Errorf("project %d: %w", id, err)
		}
		e.mu.Lock()
		e.projects[id] = struct{}{}
		e.mu.Unlock()
	}
	scaleProjects, err := e.learnScaleProjects(ctx, q, teams.Items, pairs)
	if err != nil {
		return err
	}
	if harvested {
		if err := q.MarkScalesHarvested(ctx, userID); err != nil {
			return fmt.Errorf("mark scales harvested: %w", err)
		}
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
		// No team (the corrector's upcoming object): the scale may tell.
		if projectID == nil {
			if pid, ok := scaleProjects[scaleOf(t)]; ok {
				projectID = &pid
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

// learnScaleProjects records the pairs this sync saw in scale_projects and
// returns scale → project for every scale the teams refer to, so an object
// without a team can still get its project. A pair seen for the first time
// also fills project_id on every evaluation of that scale that has none —
// any user's — without raising an event.
func (e *Engine) learnScaleProjects(ctx context.Context, q *dbgen.Queries, teams []intra.ScaleTeam, pairs map[int64]int64) (map[int64]int64, error) {
	seen := map[int64]bool{}
	var scaleIDs []int64
	for _, t := range teams {
		if sid := scaleOf(t); sid != 0 && !seen[sid] {
			seen[sid] = true
			scaleIDs = append(scaleIDs, sid)
		}
	}
	for sid := range pairs {
		if !seen[sid] {
			seen[sid] = true
			scaleIDs = append(scaleIDs, sid)
		}
	}
	known := map[int64]int64{}
	if len(scaleIDs) == 0 {
		return known, nil
	}
	rows, err := q.ListScaleProjects(ctx, scaleIDs)
	if err != nil {
		return nil, fmt.Errorf("scale projects: %w", err)
	}
	for _, row := range rows {
		known[row.ScaleID] = row.ProjectID
	}
	for sid, pid := range pairs {
		e.mu.Lock()
		_, haveProject := e.projects[pid]
		e.mu.Unlock()
		if !haveProject {
			continue // the lookup failed; the FK would reject the row, next sync retries
		}
		if err := q.UpsertScaleProject(ctx, dbgen.UpsertScaleProjectParams{ScaleID: sid, ProjectID: pid}); err != nil {
			return nil, fmt.Errorf("scale project %d: %w", sid, err)
		}
		if prev, ok := known[sid]; ok {
			if prev != pid {
				e.log.Warn("sync: scale already mapped to another project, keeping the first", "scale_id", sid, "project_id", prev, "seen", pid)
			}
			continue
		}
		known[sid] = pid
		n, err := q.BackfillEvaluationProjects(ctx, dbgen.BackfillEvaluationProjectsParams{ProjectID: pid, ScaleID: sid})
		if err != nil {
			return nil, fmt.Errorf("backfill scale %d: %w", sid, err)
		}
		e.log.Info("sync: learned scale project", "scale_id", sid, "project_id", pid, "backfilled", n)
	}
	return known, nil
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
