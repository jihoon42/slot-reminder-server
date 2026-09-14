package intra

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

// A minimal but complete scale_team the way the intra spells it.
const scaleTeamJSON = `{
  "id": 9000001, "scale_id": 31, "comment": null, "created_at": "2026-09-01T01:11:14.618Z",
  "updated_at": "2026-09-01T01:11:14.618Z", "feedback": null, "final_mark": null, "flag": null,
  "begin_at": "2026-09-20T04:15:00.000Z",
  "correcteds": [{"id": 100001, "login": "user01", "url": "https://api.intra.42.fr/v2/users/user01"}],
  "corrector": {"id": 100002, "login": "user02", "url": "https://api.intra.42.fr/v2/users/user02"},
  "truant": {}, "filled_at": null, "questions_with_answers": [],
  "scale": {"id": 31, "name": "scale 1", "is_primary": true, "correction_number": 3, "duration": 1800},
  "team": {"id": 8000001, "name": "user01's group", "project_id": 1334, "status": "waiting_for_correction",
           "users": [{"id": 100001, "login": "user01", "leader": true}]}
}`

func TestDecodeScaleTeamUpcoming(t *testing.T) {
	s, err := decodeScaleTeam(json.RawMessage(scaleTeamJSON))
	if err != nil {
		t.Fatal(err)
	}
	if s.ID != 9000001 || s.ScaleID != 31 || s.Team.ID != 8000001 || s.Team.ProjectID != 1334 {
		t.Errorf("ids: %+v", s)
	}
	if s.Duration != 30*time.Minute || !s.EndAt.Equal(s.BeginAt.Add(30*time.Minute)) {
		t.Errorf("duration should be 30m from seconds, got %v (end %v)", s.Duration, s.EndAt)
	}
	if s.FilledAt != nil || s.FinalMark != nil || s.FlagName != "" {
		t.Errorf("unfilled evaluation decoded as filled: %+v", s)
	}
	if s.Corrector == nil || s.Corrector.ID != 100002 || s.CorrectorHidden {
		t.Errorf("corrector: %+v hidden=%v", s.Corrector, s.CorrectorHidden)
	}
	if len(s.Correcteds) != 1 || s.Correcteds[0].Login != "user01" || s.CorrectedsHidden {
		t.Errorf("correcteds: %+v", s.Correcteds)
	}
	if s.Truant != nil {
		t.Errorf("empty truant object must mean nobody: %+v", s.Truant)
	}
	if len(s.Team.Users) != 1 || !s.Team.Users[0].Leader {
		t.Errorf("team users: %+v", s.Team.Users)
	}
	p := s.Participants()
	if len(p) != 2 || p[0].Role != RoleCorrector || p[1].Role != RoleCorrected {
		t.Errorf("participants: %+v", p)
	}
	if !s.Involves(100001) || !s.Involves(100002) || s.Involves(7) {
		t.Error("Involves")
	}
	if !json.Valid(s.Raw) || !strings.Contains(string(s.Raw), `"id": 9000001`) {
		t.Error("Raw must keep the original object")
	}
}

func TestDecodeScaleTeamFilled(t *testing.T) {
	js := strings.NewReplacer(
		`"final_mark": null`, `"final_mark": 108`,
		`"flag": null`, `"flag": {"id": 9, "name": "Outstanding project", "positive": true}`,
		`"filled_at": null`, `"filled_at": "2026-09-20T05:00:00.000Z"`,
		`"truant": {}`, `"truant": {"id": 100001, "login": "user01"}`,
	).Replace(scaleTeamJSON)
	s, err := decodeScaleTeam(json.RawMessage(js))
	if err != nil {
		t.Fatal(err)
	}
	if s.FinalMark == nil || *s.FinalMark != 108 || s.FlagName != "Outstanding project" || s.FilledAt == nil {
		t.Errorf("filled fields: mark=%v flag=%q filled=%v", s.FinalMark, s.FlagName, s.FilledAt)
	}
	if s.Truant == nil || s.Truant.ID != 100001 {
		t.Errorf("truant: %+v", s.Truant)
	}
}

func TestDecodeScaleTeamHiddenParticipants(t *testing.T) {
	js := strings.NewReplacer(
		`"corrector": {"id": 100002, "login": "user02", "url": "https://api.intra.42.fr/v2/users/user02"}`, `"corrector": "invisible"`,
		`"correcteds": [{"id": 100001, "login": "user01", "url": "https://api.intra.42.fr/v2/users/user01"}]`, `"correcteds": "invisible"`,
	).Replace(scaleTeamJSON)
	s, err := decodeScaleTeam(json.RawMessage(js))
	if err != nil {
		t.Fatal(err)
	}
	if s.Corrector != nil || !s.CorrectorHidden || len(s.Correcteds) != 0 || !s.CorrectedsHidden {
		t.Errorf("hidden participants: %+v", s)
	}
	if len(s.Participants()) != 0 {
		t.Error("no participant rows for hidden people")
	}

	// null corrector: absent, not hidden.
	js = strings.Replace(scaleTeamJSON, `"corrector": {"id": 100002, "login": "user02", "url": "https://api.intra.42.fr/v2/users/user02"}`, `"corrector": null`, 1)
	s, err = decodeScaleTeam(json.RawMessage(js))
	if err != nil {
		t.Fatal(err)
	}
	if s.Corrector != nil || !s.CorrectorHidden {
		t.Errorf("null corrector should count as not visible: %+v", s)
	}
}

func TestDecodeScaleTeamRejectsIncomplete(t *testing.T) {
	cases := map[string]string{
		"no id":       strings.Replace(scaleTeamJSON, `"id": 9000001,`, `"id": 0,`, 1),
		"no begin_at": strings.Replace(scaleTeamJSON, `"begin_at": "2026-09-20T04:15:00.000Z"`, `"begin_at": null`, 1),
		"no scale":    strings.Replace(scaleTeamJSON, `"scale": {"id": 31, "name": "scale 1", "is_primary": true, "correction_number": 3, "duration": 1800}`, `"scale": null`, 1),
		"duration 0":  strings.Replace(scaleTeamJSON, `"duration": 1800`, `"duration": 0`, 1),
		"not json":    `{"id": `,
	}
	for name, js := range cases {
		if _, err := decodeScaleTeam(json.RawMessage(js)); err == nil {
			t.Errorf("%s: expected an error", name)
		}
	}
}

func TestDecodeSlot(t *testing.T) {
	const base = `{"id": 7000001, "begin_at": "2026-09-20T04:15:00.000Z", "end_at": "2026-09-20T04:30:00.000Z", "scale_team": %s, "user": {"id": 100001, "login": "user01", "email": "x@example.com"}}`
	cases := []struct {
		st      string
		booking Booking
		teamID  int64
	}{
		{"null", BookingFree, 0},
		{`{"id": 9000001, "begin_at": "2026-09-20T04:15:00.000Z"}`, BookingBooked, 9000001},
		{`"invisible"`, BookingInvisible, 0},
	}
	for _, tc := range cases {
		s, err := decodeSlot(json.RawMessage(strings.Replace(base, "%s", tc.st, 1)))
		if err != nil {
			t.Fatalf("%s: %v", tc.st, err)
		}
		if s.Booking != tc.booking || s.ScaleTeamID != tc.teamID || s.UserID != 100001 || s.ID != 7000001 {
			t.Errorf("%s: %+v", tc.st, s)
		}
		if s.EndAt.Sub(s.BeginAt) != 15*time.Minute {
			t.Errorf("chunk length: %v", s.EndAt.Sub(s.BeginAt))
		}
	}
	for name, js := range map[string]string{
		"no id":          `{"id": 0, "begin_at": "2026-09-20T04:15:00.000Z", "end_at": "2026-09-20T04:30:00.000Z"}`,
		"no end":         `{"id": 1, "begin_at": "2026-09-20T04:15:00.000Z"}`,
		"end <= begin":   `{"id": 1, "begin_at": "2026-09-20T04:15:00.000Z", "end_at": "2026-09-20T04:15:00.000Z"}`,
		"odd scale_team": `{"id": 1, "begin_at": "2026-09-20T04:15:00.000Z", "end_at": "2026-09-20T04:30:00.000Z", "scale_team": 42}`,
	} {
		if _, err := decodeSlot(json.RawMessage(js)); err == nil {
			t.Errorf("%s: expected an error", name)
		}
	}
}

func TestDecodeMeDropsSensitiveFields(t *testing.T) {
	const js = `{"id": 100001, "login": "user01", "email": "u@example.com", "phone": "+82-10-0000-0000", "wallet": 999,
	  "displayname": "User 01", "kind": "student", "staff?": false,
	  "image": {"link": "https://cdn.example.com/u.jpg", "versions": {"medium": "https://cdn.example.com/m.jpg"}},
	  "campus": [{"id": 1, "name": "Paris", "time_zone": "Europe/Paris", "language": {"identifier": "fr"}},
	             {"id": 69, "name": "Gyeongsan", "time_zone": "Asia/Seoul", "language": {"identifier": "ko"}}],
	  "campus_users": [{"campus_id": 1, "is_primary": false}, {"campus_id": 69, "is_primary": true}],
	  "projects_users": [{"project": {"id": 1334, "name": "Libft", "slug": "libft"}}, {"project": {"id": 1334, "name": "Libft", "slug": "libft"}},
	                     {"project": {"id": 1322, "name": "Exam Rank 04", "slug": "exam-rank-04"}}]}`
	m, err := decodeMe([]byte(js))
	if err != nil {
		t.Fatal(err)
	}
	if m.ID != 100001 || m.Login != "user01" || m.DisplayName != "User 01" || m.Kind != "student" || m.Staff {
		t.Errorf("basics: %+v", m)
	}
	if m.ImageURL != "https://cdn.example.com/m.jpg" {
		t.Errorf("image should prefer the medium version: %q", m.ImageURL)
	}
	c, ok := m.PrimaryCampus()
	if !ok || c.ID != 69 || c.TimeZone != "Asia/Seoul" || c.Language != "ko" || !c.IsPrimary {
		t.Errorf("primary campus: %+v ok=%v", c, ok)
	}
	if len(m.Projects) != 2 || m.Projects[0].Slug != "libft" || m.Projects[1].ID != 1322 {
		t.Errorf("projects should be deduplicated in order: %+v", m.Projects)
	}
	// Nothing sensitive survives in the value, not even by reflection of the raw text.
	b, _ := json.Marshal(m)
	for _, forbidden := range []string{"example.com/u", "+82", "999", "email", "phone", "wallet"} {
		if strings.Contains(string(b), forbidden) {
			t.Errorf("Me leaks %q: %s", forbidden, b)
		}
	}
	if _, err := decodeMe([]byte(`{"id": 0, "login": ""}`)); err == nil {
		t.Error("id/login are required")
	}
}

func TestPrimaryCampusFallback(t *testing.T) {
	m := Me{Campuses: []Campus{{ID: 1, TimeZone: "Europe/Paris"}, {ID: 2}}}
	if c, ok := m.PrimaryCampus(); !ok || c.ID != 1 {
		t.Errorf("without is_primary the first campus wins: %+v %v", c, ok)
	}
	if _, ok := (Me{}).PrimaryCampus(); ok {
		t.Error("no campus")
	}
}

func TestDecodeProject(t *testing.T) {
	p, err := decodeProject([]byte(`{"id": 1334, "name": "Libft", "slug": "libft", "parent": null, "children": []}`))
	if err != nil || p != (Project{ID: 1334, Name: "Libft", Slug: "libft"}) {
		t.Fatalf("%+v %v", p, err)
	}
	if _, err := decodeProject([]byte(`{"id": 1334}`)); err == nil {
		t.Error("name is required")
	}
}
