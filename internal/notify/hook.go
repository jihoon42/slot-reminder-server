package notify

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/jihoon42/slot-reminder-server/internal/dbgen"
	"github.com/jihoon42/slot-reminder-server/internal/i18n"
	"github.com/jihoon42/slot-reminder-server/internal/syncer"
)

// Hook is the syncer.Notifier: it gathers Plan's inputs through the
// transaction-bound queries the engine hands it, runs Plan, and writes the
// result into the outbox in the same transaction.
type Hook struct {
	log             *slog.Logger
	now             func() time.Time
	zones           *zoneCache
	demoExamNotices bool
}

// HookOption tunes a Hook.
type HookOption func(*Hook)

// WithDemoExamNotices lets the review account have the exam notification
// kinds planned, under the device rule (versions.go) like every account.
// Off by default (DEMO_EXAM_NOTICES): the reviewers on app 1.0 sign in
// after the seed planned the rows, so the device rule cannot hold them
// back, and one row breaks their notification history until the next
// seed. The seeded exam and GET /me/exams are not affected.
func WithDemoExamNotices(on bool) HookOption {
	return func(h *Hook) { h.demoExamNotices = on }
}

// NewHook builds a hook. Logger may be nil.
func NewHook(log *slog.Logger, opts ...HookOption) *Hook {
	if log == nil {
		log = slog.Default()
	}
	h := &Hook{log: log, now: time.Now, zones: newZoneCache(log)}
	for _, o := range opts {
		o(h)
	}
	return h
}

// AfterSync implements syncer.Notifier.
func (h *Hook) AfterSync(ctx context.Context, q *dbgen.Queries, r *syncer.Result) error {
	in, err := h.gather(ctx, q, r)
	if err != nil {
		return err
	}
	out := Plan(in)
	applied, err := Apply(ctx, q, in.UserID, out)
	if err != nil {
		return err
	}
	if applied.Inserted > 0 || applied.CancelledWindows > 0 || applied.CancelledExams > 0 || len(out.CancelEvaluations) > 0 {
		h.log.Info("notify: planned", "user_id", r.UserID, "candidates", len(out.Candidates), "inserted", applied.Inserted,
			"cancelled_evaluations", len(out.CancelEvaluations), "cancelled_windows", applied.CancelledWindows,
			"cancelled_exams", applied.CancelledExams, "exam_notices", in.ExamNotices, "events", len(r.Events))
	}
	return nil
}

// gather loads everything Plan needs for the user.
func (h *Hook) gather(ctx context.Context, q *dbgen.Queries, r *syncer.Result) (Input, error) {
	now := h.now()
	user, err := q.GetUser(ctx, r.UserID)
	if err != nil {
		return Input{}, fmt.Errorf("notify: user %d: %w", r.UserID, err)
	}
	settingsRow, err := q.GetNotificationSettings(ctx, r.UserID)
	if err != nil {
		return Input{}, fmt.Errorf("notify: settings %d: %w", r.UserID, err)
	}
	loc := h.zones.load(user.Timezone)
	in := Input{UserID: r.UserID, Now: now, Location: loc, Locale: i18n.Match(user.Locale), Settings: SettingsFromRow(settingsRow)}
	for _, ev := range r.Events {
		in.Events = append(in.Events, Event{Kind: EventKind(ev.Kind), EvaluationID: ev.EvaluationID, Role: Role(ev.Role),
			BeginAt: ev.BeginAt, PreviousBeginAt: ev.PreviousBeginAt})
	}

	// Evaluations over the whole sync window (events may refer to any of
	// them), cancelled ones included; Plan applies the reminder horizon.
	evals, err := q.ListUserEvaluations(ctx, dbgen.ListUserEvaluationsParams{
		UserID: r.UserID, FromTs: now.Add(-2 * time.Hour), ToTs: now.Add(30 * 24 * time.Hour), IncludeCancelled: true})
	if err != nil {
		return Input{}, fmt.Errorf("notify: evaluations: %w", err)
	}
	for _, row := range evals {
		in.Evaluations = append(in.Evaluations, EvaluationFromRow(row))
	}
	// The exams the user is registered for, running or ahead inside the
	// slot horizon; whether their rows may be planned depends on the
	// user's recent installs (versions.go), asked only when there is an
	// exam, and never for the review account without its own switch
	// (WithDemoExamNotices).
	exams, err := q.ListUserExams(ctx, dbgen.ListUserExamsParams{UserID: r.UserID, FromTs: now, ToTs: now.Add(ExamSlotHorizon)})
	if err != nil {
		return Input{}, fmt.Errorf("notify: exams: %w", err)
	}
	windowsTo := now.Add(WindowHorizon)
	for _, x := range exams {
		in.Exams = append(in.Exams, ExamFromRow(x))
		if x.EndAt.After(windowsTo) {
			windowsTo = x.EndAt // the windows over every exam, not only the next two days'
		}
	}
	if len(in.Exams) > 0 && (!user.IsDemo || h.demoExamNotices) {
		devices, err := q.ListDeviceAppVersions(ctx, r.UserID)
		if err != nil {
			return Input{}, fmt.Errorf("notify: device versions: %w", err)
		}
		in.ExamNotices = examNoticesEnabled(devices, now)
	}
	windows, err := q.ListOpenSlotWindows(ctx, dbgen.ListOpenSlotWindowsParams{UserID: r.UserID, FromTs: now, ToTs: windowsTo})
	if err != nil {
		return Input{}, fmt.Errorf("notify: windows: %w", err)
	}
	for _, w := range windows {
		in.Windows = append(in.Windows, Window{BeginAt: w.BeginAt, EndAt: w.EndAt, Chunks: int(w.ChunkCount)})
	}
	// Conflicts only matter when something can conflict.
	if in.Settings.NotifyConflict && (len(in.Evaluations) > 0 || len(in.Windows) > 0 || len(in.Exams) > 0) {
		lnow := now.In(loc)
		from := time.Date(lnow.Year(), lnow.Month(), lnow.Day(), 0, 0, 0, 0, time.UTC)
		to := from.Add(ReminderHorizon)
		busy, err := loadBusy(ctx, q, r.UserID, from, to, now, now.Add(ReminderHorizon))
		if err != nil {
			return Input{}, err
		}
		in.Busy = busy
	}
	return in, nil
}

// loadBusy lists the user's classes on the local dates [fromDate, toDate]
// (each a UTC midnight, as the date parameter wants it) and the personal
// events overlapping [from, to), as Busy items.
func loadBusy(ctx context.Context, q *dbgen.Queries, userID int64, fromDate, toDate, from, to time.Time) ([]Busy, error) {
	var busy []Busy
	classes, err := q.ListTimetableOccurrences(ctx, dbgen.ListTimetableOccurrencesParams{UserID: userID, FromDate: fromDate, ToDate: toDate})
	if err != nil {
		return nil, fmt.Errorf("notify: timetable: %w", err)
	}
	for _, c := range classes {
		busy = append(busy, Busy{Title: c.Title, StartsAt: c.StartsAt, EndsAt: c.EndsAt})
	}
	events, err := q.ListPersonalEvents(ctx, dbgen.ListPersonalEventsParams{UserID: userID, FromTs: from, ToTs: to})
	if err != nil {
		return nil, fmt.Errorf("notify: personal events: %w", err)
	}
	for _, e := range events {
		busy = append(busy, Busy{Title: e.Title, StartsAt: e.StartsAt, EndsAt: e.EndsAt, AllDay: e.AllDay})
	}
	return busy, nil
}

// zoneCache loads each time zone once. An unknown name (which the API
// validates against) falls back to UTC rather than failing the caller.
type zoneCache struct {
	log   *slog.Logger
	mu    sync.Mutex
	zones map[string]*time.Location
}

func newZoneCache(log *slog.Logger) *zoneCache {
	return &zoneCache{log: log, zones: map[string]*time.Location{}}
}

func (z *zoneCache) load(name string) *time.Location {
	z.mu.Lock()
	defer z.mu.Unlock()
	if loc, ok := z.zones[name]; ok {
		return loc
	}
	loc, err := time.LoadLocation(name)
	if err != nil {
		z.log.Warn("notify: unknown time zone, using UTC", "timezone", name)
		loc = time.UTC
	}
	z.zones[name] = loc
	return loc
}

// Applied is what Apply did to the outbox.
type Applied struct {
	Inserted         int // candidates actually inserted (or revived); the rest already existed
	CancelledWindows int // pending window rows cancelled because their window is no longer open
	CancelledExams   int // pending exam rows cancelled because their exam, or the window over it, is gone
}

// Apply writes a plan: cancellations first (the evaluations' rows, then the
// window rows that no open window matches), then the candidates. Meant to
// run inside the caller's transaction.
func Apply(ctx context.Context, q *dbgen.Queries, userID int64, out Output) (Applied, error) {
	var a Applied
	for _, id := range out.CancelEvaluations {
		if err := q.CancelPendingForEvaluation(ctx, id); err != nil {
			return a, fmt.Errorf("notify: cancel pending for evaluation %d: %w", id, err)
		}
	}
	n, err := cancelVanishedWindows(ctx, q, userID, out.OpenWindows)
	if err != nil {
		return a, err
	}
	a.CancelledWindows = n
	if n, err = cancelVanishedExams(ctx, q, userID, out.Exams, out.Windows); err != nil {
		return a, err
	}
	a.CancelledExams = n
	for _, c := range out.Candidates {
		data, err := json.Marshal(c.Data)
		if err != nil {
			return a, fmt.Errorf("notify: encode data for %s: %w", c.DedupeKey, err)
		}
		_, err = q.EnqueueNotification(ctx, dbgen.EnqueueNotificationParams{
			UserID: userID, Kind: string(c.Kind), DedupeKey: c.DedupeKey, EvaluationID: c.EvaluationID,
			ScheduledFor: c.ScheduledFor, Title: c.Title, Body: c.Body, Data: data,
		})
		switch {
		case err == nil:
			a.Inserted++
		case errors.Is(err, pgx.ErrNoRows): // already queued, sent or failed: leave it
		default:
			return a, fmt.Errorf("notify: enqueue %s: %w", c.DedupeKey, err)
		}
	}
	return a, nil
}

// cancelVanishedWindows cancels the user's pending slot reminders and
// window conflict notices about a window that is not open any more: the
// user closed it on the intra, or closed its first chunks (it then begins
// later and the plan holds it under its new time). A window that came
// back is revived by the enqueue that follows (same key).
func cancelVanishedWindows(ctx context.Context, q *dbgen.Queries, userID int64, open []time.Time) (int, error) {
	rows, err := q.ListPendingWindowNotifications(ctx, userID)
	if err != nil {
		return 0, fmt.Errorf("notify: pending window rows: %w", err)
	}
	ids := vanishedWindowRows(rows, open)
	if len(ids) == 0 {
		return 0, nil
	}
	n, err := q.CancelNotifications(ctx, ids)
	if err != nil {
		return 0, fmt.Errorf("notify: cancel window rows: %w", err)
	}
	return int(n), nil
}

// vanishedWindowRows picks the rows whose key names a window begin time
// that is not among the open windows. A row whose key carries no time is
// left alone: it cannot be judged.
func vanishedWindowRows(rows []dbgen.ListPendingWindowNotificationsRow, open []time.Time) []int64 {
	keep := make(map[int64]bool, len(open))
	for _, t := range open {
		keep[t.Unix()] = true
	}
	var ids []int64
	for _, row := range rows {
		at := parseKey(row.DedupeKey).At
		if at.IsZero() || keep[at.Unix()] {
			continue
		}
		ids = append(ids, row.ID)
	}
	return ids
}

// cancelVanishedExams cancels the user's pending exam rows whose subject is
// gone: the registration withdrawn (the row's exam is not among the
// plan's), the exam moved (its time is not the key's), or, for the notice
// about an open slot, no open window at the key's time over the exam any
// more. A subject that comes back is revived by the enqueue (same key).
func cancelVanishedExams(ctx context.Context, q *dbgen.Queries, userID int64, exams []Exam, windows []Window) (int, error) {
	rows, err := q.ListPendingExamNotifications(ctx, userID)
	if err != nil {
		return 0, fmt.Errorf("notify: pending exam rows: %w", err)
	}
	ids := vanishedExamRows(rows, exams, windows)
	if len(ids) == 0 {
		return 0, nil
	}
	n, err := q.CancelNotifications(ctx, ids)
	if err != nil {
		return 0, fmt.Errorf("notify: cancel exam rows: %w", err)
	}
	return int(n), nil
}

// vanishedExamRows picks the rows to cancel (cancelVanishedExams). A row
// whose key names no exam cannot be judged and is left alone.
func vanishedExamRows(rows []dbgen.ListPendingExamNotificationsRow, exams []Exam, windows []Window) []int64 {
	byID := make(map[int64]Exam, len(exams))
	for _, x := range exams {
		byID[x.ID] = x
	}
	var ids []int64
	for _, row := range rows {
		k := parseKey(row.DedupeKey)
		if k.ExamID == 0 {
			continue
		}
		x, registered := byID[k.ExamID]
		if !registered {
			ids = append(ids, row.ID)
			continue
		}
		switch Kind(row.Kind) {
		case KindExamSlotOpen:
			if k.At.IsZero() {
				continue
			}
			open := false
			for _, w := range windows {
				if w.BeginAt.Unix() == k.At.Unix() && w.BeginAt.Before(x.EndAt) && x.BeginAt.Before(w.EndAt) {
					open = true
				}
			}
			if !open {
				ids = append(ids, row.ID)
			}
		default:
			if !k.At.IsZero() && x.BeginAt.Unix() != k.At.Unix() {
				ids = append(ids, row.ID)
			}
		}
	}
	return ids
}

// ExamFromRow converts a ListUserExams row.
func ExamFromRow(row dbgen.ListUserExamsRow) Exam {
	x := Exam{ID: row.ID, Name: row.Name, BeginAt: row.BeginAt, EndAt: row.EndAt}
	if row.Location != nil {
		x.Location = *row.Location
	}
	return x
}

// SettingsFromRow converts a notification_settings row.
func SettingsFromRow(row dbgen.NotificationSetting) Settings {
	s := Settings{
		NotifyEvalCreated:   row.NotifyEvalCreated,
		NotifyEvalCancelled: row.NotifyEvalCancelled,
		NotifyConflict:      row.NotifyConflict,
	}
	for _, m := range row.EvalReminderLeads {
		s.EvalReminderLeads = append(s.EvalReminderLeads, time.Duration(m)*time.Minute)
	}
	for _, m := range row.SlotReminderLeads {
		s.SlotReminderLeads = append(s.SlotReminderLeads, time.Duration(m)*time.Minute)
	}
	if row.DailyDigestMinute != nil {
		m := int(*row.DailyDigestMinute)
		s.DailyDigestMinute = &m
	}
	if row.QuietHoursStartMinute != nil && row.QuietHoursEndMinute != nil {
		s.QuietHours = &QuietHours{Start: int(*row.QuietHoursStartMinute), End: int(*row.QuietHoursEndMinute)}
	}
	return s
}

// EvaluationFromRow converts a ListUserEvaluations row.
func EvaluationFromRow(row dbgen.ListUserEvaluationsRow) Evaluation {
	return evaluation(row.ID, row.Role, row.BeginAt, row.EndAt, row.ProjectName, row.CorrectorLogin, row.CorrectedLogins, row.CancelledAt)
}

func evaluation(id int64, role string, begin, end time.Time, project *string, corrector string, correcteds []string, cancelledAt *time.Time) Evaluation {
	e := Evaluation{ID: id, Role: Role(role), BeginAt: begin, EndAt: end,
		Corrector: corrector, Correcteds: correcteds, Cancelled: cancelledAt != nil}
	if project != nil {
		e.Project = *project
	}
	return e
}
