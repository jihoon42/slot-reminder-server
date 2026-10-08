package intra

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"
)

// The captured fixture (anonymised, see scripts/anonymize_probe.py) is the
// golden sample of what the intra returns: these numbers change only when
// the capture or the decoders change.
func TestFixtureGolden(t *testing.T) {
	f, err := LoadFixture("testdata")
	if err != nil {
		t.Fatal(err)
	}
	if f.User.ID != 100001 || f.User.Login != "user01" || f.User.DisplayName != "User 01" {
		t.Errorf("user: %+v", f.User)
	}
	if c, ok := f.User.PrimaryCampus(); !ok || c.TimeZone != "Asia/Seoul" || c.Language != "ko" {
		t.Errorf("campus: %+v", c)
	}
	// 42 completed (scale_teams.json) + 2 upcoming (scale_teams_future.json).
	if len(f.Teams) != 44 {
		t.Fatalf("scale teams: %d", len(f.Teams))
	}
	var asCorrector, asCorrected, filled, quarterHour, halfHour, hour int
	for _, s := range f.Teams {
		if s.Corrector != nil && s.Corrector.ID == f.User.ID {
			asCorrector++
		}
		for _, u := range s.Correcteds {
			if u.ID == f.User.ID {
				asCorrected++
			}
		}
		switch s.Duration {
		case 15 * time.Minute:
			quarterHour++
		case 30 * time.Minute:
			halfHour++
		case time.Hour:
			hour++
		}
		if s.FilledAt == nil {
			// Upcoming, seen by the corrector (probe 2026-10-08): no team,
			// correcteds hidden, the default flag ignored.
			if s.Corrector == nil || s.Corrector.ID != f.User.ID || !s.CorrectedsHidden || s.Team.ID != 0 ||
				s.FlagName != "" || s.FinalMark != nil {
				t.Errorf("upcoming scale team %d: %+v", s.ID, s)
			}
			continue
		}
		filled++
		if s.CorrectorHidden || s.CorrectedsHidden {
			t.Errorf("scale team %d: hidden participants in a past evaluation", s.ID)
		}
		if s.Team.ProjectID == 0 || s.Team.ID == 0 || len(s.Team.Users) == 0 {
			t.Errorf("scale team %d: team not decoded: %+v", s.ID, s.Team)
		}
		if _, ok := f.Projects[s.Team.ProjectID]; !ok {
			t.Errorf("scale team %d: project %d missing from projects.json", s.ID, s.Team.ProjectID)
		}
	}
	// Completed: 15 given + 27 received, 33 × 30 min + 9 × 60 min (probe
	// report). Upcoming: 2 given, 15 + 30 min.
	if asCorrector != 17 || asCorrected != 27 || filled != 42 || quarterHour != 1 || halfHour != 34 || hour != 9 {
		t.Errorf("corrector=%d corrected=%d filled=%d 15m=%d 30m=%d 60m=%d", asCorrector, asCorrected, filled, quarterHour, halfHour, hour)
	}

	if len(f.Chunks) != 90 {
		t.Fatalf("slots: %d", len(f.Chunks))
	}
	var booked, free int
	for _, s := range f.Chunks {
		switch s.Booking {
		case BookingBooked:
			booked++
			if s.ScaleTeamID == 0 {
				t.Errorf("booked chunk %d without scale team", s.ID)
			}
		case BookingFree:
			free++
		default:
			t.Errorf("chunk %d: booking %q", s.ID, s.Booking)
		}
		if s.UserID != f.User.ID || s.EndAt.Sub(s.BeginAt) != 15*time.Minute {
			t.Errorf("chunk %d: user %d, length %v", s.ID, s.UserID, s.EndAt.Sub(s.BeginAt))
		}
	}
	if booked != 30 || free != 60 {
		t.Errorf("booked=%d free=%d", booked, free)
	}
	if len(f.Projects) != 35 {
		t.Errorf("projects: %d", len(f.Projects))
	}
}

func TestFixtureRangeAndScripting(t *testing.T) {
	f, err := LoadFixture("testdata")
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()

	all, err := f.ScaleTeams(ctx, f.User.ID, time.Time{}, time.Date(2100, 1, 1, 0, 0, 0, 0, time.UTC))
	if err != nil || len(all.Items) != 42 {
		t.Fatalf("all: %d %v", len(all.Items), err)
	}
	for i := 1; i < len(all.Items); i++ {
		if all.Items[i].BeginAt.Before(all.Items[i-1].BeginAt) {
			t.Fatal("not sorted by begin_at")
		}
	}
	// A window that starts at the second item excludes exactly the first.
	from := all.Items[1].BeginAt
	part, err := f.ScaleTeams(ctx, f.User.ID, from, all.Items[len(all.Items)-1].BeginAt)
	if err != nil || len(part.Items) != 40 {
		t.Fatalf("window [1, last): %d %v", len(part.Items), err)
	}
	// Someone else's id sees nothing (participants are visible).
	other, _ := f.ScaleTeams(ctx, 424242, time.Time{}, time.Date(2100, 1, 1, 0, 0, 0, 0, time.UTC))
	if len(other.Items) != 0 {
		t.Errorf("other user got %d scale teams", len(other.Items))
	}

	slots, err := f.Slots(ctx, time.Time{}, time.Date(2100, 1, 1, 0, 0, 0, 0, time.UTC))
	if err != nil || len(slots.Items) != 90 {
		t.Fatalf("slots: %d %v", len(slots.Items), err)
	}

	p, err := f.Project(ctx, all.Items[0].Team.ProjectID)
	if err != nil || p.ID != all.Items[0].Team.ProjectID || p.Name == "" {
		t.Errorf("project: %+v %v", p, err)
	}
	if _, err := f.Project(ctx, 1); !errors.Is(err, ErrPermanent) {
		t.Errorf("unknown project should fail like a 404: %v", err)
	}

	// Scripted failure applies once, in order.
	f.FailNext("Me", &Error{Kind: KindUnauthorized, Op: "GET /v2/me", Status: 401})
	f.FailNext("Me", &Error{Kind: KindTransient, Op: "GET /v2/me"})
	if _, err := f.Me(ctx); !errors.Is(err, ErrUnauthorized) {
		t.Errorf("first Me: %v", err)
	}
	if _, err := f.Me(ctx); !errors.Is(err, ErrTransient) {
		t.Errorf("second Me: %v", err)
	}
	if me, err := f.Me(ctx); err != nil || me.ID != f.User.ID {
		t.Errorf("third Me: %+v %v", me, err)
	}
	f.Truncated = true
	if l, _ := f.Slots(ctx, time.Time{}, time.Date(2100, 1, 1, 0, 0, 0, 0, time.UTC)); !l.Truncated {
		t.Error("Truncated flag not propagated")
	}
	if len(f.Calls) != 10 || f.Calls[4] != "Project(1316)" || f.Calls[6] != "Me()" {
		t.Errorf("calls recorded: %d %v", len(f.Calls), f.Calls)
	}
}

// The fixture splits its scale teams the way the intra does: unfilled ones
// come from UpcomingScaleTeams, filled ones from ScaleTeams.
func TestFixtureSplitsByFilled(t *testing.T) {
	f, err := LoadFixture("testdata")
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	all := time.Date(2100, 1, 1, 0, 0, 0, 0, time.UTC)
	before, _ := f.ScaleTeams(ctx, f.User.ID, time.Time{}, all)
	up, _ := f.UpcomingScaleTeams(ctx)
	for _, s := range up.Items {
		if s.FilledAt != nil {
			t.Errorf("upcoming list holds a filled scale team %d", s.ID)
		}
	}
	for _, s := range before.Items {
		if s.FilledAt == nil {
			t.Errorf("completed list holds an unfilled scale team %d", s.ID)
		}
	}
	if len(before.Items)+len(up.Items) != len(f.Teams) {
		t.Errorf("filled %d + unfilled %d != %d", len(before.Items), len(up.Items), len(f.Teams))
	}

	// Unfilling one moves it from one list to the other.
	f.Teams[0].FilledAt, f.Teams[0].FinalMark, f.Teams[0].FlagName = nil, nil, ""
	after, _ := f.ScaleTeams(ctx, f.User.ID, time.Time{}, all)
	up2, _ := f.UpcomingScaleTeams(ctx)
	if len(after.Items) != len(before.Items)-1 || len(up2.Items) != len(up.Items)+1 {
		t.Errorf("after unfilling: completed %d→%d, upcoming %d→%d", len(before.Items), len(after.Items), len(up.Items), len(up2.Items))
	}
	if f.Calls[len(f.Calls)-1] != "UpcomingScaleTeams()" {
		t.Errorf("calls recorded: %v", f.Calls)
	}
}

func TestFixtureHistoryIsTheFilledTeamsPairs(t *testing.T) {
	f, err := LoadFixture("testdata")
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	hist, err := f.ScaleTeamHistory(ctx, f.User.ID)
	if err != nil {
		t.Fatal(err)
	}
	all, _ := f.ScaleTeams(ctx, f.User.ID, time.Time{}, time.Date(2100, 1, 1, 0, 0, 0, 0, time.UTC))
	if len(hist.Items) != len(all.Items) || len(hist.Items) == 0 || hist.Skipped != 0 || hist.Total != len(all.Items) {
		t.Errorf("history %d pairs (skipped %d, total %d), ranged-all %d", len(hist.Items), hist.Skipped, hist.Total, len(all.Items))
	}
	for i, p := range hist.Items {
		if p.ScaleID != all.Items[i].Scale.ID || p.ProjectID != all.Items[i].Team.ProjectID || p.ScaleID == 0 || p.ProjectID == 0 {
			t.Errorf("pair %d: %+v for scale team %d", i, p, all.Items[i].ID)
		}
	}
	if f.Calls[0] != fmt.Sprintf("ScaleTeamHistory(%d)", f.User.ID) {
		t.Errorf("calls: %v", f.Calls)
	}
	// A filled team without a project is skipped, as the decoder would.
	f.Teams[0].Team.ProjectID = 0
	hist, _ = f.ScaleTeamHistory(ctx, f.User.ID)
	if len(hist.Items) != len(all.Items)-1 || hist.Skipped != 1 {
		t.Errorf("after blanking a project: %d pairs, skipped %d", len(hist.Items), hist.Skipped)
	}
	// Raw objects, when given, are served through the lenient decoder instead.
	f.History = []json.RawMessage{
		json.RawMessage(`{"id": 1, "scale": {"id": 77001}, "team": {"project_id": 1316}}`),
		json.RawMessage(`{"id": 2, "scale": {"id": 77002}, "team": "invisible"}`),
	}
	hist, _ = f.ScaleTeamHistory(ctx, f.User.ID)
	if len(hist.Items) != 1 || hist.Items[0] != (ScalePair{77001, 1316}) || hist.Skipped != 1 || hist.Total != 2 {
		t.Errorf("raw history: %+v", hist)
	}
	f.FailNext("ScaleTeamHistory", errors.New("boom"))
	if _, err := f.ScaleTeamHistory(ctx, f.User.ID); err == nil {
		t.Error("scripted failure not returned")
	}
}

func TestFixtureShift(t *testing.T) {
	f, err := LoadFixture("testdata")
	if err != nil {
		t.Fatal(err)
	}
	before := f.Teams[0].BeginAt
	f.Shift(24 * time.Hour)
	if got := f.Teams[0].BeginAt.Sub(before); got != 24*time.Hour {
		t.Errorf("shifted by %v", got)
	}
	if f.Teams[0].EndAt.Sub(f.Teams[0].BeginAt) != f.Teams[0].Duration {
		t.Error("EndAt must move with BeginAt")
	}
}
