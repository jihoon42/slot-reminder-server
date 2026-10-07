package schedule

import (
	"testing"
	"time"
)

var base = time.Date(2026, 9, 16, 0, 0, 0, 0, time.UTC) // Wednesday

func at(h, m int) time.Time {
	return base.Add(time.Duration(h)*time.Hour + time.Duration(m)*time.Minute)
}

func TestMergeOrdersAndClipsToTheRange(t *testing.T) {
	classes := []Class{
		{ItemID: 1, TimetableID: 1, Title: "운영체제", StartsAt: at(9, 0), EndsAt: at(10, 30)},
		{ItemID: 2, TimetableID: 1, Title: "알고리즘", StartsAt: at(14, 0), EndsAt: at(15, 0)},
		{ItemID: 3, TimetableID: 1, Title: "어제 수업", StartsAt: at(-10, 0), EndsAt: at(-9, 0)}, // before the range
	}
	events := []Event{
		{ID: 10, Title: "치과", StartsAt: at(14, 0), EndsAt: at(14, 30)},
		{ID: 11, Title: "밤샘", StartsAt: at(23, 0), EndsAt: at(25, 0)}, // straddles the end: kept
	}
	evals := []Evaluation{
		{ID: 100, Role: "corrected", BeginAt: at(14, 0), EndAt: at(14, 30)},
		{ID: 99, Role: "corrector", BeginAt: at(14, 0), EndAt: at(15, 0)},
		{ID: 98, Role: "corrector", BeginAt: at(24, 0), EndAt: at(25, 0)}, // starts at the exclusive end: dropped
	}
	windows := []Window{{BeginAt: at(16, 0), EndAt: at(18, 0), ChunkCount: 8}}

	items := Merge(at(0, 0), at(24, 0), classes, events, evals, windows)
	got := make([]string, 0, len(items))
	for _, it := range items {
		got = append(got, it.Kind.String()+"@"+it.StartsAt.Format("15:04"))
	}
	want := []string{"class@09:00", "class@14:00", "event@14:00", "evaluation@14:00", "evaluation@14:00", "slot_window@16:00", "event@23:00"}
	if len(got) != len(want) {
		t.Fatalf("items: %v", got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("items: %v, want %v", got, want)
		}
	}
	// Same start and kind: ascending id.
	if items[3].Evaluation.ID != 99 || items[4].Evaluation.ID != 100 {
		t.Errorf("evaluation order: %d, %d", items[3].Evaluation.ID, items[4].Evaluation.ID)
	}
	// Conflicts were attached, earliest first, classes before events at the same start.
	c := items[3].Evaluation.Conflicts
	if len(c) != 2 || c[0].Kind != KindClass || c[0].Title != "알고리즘" || c[1].Kind != KindEvent || c[1].ID != 10 {
		t.Errorf("conflicts of evaluation 99: %+v", c)
	}
	if n := len(items[4].Evaluation.Conflicts); n != 2 {
		t.Errorf("evaluation 100 conflicts: %d", n)
	}
	if n := len(items[5].Window.Conflicts); n != 0 {
		t.Errorf("window conflicts: %d", n)
	}
	// The inputs were not mutated.
	if evals[0].Conflicts != nil {
		t.Error("Merge mutated its input")
	}
}

func TestConflictsUseHalfOpenIntervals(t *testing.T) {
	classes := []Class{{ItemID: 1, Title: "A", StartsAt: at(10, 0), EndsAt: at(11, 0)}}
	events := []Event{{ID: 2, Title: "B", StartsAt: at(12, 0), EndsAt: at(13, 0), AllDay: false}}
	if c := Conflicts(at(11, 0), at(12, 0), classes, events); len(c) != 0 {
		t.Errorf("touching blocks conflict: %+v", c)
	}
	if c := Conflicts(at(10, 59), at(12, 1), classes, events); len(c) != 2 {
		t.Errorf("one-minute overlaps missed: %+v", c)
	}
	if c := Conflicts(at(10, 0), at(11, 0), classes, nil); len(c) != 1 || c[0].ID != 1 {
		t.Errorf("identical range: %+v", c)
	}
}

func TestCollides(t *testing.T) {
	// Against an evaluation at 14:00–14:30.
	cases := []struct {
		name       string
		start, end time.Time
		allDay     bool
		want       bool
	}{
		{"timed, overlapping", at(13, 0), at(14, 15), false, true},
		{"timed, back to back", at(13, 0), at(14, 0), false, false},
		{"timed, the whole day", at(0, 0), at(24, 0), false, true},
		{"all-day", at(0, 0), at(24, 0), true, false},
		{"all-day, several days", at(-24, 0), at(48, 0), true, false},
	}
	for _, c := range cases {
		if got := Collides(c.start, c.end, c.allDay, at(14, 0), at(14, 30)); got != c.want {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
}

func TestAllDayEventsStayInTheAgendaWithoutConflicts(t *testing.T) {
	evals := []Evaluation{{ID: 1, Role: "corrected", BeginAt: at(14, 0), EndAt: at(14, 30)}}
	windows := []Window{{BeginAt: at(16, 0), EndAt: at(18, 0), ChunkCount: 8}}
	cases := []struct {
		name  string
		event Event
		want  int // conflicts on the evaluation and on the window
	}{
		{"all-day", Event{ID: 20, Title: "휴가", StartsAt: at(0, 0), EndsAt: at(24, 0), AllDay: true}, 0},
		{"all-day, several days", Event{ID: 21, Title: "추석 연휴", StartsAt: at(-24, 0), EndsAt: at(48, 0), AllDay: true}, 0},
		{"timed, the same day", Event{ID: 22, Title: "휴가", StartsAt: at(0, 0), EndsAt: at(24, 0)}, 1},
		{"timed, the same days", Event{ID: 23, Title: "추석 연휴", StartsAt: at(-24, 0), EndsAt: at(48, 0)}, 1},
	}
	for _, c := range cases {
		items := Merge(at(0, 0), at(24, 0), nil, []Event{c.event}, evals, windows)
		if len(items) != 3 || items[0].Kind != KindEvent || items[0].Event.ID != c.event.ID || items[0].Event.AllDay != c.event.AllDay {
			t.Fatalf("%s: the event must stay in the agenda: %+v", c.name, items)
		}
		if e, w := items[1].Evaluation.Conflicts, items[2].Window.Conflicts; len(e) != c.want || len(w) != c.want {
			t.Errorf("%s: evaluation conflicts %+v, window conflicts %+v, want %d each", c.name, e, w, c.want)
		}
	}

	// Next to a class and a timed event at the same time, only the all-day
	// event drops out.
	classes := []Class{{ItemID: 1, Title: "운영체제", StartsAt: at(14, 0), EndsAt: at(15, 0)}}
	events := []Event{
		{ID: 20, Title: "휴가", StartsAt: at(0, 0), EndsAt: at(24, 0), AllDay: true},
		{ID: 24, Title: "면접", StartsAt: at(14, 0), EndsAt: at(14, 30)},
	}
	if c := Conflicts(at(14, 0), at(14, 30), classes, events); len(c) != 2 || c[0].Kind != KindClass || c[1].Kind != KindEvent || c[1].ID != 24 {
		t.Errorf("mixed: %+v", c)
	}
}

func TestStatus(t *testing.T) {
	now := time.Now()
	cases := []struct {
		e    Evaluation
		want string
	}{
		{Evaluation{}, "scheduled"},
		{Evaluation{FilledAt: &now}, "completed"},
		{Evaluation{FilledAt: &now, CancelledAt: &now}, "cancelled"},
	}
	for _, c := range cases {
		if got := c.e.Status(); got != c.want {
			t.Errorf("%+v: %s, want %s", c.e, got, c.want)
		}
	}
}

func TestMergeEmpty(t *testing.T) {
	if items := Merge(at(0, 0), at(1, 0), nil, nil, nil, nil); len(items) != 0 {
		t.Errorf("empty merge produced %d items", len(items))
	}
}
