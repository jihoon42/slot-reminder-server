package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/jihoon42/slot-reminder-server/internal/apigen"
	"github.com/jihoon42/slot-reminder-server/internal/dbgen"
	"github.com/jihoon42/slot-reminder-server/internal/schedule"
)

// The agenda (architecture.md §5.5): four queries, merged and sorted by
// schedule.Merge, with conflicts attached. Plus the two range lists the
// agenda is built from and the sync status.

const maxRange = 62 * 24 * time.Hour

// timeRange validates [from, to) as the spec describes it.
func timeRange(from, to time.Time) (time.Time, time.Time, error) {
	switch {
	case from.IsZero() || to.IsZero():
		return from, to, badRequest("from and to are required", nil)
	case !to.After(from):
		return from, to, badRequest("to must be after from", map[string]any{"to": "must be after from"})
	case to.Sub(from) > maxRange:
		return from, to, badRequest("range too long", map[string]any{"to": "at most 62 days after from"})
	}
	return from, to, nil
}

// sourceOpts selects which of the four sources to load; an unselected one
// comes back empty without a query.
type sourceOpts struct {
	classes, events, evals, windows bool
	cancelled                       bool // include cancelled evaluations
}

var allSources = sourceOpts{classes: true, events: true, evals: true, windows: true}

// sources loads the agenda inputs for [from, to).
func (h *handlers) sources(ctx context.Context, q *dbgen.Queries, userID int64, loc *time.Location, from, to time.Time, opts sourceOpts) (
	classes []schedule.Class, events []schedule.Event, evals []schedule.Evaluation, windows []schedule.Window, err error) {
	if opts.classes {
		// Timetable cells are expanded per local date; the query takes dates,
		// so cover every local date the instant range touches.
		lf, lt := from.In(loc), to.Add(-time.Nanosecond).In(loc)
		fromDate := time.Date(lf.Year(), lf.Month(), lf.Day(), 0, 0, 0, 0, time.UTC)
		toDate := time.Date(lt.Year(), lt.Month(), lt.Day(), 0, 0, 0, 0, time.UTC)
		rows, err := q.ListTimetableOccurrences(ctx, dbgen.ListTimetableOccurrencesParams{UserID: userID, FromDate: fromDate, ToDate: toDate})
		if err != nil {
			return nil, nil, nil, nil, fmt.Errorf("timetable occurrences: %w", err)
		}
		classes = make([]schedule.Class, 0, len(rows))
		for _, r := range rows {
			classes = append(classes, schedule.Class{ItemID: r.ItemID, TimetableID: r.TimetableID, Title: r.Title, Color: r.Color,
				Location: r.Location, StartsAt: r.StartsAt, EndsAt: r.EndsAt})
		}
	}
	if opts.events {
		rows, err := q.ListPersonalEvents(ctx, dbgen.ListPersonalEventsParams{UserID: userID, FromTs: from, ToTs: to})
		if err != nil {
			return nil, nil, nil, nil, fmt.Errorf("personal events: %w", err)
		}
		events = make([]schedule.Event, 0, len(rows))
		for _, r := range rows {
			events = append(events, schedule.Event{ID: r.ID, Title: r.Title, StartsAt: r.StartsAt, EndsAt: r.EndsAt, AllDay: r.AllDay,
				Location: r.Location, Memo: r.Memo, Color: r.Color})
		}
	}
	if opts.evals {
		rows, err := q.ListUserEvaluations(ctx, dbgen.ListUserEvaluationsParams{UserID: userID, FromTs: from, ToTs: to, IncludeCancelled: opts.cancelled})
		if err != nil {
			return nil, nil, nil, nil, fmt.Errorf("evaluations: %w", err)
		}
		evals = make([]schedule.Evaluation, 0, len(rows))
		for _, r := range rows {
			evals = append(evals, evaluationFromRow(r))
		}
	}
	if opts.windows {
		rows, err := q.ListOpenSlotWindows(ctx, dbgen.ListOpenSlotWindowsParams{UserID: userID, FromTs: from, ToTs: to})
		if err != nil {
			return nil, nil, nil, nil, fmt.Errorf("slot windows: %w", err)
		}
		windows = make([]schedule.Window, 0, len(rows))
		for _, r := range rows {
			windows = append(windows, schedule.Window{BeginAt: r.BeginAt, EndAt: r.EndAt, ChunkCount: int(r.ChunkCount)})
		}
	}
	return classes, events, evals, windows, nil
}

func evaluationFromRow(r dbgen.ListUserEvaluationsRow) schedule.Evaluation {
	e := schedule.Evaluation{ID: r.ID, Role: r.Role, BeginAt: r.BeginAt, EndAt: r.EndAt, DurationSeconds: int(r.DurationSeconds),
		TeamID: r.TeamID, TeamName: r.TeamName, CorrectedLogins: r.CorrectedLogins, FlagName: r.FlagName,
		FilledAt: r.FilledAt, CancelledAt: r.CancelledAt, ProjectID: r.ProjectID, ProjectName: r.ProjectName, ProjectSlug: r.ProjectSlug}
	if r.CorrectorLogin != "" {
		login := r.CorrectorLogin
		e.CorrectorLogin = &login
	}
	if r.FinalMark != nil {
		m := int(*r.FinalMark)
		e.FinalMark = &m
	}
	if r.CorrectedLogins == nil {
		e.CorrectedLogins = []string{}
	}
	return e
}

// ---------------------------------------------------------------- handlers

func (h *handlers) GetAgenda(ctx context.Context, req apigen.GetAgendaRequestObject) (apigen.GetAgendaResponseObject, error) {
	p, _ := principalFrom(ctx)
	q, err := h.queries()
	if err != nil {
		return nil, err
	}
	from, to, err := timeRange(req.Params.From, req.Params.To)
	if err != nil {
		return nil, err
	}
	classes, events, evals, windows, err := h.sources(ctx, q, p.UserID, h.zone(p.Timezone), from, to, allSources)
	if err != nil {
		return nil, err
	}
	agenda := apigen.Agenda{From: utc(from), To: utc(to), GeneratedAt: utc(h.now()), Items: []apigen.AgendaItem{}}
	if state, err := q.GetSyncState(ctx, p.UserID); err == nil {
		agenda.LastSyncAt = utcPtr(state.LastSuccessAt)
	} else if !errors.Is(err, pgx.ErrNoRows) { // the demo account has no sync row
		return nil, fmt.Errorf("sync state: %w", err)
	}
	for _, it := range schedule.Merge(from, to, classes, events, evals, windows) {
		var item apigen.AgendaItem
		switch it.Kind {
		case schedule.KindClass:
			err = item.FromClassOccurrence(classResponse(*it.Class))
		case schedule.KindEvent:
			err = item.FromPersonalEvent(eventResponse(*it.Event))
		case schedule.KindEvaluation:
			err = item.FromEvaluation(evaluationResponse(*it.Evaluation))
		case schedule.KindWindow:
			err = item.FromSlotWindow(windowResponse(*it.Window))
		}
		if err != nil {
			return nil, fmt.Errorf("encode agenda item: %w", err)
		}
		agenda.Items = append(agenda.Items, item)
	}
	return apigen.GetAgenda200JSONResponse(agenda), nil
}

func (h *handlers) ListEvaluations(ctx context.Context, req apigen.ListEvaluationsRequestObject) (apigen.ListEvaluationsResponseObject, error) {
	p, _ := principalFrom(ctx)
	q, err := h.queries()
	if err != nil {
		return nil, err
	}
	from, to, err := timeRange(req.Params.From, req.Params.To)
	if err != nil {
		return nil, err
	}
	includeCancelled := req.Params.IncludeCancelled != nil && *req.Params.IncludeCancelled
	classes, events, evals, _, err := h.sources(ctx, q, p.UserID, h.zone(p.Timezone), from, to, sourceOpts{classes: true, events: true, evals: true, cancelled: includeCancelled})
	if err != nil {
		return nil, err
	}
	out := make(apigen.ListEvaluations200JSONResponse, 0, len(evals))
	for _, e := range evals {
		e.Conflicts = schedule.Conflicts(e.BeginAt, e.EndAt, classes, events)
		out = append(out, evaluationResponse(e))
	}
	return out, nil
}

func (h *handlers) ListSlotWindows(ctx context.Context, req apigen.ListSlotWindowsRequestObject) (apigen.ListSlotWindowsResponseObject, error) {
	p, _ := principalFrom(ctx)
	q, err := h.queries()
	if err != nil {
		return nil, err
	}
	from, to, err := timeRange(req.Params.From, req.Params.To)
	if err != nil {
		return nil, err
	}
	classes, events, _, windows, err := h.sources(ctx, q, p.UserID, h.zone(p.Timezone), from, to, sourceOpts{classes: true, events: true, windows: true})
	if err != nil {
		return nil, err
	}
	out := make(apigen.ListSlotWindows200JSONResponse, 0, len(windows))
	for _, w := range windows {
		w.Conflicts = schedule.Conflicts(w.BeginAt, w.EndAt, classes, events)
		out = append(out, windowResponse(w))
	}
	return out, nil
}

func (h *handlers) GetSyncStatus(ctx context.Context, _ apigen.GetSyncStatusRequestObject) (apigen.GetSyncStatusResponseObject, error) {
	p, _ := principalFrom(ctx)
	q, err := h.queries()
	if err != nil {
		return nil, err
	}
	state, err := q.GetSyncState(ctx, p.UserID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, errNoSync
	}
	if err != nil {
		return nil, fmt.Errorf("sync state: %w", err)
	}
	return apigen.GetSyncStatus200JSONResponse(syncStatusResponse(state.NextSyncAt, state.LastSuccessAt, state.ConsecutiveFailures, state.PausedReason, false)), nil
}

func (h *handlers) RequestSync(ctx context.Context, _ apigen.RequestSyncRequestObject) (apigen.RequestSyncResponseObject, error) {
	p, _ := principalFrom(ctx)
	q, err := h.queries()
	if err != nil {
		return nil, err
	}
	state, err := q.GetSyncState(ctx, p.UserID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, errNoSync
	}
	if err != nil {
		return nil, fmt.Errorf("sync state: %w", err)
	}
	if state.PausedReason != nil {
		return nil, &HTTPError{Status: http.StatusConflict, Code: CodeSyncPaused, Message: "sync is paused: log in to the 42 intra again"}
	}
	moved, err := q.RequestSyncNow(ctx, p.UserID)
	if err != nil {
		return nil, fmt.Errorf("request sync: %w", err)
	}
	return apigen.RequestSync202JSONResponse(syncStatusResponse(moved.NextSyncAt, moved.LastSuccessAt, moved.ConsecutiveFailures, moved.PausedReason, moved.Requested)), nil
}

var errNoSync = &HTTPError{Status: http.StatusNotFound, Code: CodeNotFound, Message: "this account has no 42 sync"}

// ---------------------------------------------------------------- responses

func classResponse(c schedule.Class) apigen.ClassOccurrence {
	return apigen.ClassOccurrence{Type: apigen.ClassOccurrenceTypeClass, ItemId: c.ItemID, TimetableId: c.TimetableID, Title: c.Title,
		Color: c.Color, Location: c.Location, StartsAt: utc(c.StartsAt), EndsAt: utc(c.EndsAt)}
}

func eventResponse(e schedule.Event) apigen.PersonalEvent {
	return apigen.PersonalEvent{Type: apigen.PersonalEventTypeEvent, Id: e.ID, Title: e.Title, StartsAt: utc(e.StartsAt), EndsAt: utc(e.EndsAt),
		AllDay: e.AllDay, Location: e.Location, Memo: e.Memo, Color: e.Color}
}

func evaluationResponse(e schedule.Evaluation) apigen.Evaluation {
	out := apigen.Evaluation{
		Type: apigen.EvaluationTypeEvaluation, Id: e.ID, Role: apigen.EvaluationRole(e.Role), Status: apigen.EvaluationStatus(e.Status()),
		BeginAt: utc(e.BeginAt), EndAt: utc(e.EndAt), DurationSeconds: e.DurationSeconds,
		CorrectorLogin: e.CorrectorLogin, CorrectedLogins: e.CorrectedLogins, FinalMark: e.FinalMark, FlagName: e.FlagName,
		FilledAt: utcPtr(e.FilledAt), CancelledAt: utcPtr(e.CancelledAt), Conflicts: conflictResponses(e.Conflicts),
	}
	out.Team.Id, out.Team.Name = e.TeamID, e.TeamName
	if e.ProjectID != nil && e.ProjectName != nil && e.ProjectSlug != nil {
		out.Project = &apigen.ProjectRef{Id: *e.ProjectID, Name: *e.ProjectName, Slug: *e.ProjectSlug}
	}
	return out
}

func windowResponse(w schedule.Window) apigen.SlotWindow {
	return apigen.SlotWindow{Type: apigen.SlotWindowTypeSlotWindow, BeginAt: utc(w.BeginAt), EndAt: utc(w.EndAt), ChunkCount: w.ChunkCount,
		Conflicts: conflictResponses(w.Conflicts)}
}

func conflictResponses(cs []schedule.Conflict) []apigen.ConflictRef {
	out := make([]apigen.ConflictRef, 0, len(cs))
	for _, c := range cs {
		id := c.ID
		kind := apigen.ConflictRefTypeEvent
		if c.Kind == schedule.KindClass {
			kind = apigen.ConflictRefTypeClass
		}
		out = append(out, apigen.ConflictRef{Type: kind, Id: &id, Title: c.Title, StartsAt: utc(c.StartsAt), EndsAt: utc(c.EndsAt)})
	}
	return out
}

func syncStatusResponse(next time.Time, lastSuccess *time.Time, failures int32, paused *string, requested bool) apigen.SyncStatus {
	out := apigen.SyncStatus{NextSyncAt: utc(next), LastSuccessAt: utcPtr(lastSuccess), ConsecutiveFailures: int(failures), Requested: requested}
	if paused != nil {
		reason := apigen.SyncStatusPausedReason(*paused)
		out.PausedReason = &reason
	}
	return out
}
