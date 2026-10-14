// Package notify turns what a sync observed into notification rows and sends
// the due rows to the phones (docs/architecture.md §5.3, §5.4).
//
// Plan is a pure function: every input is a value, so the rules are tested
// with tables. Hook feeds it from the database inside the sync transaction;
// Dispatcher drains the resulting outbox, rendering each row once more from
// the database just before it goes out (refresh.go).
package notify

import (
	"fmt"
	"sort"
	"time"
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

	// The exam kinds (2026-10-14). Planned only when Input.ExamNotices: the
	// 1.0 app decodes the history with a closed enum and would fail on them.
	KindExamReminder Kind = "exam_reminder"  // an exam the user is registered for begins in a lead's time
	KindExamConflict Kind = "exam_conflict"  // the exam overlaps a class or a personal event
	KindExamSlotOpen Kind = "exam_slot_open" // the user has a slot open during their own exam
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

// Exam is one exam session the user is registered for, as the mirror knows
// it (exam_registrations joined to exams).
type Exam struct {
	ID       int64
	Name     string
	BeginAt  time.Time
	EndAt    time.Time
	Location string // "" when the intra gives none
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
	Windows     []Window // open windows inside WindowHorizon, or up to the last exam's end when there are exams
	Busy        []Busy   // classes and personal events inside ReminderHorizon
	// Exams the user is registered for that are running or upcoming inside
	// ExamSlotHorizon, in time order. Their rows are planned only when
	// ExamNotices is set: the account's recent installs all run app 1.1.0
	// or later (versions.go), the first app that knows the exam kinds.
	Exams       []Exam
	ExamNotices bool
}

// Candidate is one notifications row to insert (dedupe_key decides whether
// it is new). Title and Body are rendered as of Input.Now; the dispatcher
// renders them again from the database when the row is sent.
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
	// OpenWindows are the begin times of the open windows the plan saw.
	// A pending slot reminder or window conflict notice keyed on any other
	// time is about a window that closed, or lost its first chunks (it is
	// then planned anew under its new begin time), and is cancelled.
	OpenWindows []time.Time
	// Exams and Windows are what the plan saw of them, for the exam rows:
	// a pending exam row whose exam is no longer among these at the time its
	// key names, or whose window is not open over the exam any more, is
	// cancelled (vanishedExamRows).
	Exams   []Exam
	Windows []Window
}

const (
	// ReminderHorizon bounds how far ahead evaluation reminders and conflict
	// notices are planned; the sync window is 30 days but planning further
	// than a week only grows the pending queue.
	ReminderHorizon = 7 * 24 * time.Hour
	// WindowHorizon does the same for open-slot reminders.
	WindowHorizon = 48 * time.Hour
	// ExamSlotHorizon bounds how far ahead a slot open during one's own
	// exam is noticed: the slot mirror's own horizon, since the notice goes
	// out at once and the row is cheap, and a slot left open during an exam
	// in three weeks is as wrong as one tomorrow.
	ExamSlotHorizon = 30 * 24 * time.Hour
	// DigestLeeway: the daily digest row is only created this close to its
	// send time. Its text is rendered again when it is sent, so this is not
	// about freshness: a row made a day ahead would, on every day with
	// nothing to tell, end up cancelled in the user's history.
	DigestLeeway = 90 * time.Minute
)

// Plan computes the notification candidates for one sync. It is
// deterministic: the same input gives the same output in the same order.
func Plan(in Input) Output {
	p := &planner{in: in, evals: map[int64]Evaluation{}}
	if p.in.Location == nil {
		p.in.Location = time.UTC
	}
	p.r = newRenderer(in.Now, in.Locale, p.in.Location)
	for _, e := range in.Evaluations {
		p.evals[e.ID] = e
	}
	for _, w := range in.Windows {
		p.out.OpenWindows = append(p.out.OpenWindows, w.BeginAt)
	}
	p.out.Exams, p.out.Windows = in.Exams, in.Windows
	p.events()
	p.reminders()
	p.slotReminders()
	p.conflicts()
	p.examRows()
	p.digest()
	return p.out
}

type planner struct {
	in    Input
	r     renderer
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
			p.add(Candidate{Kind: KindEvalCreated, DedupeKey: fmt.Sprintf("eval_created:u%d:e%d", p.in.UserID, id),
				EvaluationID: &id, ScheduledFor: p.quiet(p.in.Now), Data: evalData(id)}, p.r.evalCreated(e))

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
				Data: evalData(id)}, p.r.evalCancelled(e, begin))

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
				Data: evalData(id)}, p.r.evalRescheduled(e, ev.PreviousBeginAt, begin))

		case EventTokenInvalid:
			day := p.in.Now.In(p.in.Location).Format("2006-01-02")
			p.add(Candidate{Kind: KindIntraTokenInvalid,
				DedupeKey:    fmt.Sprintf("intra_token_invalid:u%d:d%s", p.in.UserID, day),
				ScheduledFor: p.quiet(p.in.Now),
				Data:         map[string]any{"action": "login"}}, p.r.tokenInvalid())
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
			p.add(Candidate{Kind: KindEvalReminder,
				DedupeKey: fmt.Sprintf("eval_reminder:u%d:e%d:t%d:l%d", p.in.UserID, id, e.BeginAt.Unix(),
					int(lead/time.Minute)),
				EvaluationID: &id, ScheduledFor: at, // reminders ignore quiet hours
				Data: evalData(id)}, p.r.evalReminder(e, lead))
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
				Data:         windowData(w)}, p.r.slotReminder(w, lead))
		}
	}
}

// ---------------------------------------------------------------- conflicts

func (p *planner) conflicts() {
	if !p.in.Settings.NotifyConflict || len(p.in.Busy) == 0 {
		return
	}
	for _, e := range p.upcoming(ReminderHorizon) {
		titles := overlappingTitles(p.in.Busy, e.BeginAt, e.EndAt)
		if len(titles) == 0 {
			continue
		}
		id := e.ID
		p.add(Candidate{Kind: KindConflict,
			DedupeKey:    fmt.Sprintf("conflict:u%d:e%d:t%d", p.in.UserID, id, e.BeginAt.Unix()),
			EvaluationID: &id, ScheduledFor: p.quiet(p.in.Now),
			Data: evalData(id)}, p.r.conflictEval(e, titles))
	}
	for _, w := range p.in.Windows {
		if !w.BeginAt.After(p.in.Now) || w.BeginAt.Sub(p.in.Now) > WindowHorizon {
			continue
		}
		titles := overlappingTitles(p.in.Busy, w.BeginAt, w.EndAt)
		if len(titles) == 0 {
			continue
		}
		p.add(Candidate{Kind: KindConflict,
			DedupeKey:    fmt.Sprintf("conflict:u%d:w%d", p.in.UserID, w.BeginAt.Unix()),
			ScheduledFor: p.quiet(p.in.Now),
			Data:         windowData(w)}, p.r.conflictWindow(w, titles))
	}
}

// ---------------------------------------------------------------- exams

// examRows plans the three exam kinds, for an account whose app knows
// them: reminders on the evaluation leads (an exam is an evaluation one
// cannot miss; the settings have no leads of their own and the 1.0 app
// could not send them), a conflict notice under the conflict toggle, and
// the notice about a slot open during the exam, always: someone books it,
// and the evaluation then has to be cancelled (roadmap §1).
func (p *planner) examRows() {
	if !p.in.ExamNotices {
		return
	}
	for _, x := range p.upcomingExams(ReminderHorizon) {
		for _, lead := range p.in.Settings.EvalReminderLeads {
			at := x.BeginAt.Add(-lead)
			if !at.After(p.in.Now) {
				continue
			}
			p.add(Candidate{Kind: KindExamReminder,
				DedupeKey:    fmt.Sprintf("exam_reminder:u%d:x%d:t%d:l%d", p.in.UserID, x.ID, x.BeginAt.Unix(), int(lead/time.Minute)),
				ScheduledFor: at, // reminders ignore quiet hours
				Data:         examData(x)}, p.r.examReminder(x, lead))
		}
		if p.in.Settings.NotifyConflict {
			if titles := overlappingTitles(p.in.Busy, x.BeginAt, x.EndAt); len(titles) > 0 {
				p.add(Candidate{Kind: KindExamConflict,
					DedupeKey:    fmt.Sprintf("exam_conflict:u%d:x%d:t%d", p.in.UserID, x.ID, x.BeginAt.Unix()),
					ScheduledFor: p.quiet(p.in.Now),
					Data:         examData(x)}, p.r.examConflict(x, titles))
			}
		}
	}
	for _, x := range p.in.Exams {
		if !x.EndAt.After(p.in.Now) || x.BeginAt.Sub(p.in.Now) > ExamSlotHorizon {
			continue
		}
		for _, w := range p.in.Windows {
			if !w.EndAt.After(p.in.Now) || !w.BeginAt.Before(x.EndAt) || !x.BeginAt.Before(w.EndAt) {
				continue
			}
			data := examData(x)
			for k, v := range windowData(w) {
				data[k] = v
			}
			p.add(Candidate{Kind: KindExamSlotOpen,
				DedupeKey:    fmt.Sprintf("exam_slot_open:u%d:x%d:w%d", p.in.UserID, x.ID, w.BeginAt.Unix()),
				ScheduledFor: p.quiet(p.in.Now),
				Data:         data}, p.r.examSlotOpen(x, w))
		}
	}
}

// upcomingExams lists the registered exams beginning after now and within
// horizon, in time order.
func (p *planner) upcomingExams(horizon time.Duration) []Exam {
	var out []Exam
	for _, x := range p.in.Exams {
		if !x.BeginAt.After(p.in.Now) || x.BeginAt.Sub(p.in.Now) > horizon {
			continue
		}
		out = append(out, x)
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].BeginAt.Before(out[j].BeginAt) })
	return out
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
	day := time.Date(at.Year(), at.Month(), at.Day(), 0, 0, 0, 0, p.in.Location)
	txt, ok := p.r.digest(day, p.in.Evaluations, p.in.Windows, p.in.Exams)
	if !ok {
		return // nothing that day: no digest rather than an empty one
	}
	p.add(Candidate{Kind: KindDailyDigest,
		DedupeKey:    fmt.Sprintf("daily_digest:u%d:d%s", p.in.UserID, at.Format("2006-01-02")),
		ScheduledFor: at, // the user chose this time; quiet hours do not move it
		Data:         map[string]any{"date": at.Format("2006-01-02")}}, txt)
}

// ---------------------------------------------------------------- helpers

func (p *planner) add(c Candidate, txt text) {
	c.Title, c.Body = txt.Title, txt.Body
	p.out.Candidates = append(p.out.Candidates, c)
}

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

func examData(x Exam) map[string]any { return map[string]any{"exam_id": x.ID} }

func windowData(w Window) map[string]any {
	return map[string]any{"window_begin": w.BeginAt.UTC().Format(time.RFC3339), "window_end": w.EndAt.UTC().Format(time.RFC3339)}
}
