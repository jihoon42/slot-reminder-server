// Package schedule merges the four sources of a user's agenda — expanded
// timetable cells, one-off events, evaluations and open slot windows — into
// one sorted list and marks what collides with what (docs/architecture.md
// §5.5). Pure functions over values: no database, no clock.
package schedule

import (
	"sort"
	"time"
)

// Kind of an agenda item, in the order items with the same start are listed.
type Kind int

const (
	KindClass Kind = iota
	KindEvent
	KindEvaluation
	KindWindow
)

func (k Kind) String() string {
	switch k {
	case KindClass:
		return "class"
	case KindEvent:
		return "event"
	case KindEvaluation:
		return "evaluation"
	case KindWindow:
		return "slot_window"
	}
	return "unknown"
}

// Class is one concrete occurrence of a weekly timetable cell.
type Class struct {
	ItemID      int64
	TimetableID int64
	Title       string
	Color       *string
	Location    *string
	StartsAt    time.Time
	EndsAt      time.Time
}

// Event is a one-off personal event.
type Event struct {
	ID       int64
	Title    string
	StartsAt time.Time
	EndsAt   time.Time
	AllDay   bool
	Location *string
	Memo     *string
	Color    *string
}

// Evaluation is one of the user's evaluations as the API shows it.
type Evaluation struct {
	ID              int64
	Role            string // corrector | corrected
	BeginAt         time.Time
	EndAt           time.Time
	DurationSeconds int
	ProjectID       *int64
	ProjectName     *string
	ProjectSlug     *string
	TeamID          int64
	TeamName        *string
	CorrectorLogin  *string // nil when the intra hides the corrector
	CorrectedLogins []string
	FinalMark       *int
	FlagName        *string
	FilledAt        *time.Time
	CancelledAt     *time.Time
	Conflicts       []Conflict // filled by Merge / Attach
}

// Status is the API's derived evaluation status.
func (e Evaluation) Status() string {
	switch {
	case e.CancelledAt != nil:
		return "cancelled"
	case e.FilledAt != nil:
		return "completed"
	default:
		return "scheduled"
	}
}

// Window is a run of open (unbooked) slot chunks.
type Window struct {
	BeginAt    time.Time
	EndAt      time.Time
	ChunkCount int
	Conflicts  []Conflict
}

// Conflict is a class or event that collides with an evaluation or a window
// (Collides).
type Conflict struct {
	Kind     Kind // KindClass or KindEvent
	ID       int64
	Title    string
	StartsAt time.Time
	EndsAt   time.Time
}

// Item is one entry of the merged agenda; exactly one pointer is set.
type Item struct {
	Kind       Kind
	StartsAt   time.Time
	EndsAt     time.Time
	Class      *Class
	Event      *Event
	Evaluation *Evaluation
	Window     *Window
}

// Merge keeps what intersects [from, to), attaches conflicts to evaluations
// and windows, and returns everything ordered by start time (then kind,
// then id). Inputs are not modified.
func Merge(from, to time.Time, classes []Class, events []Event, evals []Evaluation, windows []Window) []Item {
	var items []Item
	for i := range classes {
		c := classes[i]
		if overlaps(c.StartsAt, c.EndsAt, from, to) {
			items = append(items, Item{Kind: KindClass, StartsAt: c.StartsAt, EndsAt: c.EndsAt, Class: &c})
		}
	}
	for i := range events {
		e := events[i]
		if overlaps(e.StartsAt, e.EndsAt, from, to) {
			items = append(items, Item{Kind: KindEvent, StartsAt: e.StartsAt, EndsAt: e.EndsAt, Event: &e})
		}
	}
	for i := range evals {
		e := evals[i]
		if overlaps(e.BeginAt, e.EndAt, from, to) {
			e.Conflicts = Conflicts(e.BeginAt, e.EndAt, classes, events)
			items = append(items, Item{Kind: KindEvaluation, StartsAt: e.BeginAt, EndsAt: e.EndAt, Evaluation: &e})
		}
	}
	for i := range windows {
		w := windows[i]
		if overlaps(w.BeginAt, w.EndAt, from, to) {
			w.Conflicts = Conflicts(w.BeginAt, w.EndAt, classes, events)
			items = append(items, Item{Kind: KindWindow, StartsAt: w.BeginAt, EndsAt: w.EndAt, Window: &w})
		}
	}
	sort.SliceStable(items, func(i, j int) bool {
		a, b := items[i], items[j]
		if !a.StartsAt.Equal(b.StartsAt) {
			return a.StartsAt.Before(b.StartsAt)
		}
		if a.Kind != b.Kind {
			return a.Kind < b.Kind
		}
		return a.id() < b.id()
	})
	return items
}

// Conflicts lists the classes and events colliding with [start, end), earliest
// first. A class and an event are both listed even when they coincide.
func Conflicts(start, end time.Time, classes []Class, events []Event) []Conflict {
	var out []Conflict
	for _, c := range classes {
		if Collides(c.StartsAt, c.EndsAt, false, start, end) { // a class always has a time of day
			out = append(out, Conflict{Kind: KindClass, ID: c.ItemID, Title: c.Title, StartsAt: c.StartsAt, EndsAt: c.EndsAt})
		}
	}
	for _, e := range events {
		if Collides(e.StartsAt, e.EndsAt, e.AllDay, start, end) {
			out = append(out, Conflict{Kind: KindEvent, ID: e.ID, Title: e.Title, StartsAt: e.StartsAt, EndsAt: e.EndsAt})
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		if !out[i].StartsAt.Equal(out[j].StartsAt) {
			return out[i].StartsAt.Before(out[j].StartsAt)
		}
		if out[i].Kind != out[j].Kind {
			return out[i].Kind < out[j].Kind
		}
		return out[i].ID < out[j].ID
	})
	return out
}

// Collides is the conflict rule, shared by Conflicts and the conflict
// notices (notify.Plan): a class or personal event over [startsAt, endsAt)
// collides with an evaluation or slot window over [from, to) when the two
// overlap — unless the event is all-day. An all-day event marks a date, not
// a time of day (Google Calendar and Outlook show them as free by default);
// a day the user is really away is entered as a timed event.
func Collides(startsAt, endsAt time.Time, allDay bool, from, to time.Time) bool {
	return !allDay && overlaps(startsAt, endsAt, from, to)
}

// overlaps reports whether the half-open ranges [aStart, aEnd) and
// [bStart, bEnd) intersect — the same rule as tstzrange(a) && tstzrange(b),
// so back-to-back blocks (10:00–11:00, 11:00–12:00) do not collide.
func overlaps(aStart, aEnd, bStart, bEnd time.Time) bool {
	return aStart.Before(bEnd) && bStart.Before(aEnd)
}

func (it Item) id() int64 {
	switch it.Kind {
	case KindClass:
		return it.Class.ItemID
	case KindEvent:
		return it.Event.ID
	case KindEvaluation:
		return it.Evaluation.ID
	default:
		return 0
	}
}
