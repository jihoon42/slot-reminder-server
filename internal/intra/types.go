package intra

import (
	"bytes"
	"encoding/json"
	"fmt"
	"time"
)

// ---------------------------------------------------------------- public types
//
// These are what the rest of the server sees. Units are normalised here
// (scale.duration is seconds on the wire, time.Duration here) and the intra's
// polymorphic fields are flattened into plain values, so no other package
// needs to know how the intra spells "hidden".

// UserRef is the short user object the intra embeds in scale teams and teams:
// only id, login and url — no display name or image.
type UserRef struct {
	ID    int64
	Login string
}

// Me is the calling user as /v2/me describes them, reduced to what the app
// keeps. Email, phone and wallet are in the response and are dropped here on
// purpose (privacy: the app has no use for them).
type Me struct {
	ID          int64
	Login       string
	DisplayName string
	ImageURL    string
	Kind        string // "student", "admin", ...
	Staff       bool
	Campuses    []Campus
	Projects    []Project // the user's own projects (projects_users[].project), preloaded for the mirror
}

// PrimaryCampus returns the campus flagged is_primary in campus_users, or the
// first campus, or false when the user has none.
func (m Me) PrimaryCampus() (Campus, bool) {
	for _, c := range m.Campuses {
		if c.IsPrimary {
			return c, true
		}
	}
	if len(m.Campuses) > 0 {
		return m.Campuses[0], true
	}
	return Campus{}, false
}

type Campus struct {
	ID        int64
	Name      string
	TimeZone  string // IANA name, e.g. "Asia/Seoul"
	Language  string // language.identifier, e.g. "ko"
	IsPrimary bool
}

type Project struct {
	ID   int64
	Name string
	Slug string
}

// ScaleTeam is one booked evaluation. Participants come flattened:
// Corrector is nil when the intra returned "invisible" (CorrectorHidden) or
// null; Correcteds is empty when hidden (CorrectedsHidden). Truant is the
// participant who did not show up, if any.
//
// The intra shows an evaluation in two shapes. Upcoming (from
// /v2/me/scale_teams) it is unfilled and, seen from the corrector, has no
// team at all — Team is then the zero value (Team.ID 0) and Correcteds is
// hidden. Completed (from /v2/users/{id}/scale_teams) it carries the team,
// the mark and the flag. FinalMark and FlagName are only taken from a filled
// object: the intra puts a default flag ("Ok") on unfilled ones too.
type ScaleTeam struct {
	ID        int64
	ScaleID   int64
	BeginAt   time.Time
	Duration  time.Duration // scale.duration, seconds on the wire (probe: 900, 1800 or 3600)
	EndAt     time.Time     // BeginAt + Duration
	FilledAt  *time.Time    // the corrector submitted the form
	FinalMark *int          // nil until filled
	FlagName  string        // "Ok", "Outstanding project", "Empty work"... empty until filled

	Corrector        *UserRef
	CorrectorHidden  bool
	Correcteds       []UserRef
	CorrectedsHidden bool
	Truant           *UserRef

	Team  Team // zero when the intra omits it (upcoming, seen by the corrector)
	Scale Scale

	CreatedAt time.Time
	UpdatedAt time.Time

	Raw json.RawMessage // the object exactly as received (evaluations.raw)
}

// Participants lists every visible participant with their role, the corrector
// first. That is what evaluation_participants stores.
func (s ScaleTeam) Participants() []Participant {
	var out []Participant
	if s.Corrector != nil {
		out = append(out, Participant{User: *s.Corrector, Role: RoleCorrector})
	}
	for _, u := range s.Correcteds {
		out = append(out, Participant{User: u, Role: RoleCorrected})
	}
	return out
}

// Involves reports whether the user takes part (as corrector or corrected).
func (s ScaleTeam) Involves(userID int64) bool {
	for _, p := range s.Participants() {
		if p.User.ID == userID {
			return true
		}
	}
	return false
}

type Role string

const (
	RoleCorrector Role = "corrector"
	RoleCorrected Role = "corrected"
)

type Participant struct {
	User UserRef
	Role Role
}

type Team struct {
	ID        int64
	Name      string
	ProjectID int64
	Status    string // "finished", "in_progress", "waiting_for_correction"...
	Users     []TeamUser
}

type TeamUser struct {
	UserRef
	Leader bool
}

type Scale struct {
	ID               int64
	Name             string
	Duration         time.Duration
	CorrectionNumber int
	IsPrimary        bool
}

// Booking is the state of one slot chunk, spelled like slots.booking.
type Booking string

const (
	BookingFree      Booking = "free"      // scale_team: null
	BookingBooked    Booking = "booked"    // scale_team: {...}
	BookingInvisible Booking = "invisible" // scale_team: "invisible"
)

// Slot is one 15-minute chunk of the user's availability as /v2/me/slots
// returns it (the intra splits an opened range into chunks).
type Slot struct {
	ID          int64
	UserID      int64
	BeginAt     time.Time
	EndAt       time.Time
	Booking     Booking
	ScaleTeamID int64 // when Booked: the evaluation that took the chunk
}

// List is a paginated result. Truncated means the intra had more items than
// the page cap allowed; callers must not treat the list as complete then
// (the sync skips its "vanished" pass, architecture.md §5.2 step 4).
// Skipped counts objects a lenient decoder left out: the harvest's
// (ScaleTeamHistory) and the locations' (Locations) do that, the other
// decoders fail on the first bad object instead.
type List[T any] struct {
	Items     []T
	Total     int // X-Total when the intra sent it, else the number of objects read
	Truncated bool
	Skipped   int
}

// ScalePair is what the scale → project harvest keeps of a completed
// evaluation (data-model.md §5 step D): the scale it was run on and the
// project its team was on. The pair is 1:1 on the intra.
type ScalePair struct {
	ScaleID   int64
	ProjectID int64
}

// Location is one session at a campus computer as /v2/users/{id}/locations
// returns it (probe 2026-10-13): when it began, when it ended — nil while
// the user is still logged in — and at which campus. The host (the seat)
// is in the response and is dropped here on purpose: the server keeps
// daily totals of logged-in time, never whereabouts (privacy policy §1).
type Location struct {
	ID       int64
	BeginAt  time.Time
	EndAt    *time.Time
	CampusID int64
	Primary  bool
}

// Exam is one exam session as /v2/users/{id}/exams returns it to the
// application token (probe 2026-10-14; the student token gets 403), reduced
// to what the mirror keeps: when and where it is, its name and campus. The
// IP range, the capacity, the subscriber count, the cursus and the projects
// are in the response and are dropped here (data-model.md §3.2).
type Exam struct {
	ID         int64
	Name       string
	BeginAt    time.Time
	EndAt      time.Time
	Location   string // "cluster3", "" when the intra gives none
	CampusID   int64  // campus.id, 0 when absent
	CampusName string
}

// ---------------------------------------------------------------- wire types
//
// Field names follow the intra's JSON. Only fields the decoders use are
// declared; everything else is ignored, which is also how new intra fields
// stay harmless.

// visibility decodes a value the intra may hide: an object when visible, the
// string "invisible" when hidden, or null.
type visibility[T any] struct {
	visible bool
	value   T
}

func (v *visibility[T]) UnmarshalJSON(b []byte) error {
	b = bytes.TrimSpace(b)
	if len(b) == 0 || bytes.Equal(b, []byte("null")) || b[0] == '"' {
		*v = visibility[T]{}
		return nil
	}
	var t T
	if err := json.Unmarshal(b, &t); err != nil {
		return err
	}
	*v = visibility[T]{visible: true, value: t}
	return nil
}

type wireUserRef struct {
	ID    int64  `json:"id"`
	Login string `json:"login"`
}

func (w wireUserRef) ref() UserRef { return UserRef{ID: w.ID, Login: w.Login} }

type wireMe struct {
	ID          int64  `json:"id"`
	Login       string `json:"login"`
	DisplayName string `json:"displayname"`
	Kind        string `json:"kind"`
	Staff       bool   `json:"staff?"`
	Image       struct {
		Link     string            `json:"link"`
		Versions map[string]string `json:"versions"`
	} `json:"image"`
	Campus []struct {
		ID       int64  `json:"id"`
		Name     string `json:"name"`
		TimeZone string `json:"time_zone"`
		Language struct {
			Identifier string `json:"identifier"`
		} `json:"language"`
	} `json:"campus"`
	CampusUsers []struct {
		CampusID  int64 `json:"campus_id"`
		IsPrimary bool  `json:"is_primary"`
	} `json:"campus_users"`
	ProjectsUsers []struct {
		Project wireProject `json:"project"`
	} `json:"projects_users"`
}

type wireProject struct {
	ID   int64  `json:"id"`
	Name string `json:"name"`
	Slug string `json:"slug"`
}

func (w wireProject) project() Project { return Project{ID: w.ID, Name: w.Name, Slug: w.Slug} }

type wireFlag struct {
	Name string `json:"name"`
}

type wireScaleTeam struct {
	ID        int64      `json:"id"`
	ScaleID   int64      `json:"scale_id"`
	BeginAt   *time.Time `json:"begin_at"`
	FilledAt  *time.Time `json:"filled_at"`
	FinalMark *int       `json:"final_mark"`
	Flag      *wireFlag  `json:"flag"`
	CreatedAt time.Time  `json:"created_at"`
	UpdatedAt time.Time  `json:"updated_at"`

	Corrector  visibility[wireUserRef]   `json:"corrector"`
	Correcteds visibility[[]wireUserRef] `json:"correcteds"`
	Truant     visibility[wireUserRef]   `json:"truant"` // {} when nobody was truant

	Team struct {
		ID        int64  `json:"id"`
		Name      string `json:"name"`
		ProjectID int64  `json:"project_id"`
		Status    string `json:"status"`
		Users     []struct {
			wireUserRef
			Leader bool `json:"leader"`
		} `json:"users"`
	} `json:"team"`
	Scale *struct {
		ID               int64  `json:"id"`
		Name             string `json:"name"`
		Duration         int    `json:"duration"` // seconds (probe-verified)
		CorrectionNumber int    `json:"correction_number"`
		IsPrimary        bool   `json:"is_primary"`
	} `json:"scale"`
}

type wireSlot struct {
	ID        int64           `json:"id"`
	BeginAt   *time.Time      `json:"begin_at"`
	EndAt     *time.Time      `json:"end_at"`
	ScaleTeam json.RawMessage `json:"scale_team"` // null | {...} | "invisible"
	User      struct {
		ID int64 `json:"id"`
	} `json:"user"`
}

// ---------------------------------------------------------------- decoders

func decodeMe(data []byte) (Me, error) {
	var w wireMe
	if err := json.Unmarshal(data, &w); err != nil {
		return Me{}, fmt.Errorf("decode /v2/me: %w", err)
	}
	if w.ID == 0 || w.Login == "" {
		return Me{}, fmt.Errorf("decode /v2/me: missing id or login")
	}
	m := Me{ID: w.ID, Login: w.Login, DisplayName: w.DisplayName, Kind: w.Kind, Staff: w.Staff}
	m.ImageURL = w.Image.Versions["medium"]
	if m.ImageURL == "" {
		m.ImageURL = w.Image.Link
	}
	primary := map[int64]bool{}
	for _, cu := range w.CampusUsers {
		if cu.IsPrimary {
			primary[cu.CampusID] = true
		}
	}
	for _, c := range w.Campus {
		m.Campuses = append(m.Campuses, Campus{ID: c.ID, Name: c.Name, TimeZone: c.TimeZone,
			Language: c.Language.Identifier, IsPrimary: primary[c.ID]})
	}
	seen := map[int64]bool{}
	for _, pu := range w.ProjectsUsers {
		if pu.Project.ID == 0 || seen[pu.Project.ID] {
			continue
		}
		seen[pu.Project.ID] = true
		m.Projects = append(m.Projects, pu.Project.project())
	}
	return m, nil
}

func decodeProject(data []byte) (Project, error) {
	var w wireProject
	if err := json.Unmarshal(data, &w); err != nil {
		return Project{}, fmt.Errorf("decode project: %w", err)
	}
	if w.ID == 0 || w.Name == "" {
		return Project{}, fmt.Errorf("decode project: missing id or name")
	}
	return w.project(), nil
}

// decodeScaleTeam validates the fields the mirror cannot do without (id,
// begin_at, a positive scale.duration) and fails loudly otherwise: a silent
// zero would become an evaluation with no end.
func decodeScaleTeam(raw json.RawMessage) (ScaleTeam, error) {
	var w wireScaleTeam
	if err := json.Unmarshal(raw, &w); err != nil {
		return ScaleTeam{}, fmt.Errorf("decode scale_team: %w", err)
	}
	switch {
	case w.ID == 0:
		return ScaleTeam{}, fmt.Errorf("decode scale_team: missing id")
	case w.BeginAt == nil:
		return ScaleTeam{}, fmt.Errorf("decode scale_team %d: missing begin_at", w.ID)
	case w.Scale == nil || w.Scale.Duration <= 0:
		return ScaleTeam{}, fmt.Errorf("decode scale_team %d: missing scale.duration", w.ID)
	}
	dur := time.Duration(w.Scale.Duration) * time.Second
	s := ScaleTeam{
		ID:        w.ID,
		ScaleID:   w.ScaleID,
		BeginAt:   *w.BeginAt,
		Duration:  dur,
		EndAt:     w.BeginAt.Add(dur),
		FilledAt:  w.FilledAt,
		CreatedAt: w.CreatedAt,
		UpdatedAt: w.UpdatedAt,
		Raw:       append(json.RawMessage(nil), raw...),
	}
	// The result exists only once the form is filled: an unfilled object
	// carries flag {"name": "Ok"} by default (probe 2026-10-08), which must
	// not be mistaken for a mark.
	if w.FilledAt != nil {
		s.FinalMark = w.FinalMark
		if w.Flag != nil {
			s.FlagName = w.Flag.Name
		}
	}
	if w.Corrector.visible && w.Corrector.value.ID != 0 {
		u := w.Corrector.value.ref()
		s.Corrector = &u
	} else if !w.Corrector.visible {
		s.CorrectorHidden = true
	}
	if w.Correcteds.visible {
		for _, u := range w.Correcteds.value {
			if u.ID != 0 {
				s.Correcteds = append(s.Correcteds, u.ref())
			}
		}
	} else {
		s.CorrectedsHidden = true
	}
	if w.Truant.visible && w.Truant.value.ID != 0 {
		u := w.Truant.value.ref()
		s.Truant = &u
	}
	s.Team = Team{ID: w.Team.ID, Name: w.Team.Name, ProjectID: w.Team.ProjectID, Status: w.Team.Status}
	for _, u := range w.Team.Users {
		s.Team.Users = append(s.Team.Users, TeamUser{UserRef: u.ref(), Leader: u.Leader})
	}
	s.Scale = Scale{ID: w.Scale.ID, Name: w.Scale.Name, Duration: dur,
		CorrectionNumber: w.Scale.CorrectionNumber, IsPrimary: w.Scale.IsPrimary}
	return s, nil
}

func decodeScaleTeams(items []json.RawMessage) ([]ScaleTeam, error) {
	out := make([]ScaleTeam, 0, len(items))
	for _, raw := range items {
		s, err := decodeScaleTeam(raw)
		if err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, nil
}

// decodeScalePairs is the harvest's lenient decoder (ScaleTeamHistory): it
// reads only scale.id and team.project_id from each object and skips,
// rather than fails on, one that lacks either, has 0 for either, or spells
// it in another shape — a hidden team is the string "invisible", an old
// object may have no scale. begin_at and scale.duration are not looked at:
// nothing from the history is mirrored. One odd object among hundreds must
// not block a user's harvest for good, which the strict decoder above would
// do. skipped is for the log.
func decodeScalePairs(items []json.RawMessage) (pairs []ScalePair, skipped int) {
	for _, raw := range items {
		var w struct {
			Scale struct {
				ID int64 `json:"id"`
			} `json:"scale"`
			Team struct {
				ProjectID int64 `json:"project_id"`
			} `json:"team"`
		}
		if err := json.Unmarshal(raw, &w); err != nil || w.Scale.ID == 0 || w.Team.ProjectID == 0 {
			skipped++
			continue
		}
		pairs = append(pairs, ScalePair{ScaleID: w.Scale.ID, ProjectID: w.Team.ProjectID})
	}
	return pairs, skipped
}

// decodeLocations is lenient like the harvest's decoder: a session needs an
// id and a begin_at, and an end_at that is not before it; one that lacks
// them, or does not decode, is skipped and counted, never fatal. A day's
// total must not hang on one odd object among a month of them. end_at null
// is a session still open and is kept as such.
func decodeLocations(items []json.RawMessage) (out []Location, skipped int) {
	for _, raw := range items {
		var w struct {
			ID       int64      `json:"id"`
			BeginAt  *time.Time `json:"begin_at"`
			EndAt    *time.Time `json:"end_at"`
			CampusID int64      `json:"campus_id"`
			Primary  bool       `json:"primary"`
		}
		if err := json.Unmarshal(raw, &w); err != nil || w.ID == 0 || w.BeginAt == nil || (w.EndAt != nil && w.EndAt.Before(*w.BeginAt)) {
			skipped++
			continue
		}
		out = append(out, Location{ID: w.ID, BeginAt: *w.BeginAt, EndAt: w.EndAt, CampusID: w.CampusID, Primary: w.Primary})
	}
	return out, skipped
}

// decodeExams is lenient like decodeLocations: an exam needs an id, a
// begin_at and an end_at after it; one that lacks them, or does not decode,
// is skipped and counted, never fatal. The campus is an object the intra
// may omit; a shape it does not take leaves the campus unknown rather than
// dropping the exam.
func decodeExams(items []json.RawMessage) (out []Exam, skipped int) {
	for _, raw := range items {
		var w struct {
			ID       int64           `json:"id"`
			Name     string          `json:"name"`
			BeginAt  *time.Time      `json:"begin_at"`
			EndAt    *time.Time      `json:"end_at"`
			Location string          `json:"location"`
			Campus   json.RawMessage `json:"campus"`
		}
		if err := json.Unmarshal(raw, &w); err != nil || w.ID == 0 || w.BeginAt == nil || w.EndAt == nil || !w.EndAt.After(*w.BeginAt) {
			skipped++
			continue
		}
		x := Exam{ID: w.ID, Name: w.Name, BeginAt: *w.BeginAt, EndAt: *w.EndAt, Location: w.Location}
		var campus struct {
			ID   int64  `json:"id"`
			Name string `json:"name"`
		}
		if json.Unmarshal(w.Campus, &campus) == nil {
			x.CampusID, x.CampusName = campus.ID, campus.Name
		}
		out = append(out, x)
	}
	return out, skipped
}

func decodeSlot(raw json.RawMessage) (Slot, error) {
	var w wireSlot
	if err := json.Unmarshal(raw, &w); err != nil {
		return Slot{}, fmt.Errorf("decode slot: %w", err)
	}
	switch {
	case w.ID == 0:
		return Slot{}, fmt.Errorf("decode slot: missing id")
	case w.BeginAt == nil || w.EndAt == nil:
		return Slot{}, fmt.Errorf("decode slot %d: missing begin_at/end_at", w.ID)
	case !w.EndAt.After(*w.BeginAt):
		return Slot{}, fmt.Errorf("decode slot %d: end_at not after begin_at", w.ID)
	}
	s := Slot{ID: w.ID, UserID: w.User.ID, BeginAt: *w.BeginAt, EndAt: *w.EndAt, Booking: BookingFree}
	st := bytes.TrimSpace(w.ScaleTeam)
	switch {
	case len(st) == 0 || bytes.Equal(st, []byte("null")):
	case st[0] == '"':
		s.Booking = BookingInvisible
	case st[0] == '{':
		var ref struct {
			ID int64 `json:"id"`
		}
		if err := json.Unmarshal(st, &ref); err != nil {
			return Slot{}, fmt.Errorf("decode slot %d: scale_team: %w", w.ID, err)
		}
		s.Booking = BookingBooked
		s.ScaleTeamID = ref.ID
	default:
		return Slot{}, fmt.Errorf("decode slot %d: unexpected scale_team %.20q", w.ID, st)
	}
	return s, nil
}

func decodeSlots(items []json.RawMessage) ([]Slot, error) {
	out := make([]Slot, 0, len(items))
	for _, raw := range items {
		s, err := decodeSlot(raw)
		if err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, nil
}
