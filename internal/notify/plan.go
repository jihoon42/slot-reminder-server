// Package notify turns what a sync observed into notification rows and sends
// the due rows to the phones (docs/architecture.md §5.3, §5.4).
//
// Plan is a pure function: every input is a value, so the rules are tested
// with tables. Hook feeds it from the database inside the sync transaction;
// Dispatcher drains the resulting outbox.
package notify

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/jihoon42/slot-reminder-server/internal/i18n"
	"github.com/jihoon42/slot-reminder-server/internal/schedule"
)

// Kind is notifications.kind.
type Kind string

const (
	KindEvalCreated       Kind = "eval_created"
	KindEvalCancelled     Kind = "eval_cancelled"
	KindEvalRescheduled   Kind = "eval_rescheduled"
	KindEvalReminder      Kind = "eval_reminder"
	KindSlotReminder      Kind = "slot_reminder"
	KindConflict          Kind = "conflict"
	KindDailyDigest       Kind = "daily_digest"
	KindIntraTokenInvalid Kind = "intra_token_invalid"
)

// Role is the user's side of an evaluation, as evaluation_participants.role.
type Role string

const (
	RoleCorrector Role = "corrector"
	RoleCorrected Role = "corrected"
)

// EventKind mirrors syncer.EventKind without importing it, so Plan stays free
// of the engine.
type EventKind string

const (
	EventEvaluationCreated     EventKind = "evaluation_created"
	EventEvaluationCancelled   EventKind = "evaluation_cancelled"
	EventEvaluationRescheduled EventKind = "evaluation_rescheduled"
	EventTokenInvalid          EventKind = "token_invalid"
)

// Event is one change the sync engine noticed for this user.
type Event struct {
	Kind            EventKind
	EvaluationID    int64
	Role            Role
	BeginAt         time.Time
	PreviousBeginAt time.Time // rescheduled only
}

// Evaluation is one of the user's evaluations as the mirror knows it.
type Evaluation struct {
	ID         int64
	Role       Role
	BeginAt    time.Time
	EndAt      time.Time
	Project    string   // "" when the project is not known yet
	Corrector  string   // login; "" when the intra hides it
	Correcteds []string // logins
	Cancelled  bool
}

// Window is a run of open (unbooked) slot chunks.
type Window struct {
	BeginAt time.Time
	EndAt   time.Time
	Chunks  int
}

// Busy is something on the user's own calendar: a class occurrence or a
// personal event. Only used to detect conflicts.
type Busy struct {
	Title    string
	StartsAt time.Time
	EndsAt   time.Time
	AllDay   bool // personal all-day event: never a conflict (schedule.Collides)
}

// QuietHours is a local-time interval [Start, End) in minutes after
// midnight; Start > End wraps past midnight.
type QuietHours struct {
	Start, End int
}

// Settings is notification_settings as values.
type Settings struct {
	EvalReminderLeads   []time.Duration
	SlotReminderLeads   []time.Duration
	NotifyEvalCreated   bool
	NotifyEvalCancelled bool
	NotifyConflict      bool
	DailyDigestMinute   *int // local minute of day; nil = off
	QuietHours          *QuietHours
}

// Input is everything Plan looks at.
type Input struct {
	UserID   int64
	Now      time.Time
	Location *time.Location // users.timezone
	Locale   string         // users.locale
	Settings Settings
	Events   []Event
	// Evaluations the user takes part in inside the sync window, cancelled
	// ones included (an event may refer to one).
	Evaluations []Evaluation
	Windows     []Window // open windows inside WindowHorizon
	Busy        []Busy   // classes and personal events inside ReminderHorizon
}

// Candidate is one notifications row to insert (dedupe_key decides whether
// it is new).
type Candidate struct {
	Kind         Kind
	DedupeKey    string
	EvaluationID *int64
	ScheduledFor time.Time
	Title        string
	Body         string
	Data         map[string]any
}

// Output is what the caller writes: cancellations first, then candidates.
type Output struct {
	Candidates []Candidate
	// CancelEvaluations lists evaluations whose pending reminders and
	// conflict notices must be cancelled before the candidates go in.
	CancelEvaluations []int64
}

const (
	// ReminderHorizon bounds how far ahead evaluation reminders and conflict
	// notices are planned; the sync window is 30 days but planning further
	// than a week only grows the pending queue.
	ReminderHorizon = 7 * 24 * time.Hour
	// WindowHorizon does the same for open-slot reminders.
	WindowHorizon = 48 * time.Hour
	// DigestLeeway: the daily digest row is only created this close to its
	// send time, so its content is at most one sync interval stale.
	DigestLeeway = 90 * time.Minute
)

// Plan computes the notification candidates for one sync. It is
// deterministic: the same input gives the same output in the same order.
func Plan(in Input) Output {
	p := &planner{in: in, evals: map[int64]Evaluation{}}
	if p.in.Location == nil {
		p.in.Location = time.UTC
	}
	for _, e := range in.Evaluations {
		p.evals[e.ID] = e
	}
	p.events()
	p.reminders()
	p.slotReminders()
	p.conflicts()
	p.digest()
	return p.out
}

type planner struct {
	in    Input
	evals map[int64]Evaluation
	out   Output
}

// ---------------------------------------------------------------- events

func (p *planner) events() {
	s := p.in.Settings
	for _, ev := range p.in.Events {
		e, known := p.evals[ev.EvaluationID]
		if !known {
			e = Evaluation{ID: ev.EvaluationID, Role: ev.Role, BeginAt: ev.BeginAt}
		}
		if e.Role == "" {
			e.Role = ev.Role
		}
		id := ev.EvaluationID
		switch ev.Kind {
		case EventEvaluationCreated:
			if !s.NotifyEvalCreated {
				continue
			}
			args := p.evalArgs(e, e.BeginAt)
			p.add(Candidate{Kind: KindEvalCreated, DedupeKey: fmt.Sprintf("eval_created:u%d:e%d", p.in.UserID, id),
				EvaluationID: &id, ScheduledFor: p.quiet(p.in.Now),
				Title: p.t(byRole(e, i18n.MsgEvalCreatedCorrectorTitle, i18n.MsgEvalCreatedCorrectedTitle), args),
				Body:  p.t(byRole(e, i18n.MsgEvalCreatedCorrectorBody, i18n.MsgEvalCreatedCorrectedBody), args),
				Data:  evalData(id)})

		case EventEvaluationCancelled:
			p.out.CancelEvaluations = append(p.out.CancelEvaluations, id)
			if !s.NotifyEvalCancelled {
				continue
			}
			begin := ev.BeginAt
			if begin.IsZero() {
				begin = e.BeginAt
			}
			p.add(Candidate{Kind: KindEvalCancelled,
				DedupeKey:    fmt.Sprintf("eval_cancelled:u%d:e%d:t%d", p.in.UserID, id, begin.Unix()),
				EvaluationID: &id, ScheduledFor: p.in.Now, // time-sensitive: never deferred
				Title: p.t(i18n.MsgEvalCancelledTitle, nil),
				Body:  p.t(i18n.MsgEvalCancelledBody, i18n.Args{"when": p.when(begin), "project": p.project(e)}),
				Data:  evalData(id)})

		case EventEvaluationRescheduled:
			p.out.CancelEvaluations = append(p.out.CancelEvaluations, id)
			if !s.NotifyEvalCreated && !s.NotifyEvalCancelled {
				continue
			}
			begin := ev.BeginAt
			if begin.IsZero() {
				begin = e.BeginAt
			}
			p.add(Candidate{Kind: KindEvalRescheduled,
				DedupeKey:    fmt.Sprintf("eval_rescheduled:u%d:e%d:t%d", p.in.UserID, id, begin.Unix()),
				EvaluationID: &id, ScheduledFor: p.in.Now, // the new time may be soon: never deferred
				Title: p.t(i18n.MsgEvalRescheduledTitle, nil),
				Body: p.t(i18n.MsgEvalRescheduledBody, i18n.Args{"project": p.project(e),
					"prev": p.when(ev.PreviousBeginAt), "when": p.when(begin)}),
				Data: evalData(id)})

		case EventTokenInvalid:
			day := p.in.Now.In(p.in.Location).Format("2006-01-02")
			p.add(Candidate{Kind: KindIntraTokenInvalid,
				DedupeKey:    fmt.Sprintf("intra_token_invalid:u%d:d%s", p.in.UserID, day),
				ScheduledFor: p.quiet(p.in.Now),
				Title:        p.t(i18n.MsgIntraTokenInvalidTitle, nil),
				Body:         p.t(i18n.MsgIntraTokenInvalidBody, nil),
				Data:         map[string]any{"action": "login"}})
		}
	}
}

// ---------------------------------------------------------------- reminders

func (p *planner) reminders() {
	for _, e := range p.upcoming(ReminderHorizon) {
		for _, lead := range p.in.Settings.EvalReminderLeads {
			at := e.BeginAt.Add(-lead)
			if !at.After(p.in.Now) {
				continue
			}
			id := e.ID
			args := p.evalArgs(e, e.BeginAt)
			args["lead"] = i18n.Duration(p.in.Locale, lead)
			p.add(Candidate{Kind: KindEvalReminder,
				DedupeKey: fmt.Sprintf("eval_reminder:u%d:e%d:t%d:l%d", p.in.UserID, id, e.BeginAt.Unix(),
					int(lead/time.Minute)),
				EvaluationID: &id, ScheduledFor: at, // reminders ignore quiet hours
				Title: p.t(i18n.MsgEvalReminderTitle, args),
				Body:  p.t(byRole(e, i18n.MsgEvalReminderCorrectorBody, i18n.MsgEvalReminderCorrectedBody), args),
				Data:  evalData(id)})
		}
	}
}

func (p *planner) slotReminders() {
	for _, w := range p.in.Windows {
		if !w.BeginAt.After(p.in.Now) || w.BeginAt.Sub(p.in.Now) > WindowHorizon {
			continue
		}
		for _, lead := range p.in.Settings.SlotReminderLeads {
			at := w.BeginAt.Add(-lead)
			if !at.After(p.in.Now) {
				continue
			}
			p.add(Candidate{Kind: KindSlotReminder,
				DedupeKey:    fmt.Sprintf("slot_reminder:u%d:t%d:l%d", p.in.UserID, w.BeginAt.Unix(), int(lead/time.Minute)),
				ScheduledFor: at,
				Title:        p.t(i18n.MsgSlotReminderTitle, i18n.Args{"lead": i18n.Duration(p.in.Locale, lead)}),
				Body: p.t(i18n.MsgSlotReminderBody, i18n.Args{"when": p.when(w.BeginAt),
					"span": i18n.Duration(p.in.Locale, w.EndAt.Sub(w.BeginAt))}),
				Data: windowData(w)})
		}
	}
}

// ---------------------------------------------------------------- conflicts

func (p *planner) conflicts() {
	if !p.in.Settings.NotifyConflict || len(p.in.Busy) == 0 {
		return
	}
	for _, e := range p.upcoming(ReminderHorizon) {
		titles := p.overlapping(e.BeginAt, e.EndAt)
		if len(titles) == 0 {
			continue
		}
		id := e.ID
		p.add(Candidate{Kind: KindConflict,
			DedupeKey:    fmt.Sprintf("conflict:u%d:e%d:t%d", p.in.UserID, id, e.BeginAt.Unix()),
			EvaluationID: &id, ScheduledFor: p.quiet(p.in.Now),
			Title: p.t(i18n.MsgConflictTitle, nil),
			Body: p.t(i18n.MsgConflictEvalBody, i18n.Args{"when": p.when(e.BeginAt), "project": p.project(e),
				"titles": strings.Join(titles, ", ")}),
			Data: evalData(id)})
	}
	for _, w := range p.in.Windows {
		if !w.BeginAt.After(p.in.Now) || w.BeginAt.Sub(p.in.Now) > WindowHorizon {
			continue
		}
		titles := p.overlapping(w.BeginAt, w.EndAt)
		if len(titles) == 0 {
			continue
		}
		p.add(Candidate{Kind: KindConflict,
			DedupeKey:    fmt.Sprintf("conflict:u%d:w%d", p.in.UserID, w.BeginAt.Unix()),
			ScheduledFor: p.quiet(p.in.Now),
			Title:        p.t(i18n.MsgConflictTitle, nil),
			Body:         p.t(i18n.MsgConflictWindowBody, i18n.Args{"when": p.when(w.BeginAt), "titles": strings.Join(titles, ", ")}),
			Data:         windowData(w)})
	}
}

// overlapping returns the titles of busy items colliding with [from, to),
// by the agenda's rule (schedule.Collides): half-open ranges, all-day events
// left out.
func (p *planner) overlapping(from, to time.Time) []string {
	var titles []string
	seen := map[string]bool{}
	for _, b := range p.in.Busy {
		if schedule.Collides(b.StartsAt, b.EndsAt, b.AllDay, from, to) && !seen[b.Title] {
			seen[b.Title] = true
			titles = append(titles, b.Title)
		}
	}
	return titles
}

// ---------------------------------------------------------------- digest

func (p *planner) digest() {
	minute := p.in.Settings.DailyDigestMinute
	if minute == nil {
		return
	}
	now := p.in.Now.In(p.in.Location)
	at := time.Date(now.Year(), now.Month(), now.Day(), 0, *minute, 0, 0, p.in.Location)
	if !at.After(now) {
		at = at.AddDate(0, 0, 1)
	}
	if at.Sub(now) > DigestLeeway {
		return
	}
	dayStart := time.Date(at.Year(), at.Month(), at.Day(), 0, 0, 0, 0, p.in.Location)
	dayEnd := dayStart.AddDate(0, 0, 1)
	type line struct {
		at   time.Time
		text string
	}
	var lines []line
	evals := 0
	for _, e := range p.in.Evaluations {
		if e.Cancelled || e.BeginAt.Before(dayStart) || !e.BeginAt.Before(dayEnd) {
			continue
		}
		evals++
		role := i18n.MsgRoleCorrected
		if e.Role == RoleCorrector {
			role = i18n.MsgRoleCorrector
		}
		lines = append(lines, line{e.BeginAt, p.t(i18n.MsgDailyDigestEvalLine, i18n.Args{
			"clock": i18n.Clock(p.in.Locale, e.BeginAt, p.in.Location), "project": p.project(e), "role": p.t(role, nil)})})
	}
	windows := 0
	for _, w := range p.in.Windows {
		if w.BeginAt.Before(dayStart) || !w.BeginAt.Before(dayEnd) {
			continue
		}
		windows++
		lines = append(lines, line{w.BeginAt, p.t(i18n.MsgDailyDigestWindowLine, i18n.Args{
			"clock": i18n.Clock(p.in.Locale, w.BeginAt, p.in.Location),
			"span":  i18n.Duration(p.in.Locale, w.EndAt.Sub(w.BeginAt))})})
	}
	if len(lines) == 0 {
		return // nothing that day: no digest rather than an empty one
	}
	sort.SliceStable(lines, func(i, j int) bool { return lines[i].at.Before(lines[j].at) })
	body := []string{p.t(i18n.MsgDailyDigestSummary, i18n.Args{"evals": fmt.Sprint(evals), "windows": fmt.Sprint(windows)})}
	for _, l := range lines {
		body = append(body, l.text)
	}
	p.add(Candidate{Kind: KindDailyDigest,
		DedupeKey:    fmt.Sprintf("daily_digest:u%d:d%s", p.in.UserID, at.Format("2006-01-02")),
		ScheduledFor: at, // the user chose this time; quiet hours do not move it
		Title:        p.t(i18n.MsgDailyDigestTitle, nil),
		Body:         strings.Join(body, "\n"),
		Data:         map[string]any{"date": at.Format("2006-01-02")}})
}

// ---------------------------------------------------------------- helpers

func (p *planner) add(c Candidate) { p.out.Candidates = append(p.out.Candidates, c) }

// upcoming lists the user's not-cancelled evaluations starting after now
// and within horizon, in time order.
func (p *planner) upcoming(horizon time.Duration) []Evaluation {
	var out []Evaluation
	for _, e := range p.in.Evaluations {
		if e.Cancelled || !e.BeginAt.After(p.in.Now) || e.BeginAt.Sub(p.in.Now) > horizon {
			continue
		}
		out = append(out, e)
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].BeginAt.Before(out[j].BeginAt) })
	return out
}

func (p *planner) t(key string, args i18n.Args) string { return i18n.T(p.in.Locale, key, args) }

func (p *planner) when(t time.Time) string {
	return i18n.When(p.in.Locale, t, p.in.Now, p.in.Location)
}

func (p *planner) project(e Evaluation) string {
	if e.Project == "" {
		return p.t(i18n.MsgProjectUnknown, nil)
	}
	return e.Project
}

// who names the other side of an evaluation from the user's point of view.
func (p *planner) who(e Evaluation) string {
	if e.Role == RoleCorrector {
		if len(e.Correcteds) == 0 {
			return p.t(i18n.MsgWhoHidden, nil)
		}
		return strings.Join(e.Correcteds, ", ")
	}
	if e.Corrector == "" {
		return p.t(i18n.MsgWhoHidden, nil)
	}
	return e.Corrector
}

// evalArgs is the placeholder set every evaluation message uses.
func (p *planner) evalArgs(e Evaluation, begin time.Time) i18n.Args {
	return i18n.Args{"when": p.when(begin), "project": p.project(e), "who": p.who(e)}
}

// byRole picks the message key for the user's side of the evaluation.
func byRole(e Evaluation, corrector, corrected string) string {
	if e.Role == RoleCorrector {
		return corrector
	}
	return corrected
}

// quiet defers t to the end of the user's quiet hours when it falls inside
// them. Callers that must not wait (reminders, cancellations) skip it.
func (p *planner) quiet(t time.Time) time.Time {
	q := p.in.Settings.QuietHours
	if q == nil || q.Start == q.End {
		return t
	}
	lt := t.In(p.in.Location)
	m := lt.Hour()*60 + lt.Minute()
	midnight := time.Date(lt.Year(), lt.Month(), lt.Day(), 0, 0, 0, 0, p.in.Location)
	end := midnight.Add(time.Duration(q.End) * time.Minute)
	switch {
	case q.Start < q.End: // same day, e.g. 13:00–14:00
		if m >= q.Start && m < q.End {
			return end
		}
	default: // wraps midnight, e.g. 23:00–08:00
		if m >= q.Start {
			return end.AddDate(0, 0, 1)
		}
		if m < q.End {
			return end
		}
	}
	return t
}

func evalData(id int64) map[string]any { return map[string]any{"evaluation_id": id} }

func windowData(w Window) map[string]any {
	return map[string]any{"window_begin": w.BeginAt.UTC().Format(time.RFC3339), "window_end": w.EndAt.UTC().Format(time.RFC3339)}
}
