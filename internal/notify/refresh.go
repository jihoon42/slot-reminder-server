package notify

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/jihoon42/slot-reminder-server/internal/dbgen"
	"github.com/jihoon42/slot-reminder-server/internal/i18n"
)

// Send-time rendering (architecture.md §5.4). A row is planned up to a day
// (reminders) or a week (conflict notices) before it goes out, and the
// world moves in between: "tomorrow 14:00" becomes "today 14:00", the team
// the intra hid becomes visible, the open window loses chunks, the slot is
// closed. So just before the push the dispatcher reads the row's subject
// back from the mirror and renders the text again with the same code Plan
// used — or, when the subject is gone, cancels the row instead of sending.

// refreshed is what the refresh decided for one due row.
type refreshed struct {
	text   text
	cancel string // when set: the subject is gone, and why; the row is cancelled, not sent
}

// Reasons a due row is cancelled at send time (log field "reason").
const (
	cancelEvaluationCancelled = "evaluation_cancelled"
	cancelEvaluationMoved     = "evaluation_moved"
	cancelEvaluationOver      = "evaluation_over"
	cancelNotAParticipant     = "not_a_participant"
	cancelWindowClosed        = "window_closed"
	cancelWindowOver          = "window_over"
	cancelNoConflict          = "no_conflict"
	cancelNothingToDigest     = "nothing_to_digest"
)

// refresh renders row again as of now, from the database. A row whose
// subject it cannot identify (no evaluation id, no time in the key) is sent
// as planned rather than lost.
func (d *Dispatcher) refresh(ctx context.Context, row dbgen.ListDueNotificationsRow) (refreshed, error) {
	asPlanned := refreshed{text: text{Title: row.Title, Body: row.Body}}
	kind := Kind(row.Kind)
	switch kind {
	case KindEvalCancelled, KindEvalRescheduled:
		// The event's own words, sent at once; the time a moved evaluation
		// moved from is not in the mirror any more.
		return asPlanned, nil
	}
	user, err := d.q.GetUser(ctx, row.UserID)
	if err != nil {
		return refreshed{}, fmt.Errorf("user %d: %w", row.UserID, err)
	}
	now := d.now()
	r := newRenderer(now, i18n.Match(user.Locale), d.zones.load(user.Timezone))
	key := parseKey(row.DedupeKey)

	switch kind {
	case KindIntraTokenInvalid:
		return refreshed{text: r.tokenInvalid()}, nil

	case KindEvalCreated, KindEvalReminder:
		e, gone, err := d.evaluation(ctx, row, key.At, now)
		if err != nil || gone != "" {
			return refreshed{cancel: gone}, err
		}
		if e == nil {
			return asPlanned, nil
		}
		if kind == KindEvalCreated {
			return refreshed{text: r.evalCreated(*e)}, nil
		}
		return refreshed{text: r.evalReminder(*e, key.Lead)}, nil

	case KindSlotReminder:
		w, gone, err := d.window(ctx, row, key.At, now)
		if err != nil || gone != "" {
			return refreshed{cancel: gone}, err
		}
		if w == nil {
			return asPlanned, nil
		}
		return refreshed{text: r.slotReminder(*w, key.Lead)}, nil

	case KindConflict:
		if row.EvaluationID != nil {
			e, gone, err := d.evaluation(ctx, row, key.At, now)
			if err != nil || gone != "" {
				return refreshed{cancel: gone}, err
			}
			if e == nil {
				return asPlanned, nil
			}
			titles, err := d.titles(ctx, row.UserID, r.loc, e.BeginAt, e.EndAt)
			if err != nil {
				return refreshed{}, err
			}
			if len(titles) == 0 {
				return refreshed{cancel: cancelNoConflict}, nil
			}
			return refreshed{text: r.conflictEval(*e, titles)}, nil
		}
		w, gone, err := d.window(ctx, row, key.At, now)
		if err != nil || gone != "" {
			return refreshed{cancel: gone}, err
		}
		if w == nil {
			return asPlanned, nil
		}
		titles, err := d.titles(ctx, row.UserID, r.loc, w.BeginAt, w.EndAt)
		if err != nil {
			return refreshed{}, err
		}
		if len(titles) == 0 {
			return refreshed{cancel: cancelNoConflict}, nil
		}
		return refreshed{text: r.conflictWindow(*w, titles)}, nil

	case KindDailyDigest:
		day, err := time.ParseInLocation("2006-01-02", key.Day, r.loc)
		if err != nil {
			d.log.Warn("dispatch: digest row without a day in its key, sending as planned", "notification_id", row.ID, "dedupe_key", row.DedupeKey)
			return asPlanned, nil
		}
		dayEnd := day.AddDate(0, 0, 1)
		evalRows, err := d.q.ListUserEvaluations(ctx, dbgen.ListUserEvaluationsParams{UserID: row.UserID, FromTs: day, ToTs: dayEnd})
		if err != nil {
			return refreshed{}, fmt.Errorf("evaluations: %w", err)
		}
		var evals []Evaluation
		for _, er := range evalRows {
			evals = append(evals, EvaluationFromRow(er))
		}
		windowRows, err := d.q.ListOpenSlotWindows(ctx, dbgen.ListOpenSlotWindowsParams{UserID: row.UserID, FromTs: day, ToTs: dayEnd})
		if err != nil {
			return refreshed{}, fmt.Errorf("windows: %w", err)
		}
		var windows []Window
		for _, wr := range windowRows {
			windows = append(windows, Window{BeginAt: wr.BeginAt, EndAt: wr.EndAt, Chunks: int(wr.ChunkCount)})
		}
		txt, ok := r.digest(day, evals, windows)
		if !ok {
			return refreshed{cancel: cancelNothingToDigest}, nil
		}
		return refreshed{text: txt}, nil
	}
	return asPlanned, nil
}

// evaluation loads the row's evaluation as the user takes part in it, or
// says why the row must not go out: the evaluation was cancelled, moved
// away from the time the row is about (keyAt, when the key has one), is
// already over, or the user is no longer a participant. A row without an
// evaluation id gives (nil, "", nil).
func (d *Dispatcher) evaluation(ctx context.Context, row dbgen.ListDueNotificationsRow, keyAt, now time.Time) (*Evaluation, string, error) {
	if row.EvaluationID == nil {
		d.log.Warn("dispatch: row without an evaluation, sending as planned", "notification_id", row.ID, "kind", row.Kind)
		return nil, "", nil
	}
	er, err := d.q.GetUserEvaluation(ctx, dbgen.GetUserEvaluationParams{UserID: row.UserID, EvaluationID: *row.EvaluationID})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, cancelNotAParticipant, nil
	}
	if err != nil {
		return nil, "", fmt.Errorf("evaluation %d: %w", *row.EvaluationID, err)
	}
	e := evaluation(er.ID, er.Role, er.BeginAt, er.EndAt, er.ProjectName, er.CorrectorLogin, er.CorrectedLogins, er.CancelledAt)
	switch {
	case e.Cancelled:
		return nil, cancelEvaluationCancelled, nil
	case !keyAt.IsZero() && e.BeginAt.Unix() != keyAt.Unix():
		return nil, cancelEvaluationMoved, nil
	case !e.EndAt.After(now):
		return nil, cancelEvaluationOver, nil
	}
	return &e, "", nil
}

// window loads the open window beginning at keyAt as it is now (its length
// may have changed), or says why the row must not go out: no open window
// begins there any more, or it is already over. A row whose key carries no
// time gives (nil, "", nil).
func (d *Dispatcher) window(ctx context.Context, row dbgen.ListDueNotificationsRow, keyAt, now time.Time) (*Window, string, error) {
	if keyAt.IsZero() {
		d.log.Warn("dispatch: window row without a time in its key, sending as planned", "notification_id", row.ID, "dedupe_key", row.DedupeKey)
		return nil, "", nil
	}
	wr, err := d.q.GetOpenSlotWindow(ctx, dbgen.GetOpenSlotWindowParams{UserID: row.UserID, BeginAt: keyAt})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, cancelWindowClosed, nil
	}
	if err != nil {
		return nil, "", fmt.Errorf("window at %s: %w", keyAt.Format(time.RFC3339), err)
	}
	if !wr.EndAt.After(now) {
		return nil, cancelWindowOver, nil
	}
	return &Window{BeginAt: wr.BeginAt, EndAt: wr.EndAt, Chunks: int(wr.ChunkCount)}, "", nil
}

// titles names the classes and personal events overlapping [from, to) now,
// by the planner's rule.
func (d *Dispatcher) titles(ctx context.Context, userID int64, loc *time.Location, from, to time.Time) ([]string, error) {
	busy, err := loadBusy(ctx, d.q, userID, localDate(from, loc), localDate(to, loc), from, to)
	if err != nil {
		return nil, err
	}
	return overlappingTitles(busy, from, to), nil
}

// localDate is t's calendar date in loc, as the date parameters want it:
// a UTC midnight.
func localDate(t time.Time, loc *time.Location) time.Time {
	lt := t.In(loc)
	return time.Date(lt.Year(), lt.Month(), lt.Day(), 0, 0, 0, 0, time.UTC)
}

// keyParts are the identifying parts of a dedupe key (data-model.md §6):
// the subject's begin time (t… for an evaluation, w… for a window), the
// lead (l…, minutes) and the local day (d…). The key is where a row records
// what it is about, so the dispatcher reads it back from there.
type keyParts struct {
	At   time.Time
	Lead time.Duration
	Day  string
}

func parseKey(key string) keyParts {
	var k keyParts
	parts := strings.Split(key, ":")
	for _, p := range parts[1:] { // parts[0] is the kind
		if len(p) < 2 {
			continue
		}
		rest := p[1:]
		switch p[0] {
		case 't', 'w':
			if n, err := strconv.ParseInt(rest, 10, 64); err == nil {
				k.At = time.Unix(n, 0).UTC()
			}
		case 'l':
			if n, err := strconv.Atoi(rest); err == nil {
				k.Lead = time.Duration(n) * time.Minute
			}
		case 'd':
			k.Day = rest
		}
	}
	return k
}
