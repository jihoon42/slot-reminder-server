package syncer

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jihoon42/slot-reminder-server/internal/dbgen"
	"github.com/jihoon42/slot-reminder-server/internal/intra"
)

// Step F of a sync (data-model.md §5): the exam mirror. The intra refuses a
// student token the exams (/v2/users/:id/exams and /v2/exams are 403,
// probe 2026-10-14) but gives them to the application's own token, so the
// read is made with that token (intra.AppSource) and only ever about the
// user being synced, by that user's own 42 id. The exam sessions the user
// is registered for become exams (global rows) and exam_registrations
// (the user's); a registration the list no longer has is withdrawn and
// deleted. The read is gated by ClaimExamsRead to once in six hours, or
// once a quarter hour after the app asked for a sync, and like D and E its
// failure, a 403 included, is not the sync's: a warning, and the next try
// when the gate opens again. The intra may take the permission away at any
// time; the rest of the sync must not notice.

const (
	// DefaultExamsRefresh is the background cadence. Registrations change
	// rarely (a student signs up days ahead) and the notices about an exam
	// are planned from the mirror, so a read every six hours keeps the
	// budget cost at a sixth of a call per user-hour; the app's own request
	// shortens it to a quarter hour.
	DefaultExamsRefresh          = 6 * time.Hour
	DefaultExamsRefreshRequested = 15 * time.Minute

	// A read covers the exams beginning from a day ago (one still running,
	// or just over, keeps its row current) to sixty days ahead.
	examsLookBehind = 24 * time.Hour
	examsLookAhead  = 60 * 24 * time.Hour
)

// examsRead is one read of the registrations, with the range it covered:
// the vanished pass is bounded by it.
type examsRead struct {
	from, to  time.Time
	items     []intra.Exam
	truncated bool
	asOf      time.Time
}

// readExams is step F up to the mirror write: who it is for, the gate, the
// read. It returns nil, nil when there is nothing to write: the mirror is
// not on for this account, the gate was shut, or the read failed and was
// postponed with a warning. No failure of it is the sync's; the
// application token is not the user's, so a dead user token cannot show
// here.
func (e *Engine) readExams(ctx context.Context, userID int64, r *Result, requested bool, now time.Time) (*examsRead, error) {
	user, err := e.q.GetUser(ctx, userID)
	if err != nil {
		return nil, fmt.Errorf("user: %w", err)
	}
	if !e.o.Exams && !e.o.ExamPilotLogins[strings.ToLower(user.Login)] {
		return nil, nil // on for the pilots only, and this account is not one
	}
	refresh := e.o.ExamsRefresh
	if requested {
		refresh = e.o.ExamsRefreshRequested
	}
	claimed, err := e.q.ClaimExamsRead(ctx, dbgen.ClaimExamsReadParams{UserID: userID, RefreshSeconds: int32(refresh / time.Second)})
	if err != nil {
		return nil, fmt.Errorf("claim exams read: %w", err)
	}
	if claimed == 0 {
		return nil, nil // read within refresh; not again yet
	}
	r.ExamsCall = true
	r.Calls++
	from, to := now.Add(-examsLookBehind), now.Add(examsLookAhead)
	list, err := e.intra.App().UserExams(ctx, userID, from, to)
	if err != nil {
		var ie *intra.Error
		status := 0
		if errors.As(err, &ie) {
			status = ie.Status
		}
		e.log.Warn("sync: exams failed, mirror postponed", "user_id", userID, "err", err, "status", status, "retry_in", refresh)
		return nil, nil
	}
	if list.Skipped > 0 {
		e.log.Warn("sync: exam objects without a usable session skipped", "user_id", userID,
			"skipped", list.Skipped, "read", len(list.Items)+list.Skipped)
	}
	if list.Truncated {
		e.log.Warn("sync: exams truncated, skipping the vanished pass", "user_id", userID,
			"read", len(list.Items), "total", list.Total)
	}
	return &examsRead{from: from, to: to, items: list.Items, truncated: list.Truncated, asOf: now}, nil
}

// writeExams mirrors one read inside the sync's transaction: the exams and
// the user's registrations, then (when the list was complete) the
// registrations inside the range the list no longer had. The hook, run
// after this in the same transaction, cancels the pending notifications
// about those.
func (e *Engine) writeExams(ctx context.Context, q *dbgen.Queries, userID int64, r *Result, x *examsRead) error {
	ids := make([]int64, 0, len(x.items))
	for _, exam := range x.items {
		ids = append(ids, exam.ID)
		var campusID *int32
		if exam.CampusID != 0 {
			id := int32(exam.CampusID)
			campusID = &id
		}
		if err := q.UpsertExam(ctx, dbgen.UpsertExamParams{ID: exam.ID, Name: exam.Name, BeginAt: exam.BeginAt, EndAt: exam.EndAt,
			Location: nonEmpty(exam.Location), CampusID: campusID}); err != nil {
			return fmt.Errorf("exam %d: %w", exam.ID, err)
		}
		if err := q.UpsertExamRegistration(ctx, dbgen.UpsertExamRegistrationParams{UserID: userID, ExamID: exam.ID}); err != nil {
			return fmt.Errorf("exam registration %d: %w", exam.ID, err)
		}
	}
	r.Exams = len(x.items)
	if !x.truncated {
		gone, err := q.DeleteVanishedExamRegistrations(ctx, dbgen.DeleteVanishedExamRegistrationsParams{UserID: userID, FromTs: x.from, ToTs: x.to, SeenIds: ids})
		if err != nil {
			return fmt.Errorf("vanished exam registrations: %w", err)
		}
		if len(gone) > 0 {
			e.log.Info("sync: exam registrations withdrawn", "user_id", userID, "exam_ids", gone)
		}
	}
	if err := q.MarkExamsSynced(ctx, dbgen.MarkExamsSyncedParams{UserID: userID, AsOf: x.asOf}); err != nil {
		return fmt.Errorf("mark exams synced: %w", err)
	}
	return nil
}
