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
	log *slog.Logger
	now func() time.Time

	mu    sync.Mutex
	zones map[string]*time.Location
}

// NewHook builds a hook. Logger may be nil.
func NewHook(log *slog.Logger) *Hook {
	if log == nil {
		log = slog.Default()
	}
	return &Hook{log: log, now: time.Now, zones: map[string]*time.Location{}}
}

// AfterSync implements syncer.Notifier.
func (h *Hook) AfterSync(ctx context.Context, q *dbgen.Queries, r *syncer.Result) error {
	in, err := h.gather(ctx, q, r)
	if err != nil {
		return err
	}
	out := Plan(in)
	inserted, err := Apply(ctx, q, in.UserID, out)
	if err != nil {
		return err
	}
	if inserted > 0 || len(out.CancelEvaluations) > 0 {
		h.log.Info("notify: planned", "user_id", r.UserID, "candidates", len(out.Candidates), "inserted", inserted,
			"cancelled_evaluations", len(out.CancelEvaluations), "events", len(r.Events))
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
	loc := h.zone(user.Timezone)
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
	windows, err := q.ListOpenSlotWindows(ctx, dbgen.ListOpenSlotWindowsParams{UserID: r.UserID, FromTs: now, ToTs: now.Add(WindowHorizon)})
	if err != nil {
		return Input{}, fmt.Errorf("notify: windows: %w", err)
	}
	for _, w := range windows {
		in.Windows = append(in.Windows, Window{BeginAt: w.BeginAt, EndAt: w.EndAt, Chunks: int(w.ChunkCount)})
	}
	// Conflicts only matter when something can conflict.
	if in.Settings.NotifyConflict && (len(in.Evaluations) > 0 || len(in.Windows) > 0) {
		lnow := now.In(loc)
		from := time.Date(lnow.Year(), lnow.Month(), lnow.Day(), 0, 0, 0, 0, time.UTC)
		to := from.Add(ReminderHorizon)
		classes, err := q.ListTimetableOccurrences(ctx, dbgen.ListTimetableOccurrencesParams{UserID: r.UserID, FromDate: from, ToDate: to})
		if err != nil {
			return Input{}, fmt.Errorf("notify: timetable: %w", err)
		}
		for _, c := range classes {
			in.Busy = append(in.Busy, Busy{Title: c.Title, StartsAt: c.StartsAt, EndsAt: c.EndsAt})
		}
		events, err := q.ListPersonalEvents(ctx, dbgen.ListPersonalEventsParams{UserID: r.UserID, FromTs: now, ToTs: now.Add(ReminderHorizon)})
		if err != nil {
			return Input{}, fmt.Errorf("notify: personal events: %w", err)
		}
		for _, e := range events {
			in.Busy = append(in.Busy, Busy{Title: e.Title, StartsAt: e.StartsAt, EndsAt: e.EndsAt, AllDay: e.AllDay})
		}
	}
	return in, nil
}

// zone loads a time zone once per name; an unknown name (which the API
// validates against) falls back to UTC rather than failing the sync.
func (h *Hook) zone(name string) *time.Location {
	h.mu.Lock()
	defer h.mu.Unlock()
	if loc, ok := h.zones[name]; ok {
		return loc
	}
	loc, err := time.LoadLocation(name)
	if err != nil {
		h.log.Warn("notify: unknown time zone, using UTC", "timezone", name)
		loc = time.UTC
	}
	h.zones[name] = loc
	return loc
}

// Apply writes a plan: cancellations first, then the candidates. It returns
// how many rows were actually inserted (or revived); the rest already
// existed. Meant to run inside the caller's transaction.
func Apply(ctx context.Context, q *dbgen.Queries, userID int64, out Output) (int, error) {
	for _, id := range out.CancelEvaluations {
		if err := q.CancelPendingForEvaluation(ctx, id); err != nil {
			return 0, fmt.Errorf("notify: cancel pending for evaluation %d: %w", id, err)
		}
	}
	inserted := 0
	for _, c := range out.Candidates {
		data, err := json.Marshal(c.Data)
		if err != nil {
			return inserted, fmt.Errorf("notify: encode data for %s: %w", c.DedupeKey, err)
		}
		_, err = q.EnqueueNotification(ctx, dbgen.EnqueueNotificationParams{
			UserID: userID, Kind: string(c.Kind), DedupeKey: c.DedupeKey, EvaluationID: c.EvaluationID,
			ScheduledFor: c.ScheduledFor, Title: c.Title, Body: c.Body, Data: data,
		})
		switch {
		case err == nil:
			inserted++
		case errors.Is(err, pgx.ErrNoRows): // already queued, sent or failed: leave it
		default:
			return inserted, fmt.Errorf("notify: enqueue %s: %w", c.DedupeKey, err)
		}
	}
	return inserted, nil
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
	e := Evaluation{ID: row.ID, Role: Role(row.Role), BeginAt: row.BeginAt, EndAt: row.EndAt,
		Corrector: row.CorrectorLogin, Correcteds: row.CorrectedLogins, Cancelled: row.CancelledAt != nil}
	if row.ProjectName != nil {
		e.Project = *row.ProjectName
	}
	return e
}
