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

// The corrector's view of an upcoming evaluation (probe 2026-10-08): no
// team key at all, correcteds "invisible", a default flag and no result.
func TestDecodeScaleTeamUpcomingAsCorrector(t *testing.T) {
	const js = `{
	  "id": 9000043, "scale_id": 67240, "comment": null, "created_at": "2026-10-08T06:08:11.017Z",
	  "updated_at": "2026-10-08T06:08:11.017Z", "feedback": null, "final_mark": null,
	  "flag": {"id": 1, "name": "Ok", "positive": true, "icon": "check-4"},
	  "begin_at": "2026-10-09T05:00:00.000Z", "correcteds": "invisible",
	  "corrector": {"id": 100001, "login": "user01", "url": "https://api.intra.42.fr/v2/users/user01"},
	  "truant": {}, "filled_at": null, "questions_with_answers": [], "feedbacks": [],
	  "scale": {"id": 67240, "evaluation_id": 9559, "name": "scale 6.3", "is_primary": true, "correction_number": 3, "duration": 900}
	}`
	s, err := decodeScaleTeam(json.RawMessage(js))
	if err != nil {
		t.Fatal(err)
	}
	if s.ID != 9000043 || s.Duration != 15*time.Minute || !s.EndAt.Equal(s.BeginAt.Add(15*time.Minute)) {
		t.Errorf("basics: %+v", s)
	}
	if s.Team.ID != 0 || s.Team.Name != "" || s.Team.ProjectID != 0 || s.Team.Status != "" || len(s.Team.Users) != 0 {
		t.Errorf("no team key must decode as the zero team: %+v", s.Team)
	}
	if s.Corrector == nil || s.Corrector.ID != 100001 || s.CorrectorHidden {
		t.Errorf("corrector: %+v hidden=%v", s.Corrector, s.CorrectorHidden)
	}
	if !s.CorrectedsHidden || len(s.Correcteds) != 0 {
		t.Errorf("correcteds should be hidden: %+v", s.Correcteds)
	}
	if s.FilledAt != nil || s.FinalMark != nil || s.FlagName != "" {
		t.Errorf("the default flag of an unfilled evaluation is not a result: filled=%v mark=%v flag=%q", s.FilledAt, s.FinalMark, s.FlagName)
	}
	if p := s.Participants(); len(p) != 1 || p[0].Role != RoleCorrector || p[0].User.Login != "user01" {
		t.Errorf("participants: %+v", p)
	}
	if !s.Involves(100001) {
		t.Error("the corrector takes part")
	}
}

// A mark and a flag count only once filled_at is set.
func TestDecodeScaleTeamResultNeedsFilledAt(t *testing.T) {
	js := strings.NewReplacer(
		`"final_mark": null`, `"final_mark": 108`,
		`"flag": null`, `"flag": {"id": 9, "name": "Outstanding project", "positive": true}`,
	).Replace(scaleTeamJSON)
	s, err := decodeScaleTeam(json.RawMessage(js))
	if err != nil {
		t.Fatal(err)
	}
	if s.FinalMark != nil || s.FlagName != "" {
		t.Errorf("unfilled: mark=%v flag=%q", s.FinalMark, s.FlagName)
	}
	js = strings.Replace(js, `"filled_at": null`, `"filled_at": "2026-09-20T05:00:00.000Z"`, 1)
	if s, err = decodeScaleTeam(json.RawMessage(js)); err != nil {
		t.Fatal(err)
	}
	if s.FinalMark == nil || *s.FinalMark != 108 || s.FlagName != "Outstanding project" {
		t.Errorf("filled: mark=%v flag=%q", s.FinalMark, s.FlagName)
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

// The harvest decoder keeps the pair of every object that has one and
// skips the rest one by one — a missing or hidden team, a missing scale, a
// zero id, a value of another shape — without looking at begin_at or
// scale.duration, which the mirror's decoder insists on.
func TestDecodeScalePairs(t *testing.T) {
	cases := []struct {
		name   string
		object string
		want   *ScalePair // nil: skipped
	}{
		{"complete", `{"id": 1, "begin_at": "2026-09-20T04:15:00.000Z", "scale": {"id": 31, "duration": 1800}, "team": {"id": 8, "project_id": 1334}}`, &ScalePair{31, 1334}},
		{"no begin_at, no duration", `{"id": 2, "scale": {"id": 31, "name": "scale 1"}, "team": {"project_id": 1334, "status": "finished"}}`, &ScalePair{31, 1334}},
		{"no team", `{"id": 3, "scale": {"id": 31, "duration": 1800}}`, nil},
		{"team null", `{"id": 4, "scale": {"id": 31}, "team": null}`, nil},
		{"team invisible", `{"id": 5, "scale": {"id": 31}, "team": "invisible"}`, nil},
		{"team without project", `{"id": 6, "scale": {"id": 31}, "team": {"id": 8, "name": "group"}}`, nil},
		{"project 0", `{"id": 7, "scale": {"id": 31}, "team": {"project_id": 0}}`, nil},
		{"no scale", `{"id": 8, "scale_id": 31, "team": {"project_id": 1334}}`, nil},
		{"scale null", `{"id": 9, "scale": null, "team": {"project_id": 1334}}`, nil},
		{"scale 0", `{"id": 10, "scale": {"id": 0}, "team": {"project_id": 1334}}`, nil},
		{"scale id as string", `{"id": 11, "scale": {"id": "31"}, "team": {"project_id": 1334}}`, nil},
		{"not an object", `42`, nil},
		{"null", `null`, nil},
		{"not json", `{"id": `, nil},
	}
	for _, tc := range cases {
		pairs, skipped := decodeScalePairs([]json.RawMessage{json.RawMessage(tc.object)})
		switch {
		case tc.want == nil && (len(pairs) != 0 || skipped != 1):
			t.Errorf("%s: want skipped, got pairs=%v skipped=%d", tc.name, pairs, skipped)
		case tc.want != nil && (len(pairs) != 1 || pairs[0] != *tc.want || skipped != 0):
			t.Errorf("%s: want %+v, got pairs=%v skipped=%d", tc.name, *tc.want, pairs, skipped)
		}
	}
	// Mixed: the usable ones come out in order, the rest are counted.
	var items []json.RawMessage
	for _, tc := range cases {
		items = append(items, json.RawMessage(tc.object))
	}
	pairs, skipped := decodeScalePairs(items)
	if len(pairs) != 2 || skipped != len(cases)-2 || pairs[0] != (ScalePair{31, 1334}) {
		t.Errorf("mixed: pairs=%v skipped=%d", pairs, skipped)
	}
	if pairs, skipped := decodeScalePairs(nil); len(pairs) != 0 || skipped != 0 {
		t.Errorf("empty: pairs=%v skipped=%d", pairs, skipped)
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

func TestDecodeLocations(t *testing.T) {
	begin := time.Date(2026, 10, 9, 5, 44, 53, 384000000, time.UTC)
	end := time.Date(2026, 10, 9, 6, 8, 53, 838000000, time.UTC)
	cases := []struct {
		name   string
		object string
		want   *Location // nil: skipped
	}{
		// The probe's shape (2026-10-13): host and the user object (with its
		// email and phone) are in the response and not in the type.
		{"closed", `{"end_at": "2026-10-09T06:08:53.838Z", "id": 40614638, "begin_at": "2026-10-09T05:44:53.384Z", "primary": true, "host": "c1r2s3", "campus_id": 69, "user": {"id": 100001, "login": "user01", "email": "x@example.com", "phone": "hidden"}}`,
			&Location{ID: 40614638, BeginAt: begin, EndAt: &end, CampusID: 69, Primary: true}},
		{"open", `{"end_at": null, "id": 2, "begin_at": "2026-10-09T05:44:53.384Z", "primary": true, "host": "c1r2s3", "campus_id": 69}`,
			&Location{ID: 2, BeginAt: begin, CampusID: 69, Primary: true}},
		{"no end_at key", `{"id": 3, "begin_at": "2026-10-09T05:44:53.384Z", "campus_id": 69}`, &Location{ID: 3, BeginAt: begin, CampusID: 69}},
		{"zero length", `{"id": 4, "begin_at": "2026-10-09T05:44:53.384Z", "end_at": "2026-10-09T05:44:53.384Z"}`, &Location{ID: 4, BeginAt: begin, EndAt: &begin}},
		{"no begin_at", `{"id": 5, "end_at": "2026-10-09T06:08:53.838Z"}`, nil},
		{"begin_at null", `{"id": 6, "begin_at": null, "end_at": null}`, nil},
		{"end before begin", `{"id": 7, "begin_at": "2026-10-09T06:08:53.838Z", "end_at": "2026-10-09T05:44:53.384Z"}`, nil},
		{"no id", `{"begin_at": "2026-10-09T05:44:53.384Z", "end_at": null}`, nil},
		{"begin_at not a time", `{"id": 8, "begin_at": "yesterday"}`, nil},
		{"not an object", `[]`, nil},
		{"not json", `{"id": `, nil},
	}
	for _, tc := range cases {
		got, skipped := decodeLocations([]json.RawMessage{json.RawMessage(tc.object)})
		switch {
		case tc.want == nil && (len(got) != 0 || skipped != 1):
			t.Errorf("%s: want skipped, got %+v skipped=%d", tc.name, got, skipped)
		case tc.want != nil && (len(got) != 1 || skipped != 0):
			t.Errorf("%s: want %+v, got %+v skipped=%d", tc.name, *tc.want, got, skipped)
		case tc.want != nil:
			l := got[0]
			if l.ID != tc.want.ID || !l.BeginAt.Equal(tc.want.BeginAt) || l.CampusID != tc.want.CampusID || l.Primary != tc.want.Primary ||
				(l.EndAt == nil) != (tc.want.EndAt == nil) || (l.EndAt != nil && !l.EndAt.Equal(*tc.want.EndAt)) {
				t.Errorf("%s: want %+v, got %+v", tc.name, *tc.want, l)
			}
		}
	}
	var items []json.RawMessage
	for _, tc := range cases {
		items = append(items, json.RawMessage(tc.object))
	}
	if got, skipped := decodeLocations(items); len(got) != 4 || skipped != len(cases)-4 || got[0].ID != 40614638 {
		t.Errorf("mixed: %d sessions, skipped %d", len(got), skipped)
	}
}
