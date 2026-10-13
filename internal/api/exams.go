package api

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/jihoon42/slot-reminder-server/internal/apigen"
	"github.com/jihoon42/slot-reminder-server/internal/dbgen"
	"github.com/jihoon42/slot-reminder-server/internal/schedule"
)

// ExamsConfig is the server side of GET /me/exams (architecture.md §8): for
// whom the worker fills the exam mirror. Like the logtime mirror it is on
// per account: the review account always, the pilot logins whatever the
// switch, everyone once the switch is on.
type ExamsConfig struct {
	Enabled     bool            // everyone (EXAMS_ENABLED)
	PilotLogins map[string]bool // these 42 logins whatever the switch (EXAMS_PILOT_LOGINS, lower case)
}

// enabledFor says whether the account gets the mirror: the review account
// always (its exam is seeded, not read from the intra), pilot logins and,
// once the switch is on, everyone. The sync makes the same choice
// (syncer.Options.Exams, ExamPilotLogins).
func (c ExamsConfig) enabledFor(isDemo bool, login string) bool {
	return isDemo || c.Enabled || c.PilotLogins[strings.ToLower(login)]
}

// ListExams serves the exam sessions the user is registered for inside
// [from, to) (data-model.md §5 step F), each with the classes and personal
// events it overlaps and the open slot windows the user has during it. For
// an account the mirror is not on for the list is empty and says so
// (enabled: false) rather than 404, so the app can tell "not for this
// account" from "not read yet" (as_of null). Exams are kept out of the
// agenda on purpose: the 1.0 app decodes agenda items with a closed
// discriminator.
func (h *handlers) ListExams(ctx context.Context, req apigen.ListExamsRequestObject) (apigen.ListExamsResponseObject, error) {
	p, _ := principalFrom(ctx)
	q, err := h.queries()
	if err != nil {
		return nil, err
	}
	from, to, err := timeRange(req.Params.From, req.Params.To)
	if err != nil {
		return nil, err
	}
	user, err := q.GetUser(ctx, p.UserID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, unauthorized("invalid or expired session")
	}
	if err != nil {
		return nil, fmt.Errorf("user: %w", err)
	}
	out := apigen.ExamList{Enabled: h.exams.enabledFor(p.IsDemo, user.Login), Items: []apigen.Exam{}}
	if !out.Enabled {
		return apigen.ListExams200JSONResponse(out), nil
	}
	rows, err := q.ListUserExams(ctx, dbgen.ListUserExamsParams{UserID: p.UserID, FromTs: from, ToTs: to})
	if err != nil {
		return nil, fmt.Errorf("exams: %w", err)
	}
	if len(rows) > 0 {
		// The classes, events and windows over the whole span the exams
		// cover: an exam overlapping the range may begin before it or end
		// after it.
		lo, hi := from, to
		for _, r := range rows {
			if r.BeginAt.Before(lo) {
				lo = r.BeginAt
			}
			if r.EndAt.After(hi) {
				hi = r.EndAt
			}
		}
		classes, events, _, windows, err := h.sources(ctx, q, p.UserID, h.zone(p.Timezone), lo, hi, sourceOpts{classes: true, events: true, windows: true})
		if err != nil {
			return nil, err
		}
		for _, r := range rows {
			out.Items = append(out.Items, examResponse(r, classes, events, windows))
		}
	}
	if p.IsDemo {
		// The review account has no sync; its seed is relative to the run.
		asOf := utc(h.now())
		out.AsOf = &asOf
		return apigen.ListExams200JSONResponse(out), nil
	}
	state, err := q.GetSyncState(ctx, p.UserID)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return nil, fmt.Errorf("sync state: %w", err)
	}
	if err == nil {
		out.AsOf = utcPtr(state.ExamsSyncedAt)
	}
	return apigen.ListExams200JSONResponse(out), nil
}

// examResponse is one exam with what overlaps it: the conflicts by the
// agenda's rule (schedule.Conflicts) and the open windows by plain overlap
// of half-open ranges.
func examResponse(r dbgen.ListUserExamsRow, classes []schedule.Class, events []schedule.Event, windows []schedule.Window) apigen.Exam {
	out := apigen.Exam{Id: r.ID, Name: r.Name, BeginAt: utc(r.BeginAt), EndAt: utc(r.EndAt), Location: r.Location,
		Conflicts: conflictResponses(schedule.Conflicts(r.BeginAt, r.EndAt, classes, events)), OpenSlotWindows: []apigen.ExamSlotWindow{}}
	if r.CampusID != nil {
		id := int(*r.CampusID)
		out.CampusId = &id
	}
	for _, w := range windows {
		if w.BeginAt.Before(r.EndAt) && r.BeginAt.Before(w.EndAt) {
			out.OpenSlotWindows = append(out.OpenSlotWindows, apigen.ExamSlotWindow{BeginAt: utc(w.BeginAt), EndAt: utc(w.EndAt), ChunkCount: w.ChunkCount})
		}
	}
	return out
}
