package notify

import (
	"reflect"
	"testing"
	"time"

	"github.com/jihoon42/slot-reminder-server/internal/dbgen"
)

func TestParseKey(t *testing.T) {
	at := time.Date(2026, 9, 16, 5, 0, 0, 0, time.UTC)
	epoch := itoa(at.Unix())
	cases := []struct {
		key  string
		want keyParts
	}{
		{"eval_reminder:u212606:e9000001:t" + epoch + ":l15", keyParts{At: at, Lead: 15 * time.Minute}},
		{"eval_reminder:u212606:e9000001:t" + epoch + ":l1440", keyParts{At: at, Lead: 24 * time.Hour}},
		{"slot_reminder:u212606:t" + epoch + ":l30", keyParts{At: at, Lead: 30 * time.Minute}},
		{"conflict:u212606:e9000001:t" + epoch, keyParts{At: at}},
		{"conflict:u212606:w" + epoch, keyParts{At: at}},
		{"eval_cancelled:u212606:e9000001:t" + epoch, keyParts{At: at}},
		{"eval_created:u212606:e9000001", keyParts{}},
		{"daily_digest:u212606:d2026-09-16", keyParts{Day: "2026-09-16"}},
		{"intra_token_invalid:u212606:d2026-09-16", keyParts{Day: "2026-09-16"}},
		{"slot_reminder:u212606:tx:l", keyParts{}}, // malformed pieces are ignored
		{"", keyParts{}},
	}
	for _, c := range cases {
		if got := parseKey(c.key); !got.At.Equal(c.want.At) || got.Lead != c.want.Lead || got.Day != c.want.Day {
			t.Errorf("parseKey(%q) = %+v, want %+v", c.key, got, c.want)
		}
	}
}

func TestVanishedWindowRows(t *testing.T) {
	w1 := time.Date(2026, 9, 16, 5, 0, 0, 0, time.UTC)
	w2 := w1.Add(3 * time.Hour)
	w3 := w1.Add(24 * time.Hour)
	rows := []dbgen.ListPendingWindowNotificationsRow{
		{ID: 1, DedupeKey: "slot_reminder:u1:t" + itoa(w1.Unix()) + ":l30"},
		{ID: 2, DedupeKey: "conflict:u1:w" + itoa(w1.Unix())},
		{ID: 3, DedupeKey: "slot_reminder:u1:t" + itoa(w2.Unix()) + ":l30"},
		{ID: 4, DedupeKey: "slot_reminder:u1:t" + itoa(w3.Unix()) + ":l30"},
		{ID: 5, DedupeKey: "slot_reminder:u1:broken"}, // no time: cannot be judged, left alone
	}
	cases := []struct {
		name string
		open []time.Time
		want []int64
	}{
		{"all open", []time.Time{w1, w2, w3}, nil},
		{"w2 closed", []time.Time{w1, w3}, []int64{3}},
		{"w1 begins later now", []time.Time{w1.Add(15 * time.Minute), w2, w3}, []int64{1, 2}},
		{"nothing open", nil, []int64{1, 2, 3, 4}},
		{"open windows carry another zone", []time.Time{w1.In(seoul), w2.In(seoul), w3.In(seoul)}, nil},
	}
	for _, c := range cases {
		if got := vanishedWindowRows(rows, c.open); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
}

// Plan hands back the windows it saw, so Apply can cancel the rows of the
// others.
func TestPlanReportsOpenWindows(t *testing.T) {
	in := baseInput()
	w1, w2 := now.Add(5*time.Hour), now.Add(3*24*time.Hour) // the second is beyond the reminder horizon
	in.Windows = []Window{{BeginAt: w1, EndAt: w1.Add(time.Hour)}, {BeginAt: w2, EndAt: w2.Add(time.Hour)}}
	out := Plan(in)
	if !reflect.DeepEqual(out.OpenWindows, []time.Time{w1, w2}) {
		t.Errorf("open windows: %v", out.OpenWindows)
	}
	if out := Plan(baseInput()); out.OpenWindows != nil {
		t.Errorf("no windows: %v", out.OpenWindows)
	}
}
