package intra

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

// Fixture is a Source served from JSON files captured by tools/intra-probe
// and anonymised by scripts/anonymize_probe.py (internal/intra/testdata).
// Engine tests script it: Fail makes the next call of a method return an
// error, Truncated marks lists as cut short, and Calls records what was
// asked. All methods are safe for concurrent use.
type Fixture struct {
	User     Me
	Teams    []ScaleTeam // any time span; split by FilledAt the way the intra does (see UpcomingScaleTeams)
	Chunks   []Slot      // slot chunks, likewise
	Sessions []Location  // locations, served by begin_at range; none in the capture (the probe's are the author's whereabouts)
	Exams    []Exam      // the fixture user's exam registrations (exams.json), served by begin_at range to that user only
	Projects map[int64]Project

	// Fail returns the next error for a method ("Me", "UpcomingScaleTeams",
	// "ScaleTeams", "ScaleTeamHistory", "Slots", "Locations", "Project",
	// "UserExams") and removes it; nil means success. Set with FailNext.
	Fail map[string][]error
	// Truncated makes every list report Truncated: true.
	Truncated bool
	// History, when set, is what ScaleTeamHistory serves: raw objects in the
	// intra's format, through the harvest's lenient decoder, so a test can
	// mix in objects the harvest cannot use. Unset, the history is derived
	// from the filled Teams.
	History []json.RawMessage

	mu    sync.Mutex
	Calls []string
}

// Fixture files, each a JSON document in the intra's own format.
const (
	FixtureMe         = "me.json"                 // object: GET /v2/me
	FixtureScaleTeams = "scale_teams.json"        // array: GET /v2/users/{id}/scale_teams (completed)
	FixtureUpcoming   = "scale_teams_future.json" // array: GET /v2/me/scale_teams?filter[future]=true; optional
	FixtureSlots      = "slots.json"              // array: GET /v2/me/slots
	FixtureProjects   = "projects.json"           // array of {id, name, slug}; optional
	FixtureExams      = "exams.json"              // array: GET /v2/users/{id}/exams (application token); optional, hand-written in the 2026-10-14 shape
)

// LoadFixture reads a fixture directory through the same decoders the HTTP
// client uses, so a fixture that loads is a response the server can handle.
func LoadFixture(dir string) (*Fixture, error) {
	f := &Fixture{Projects: map[int64]Project{}, Fail: map[string][]error{}}

	me, err := os.ReadFile(filepath.Join(dir, FixtureMe))
	if err != nil {
		return nil, err
	}
	if f.User, err = decodeMe(me); err != nil {
		return nil, fmt.Errorf("%s: %w", FixtureMe, err)
	}
	for _, p := range f.User.Projects {
		f.Projects[p.ID] = p
	}

	var items []json.RawMessage
	if err := readJSON(filepath.Join(dir, FixtureScaleTeams), &items); err != nil {
		return nil, err
	}
	if f.Teams, err = decodeScaleTeams(items); err != nil {
		return nil, fmt.Errorf("%s: %w", FixtureScaleTeams, err)
	}

	items = nil
	if err := readJSON(filepath.Join(dir, FixtureUpcoming), &items); err != nil && !os.IsNotExist(err) {
		return nil, err
	}
	upcoming, err := decodeScaleTeams(items)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", FixtureUpcoming, err)
	}
	f.Teams = append(f.Teams, upcoming...)

	items = nil
	if err := readJSON(filepath.Join(dir, FixtureSlots), &items); err != nil {
		return nil, err
	}
	if f.Chunks, err = decodeSlots(items); err != nil {
		return nil, fmt.Errorf("%s: %w", FixtureSlots, err)
	}

	items = nil
	if err := readJSON(filepath.Join(dir, FixtureProjects), &items); err != nil && !os.IsNotExist(err) {
		return nil, err
	}
	for _, raw := range items {
		p, err := decodeProject(raw)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", FixtureProjects, err)
		}
		f.Projects[p.ID] = p
	}

	items = nil
	if err := readJSON(filepath.Join(dir, FixtureExams), &items); err != nil && !os.IsNotExist(err) {
		return nil, err
	}
	exams, skipped := decodeExams(items)
	if skipped > 0 {
		return nil, fmt.Errorf("%s: %d objects without a usable exam", FixtureExams, skipped)
	}
	f.Exams = exams
	return f, nil
}

func readJSON(path string, v any) error {
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(b, v); err != nil {
		return fmt.Errorf("%s: %w", filepath.Base(path), err)
	}
	return nil
}

// FailNext queues an error for the next call of method.
func (f *Fixture) FailNext(method string, err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.Fail == nil {
		f.Fail = map[string][]error{}
	}
	f.Fail[method] = append(f.Fail[method], err)
}

// record logs the call and pops a queued failure, if any.
func (f *Fixture) record(method string, args ...any) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	parts := make([]string, len(args))
	for i, a := range args {
		parts[i] = fmt.Sprint(a)
	}
	f.Calls = append(f.Calls, method+"("+strings.Join(parts, ", ")+")")
	if q := f.Fail[method]; len(q) > 0 {
		err := q[0]
		f.Fail[method] = q[1:]
		return err
	}
	return nil
}

func (f *Fixture) Me(ctx context.Context) (Me, error) {
	if err := f.record("Me"); err != nil {
		return Me{}, err
	}
	return f.User, nil
}

// UpcomingScaleTeams returns the fixture's unfilled scale teams, sorted by
// begin_at, the way /v2/me/scale_teams?filter[future]=true answers for the
// fixture user: no time window, hidden participants included.
func (f *Fixture) UpcomingScaleTeams(ctx context.Context) (List[ScaleTeam], error) {
	if err := f.record("UpcomingScaleTeams"); err != nil {
		return List[ScaleTeam]{}, err
	}
	var out []ScaleTeam
	for _, s := range f.Teams {
		if s.FilledAt == nil {
			out = append(out, s)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].BeginAt.Before(out[j].BeginAt) })
	return List[ScaleTeam]{Items: out, Total: len(out), Truncated: f.Truncated}, nil
}

// ScaleTeams returns the fixture's filled scale teams with from <= begin_at
// < to, sorted by begin_at — like /v2/users/{id}/scale_teams, which leaves
// unfilled evaluations out whatever the range. userID is checked against the
// fixture user only when the participants are visible; hidden ones are
// always included, as the intra would include them for the user they concern.
func (f *Fixture) ScaleTeams(ctx context.Context, userID int64, from, to time.Time) (List[ScaleTeam], error) {
	if err := f.record("ScaleTeams", userID, from.UTC().Format(time.RFC3339), to.UTC().Format(time.RFC3339)); err != nil {
		return List[ScaleTeam]{}, err
	}
	var out []ScaleTeam
	for _, s := range f.Teams {
		if s.FilledAt == nil || s.BeginAt.Before(from) || !s.BeginAt.Before(to) {
			continue
		}
		if !s.CorrectorHidden && !s.CorrectedsHidden && !s.Involves(userID) {
			continue
		}
		out = append(out, s)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].BeginAt.Before(out[j].BeginAt) })
	return List[ScaleTeam]{Items: out, Total: len(out), Truncated: f.Truncated}, nil
}

// ScaleTeamHistory returns the (scale, project) pair of every filled scale
// team of the fixture, oldest first, the way the range-less
// /v2/users/{id}/scale_teams does once the harvest's lenient decoder has
// been over it: a team without a scale or a project is Skipped, not served.
// With History set, those raw objects are decoded instead.
func (f *Fixture) ScaleTeamHistory(ctx context.Context, userID int64) (List[ScalePair], error) {
	if err := f.record("ScaleTeamHistory", userID); err != nil {
		return List[ScalePair]{}, err
	}
	if f.History != nil {
		pairs, skipped := decodeScalePairs(f.History)
		return List[ScalePair]{Items: pairs, Total: len(f.History), Truncated: f.Truncated, Skipped: skipped}, nil
	}
	var filled []ScaleTeam
	for _, s := range f.Teams {
		if s.FilledAt == nil {
			continue
		}
		if !s.CorrectorHidden && !s.CorrectedsHidden && !s.Involves(userID) {
			continue
		}
		filled = append(filled, s)
	}
	sort.Slice(filled, func(i, j int) bool { return filled[i].BeginAt.Before(filled[j].BeginAt) })
	l := List[ScalePair]{Total: len(filled), Truncated: f.Truncated}
	for _, s := range filled {
		if s.Scale.ID == 0 || s.Team.ProjectID == 0 {
			l.Skipped++
			continue
		}
		l.Items = append(l.Items, ScalePair{ScaleID: s.Scale.ID, ProjectID: s.Team.ProjectID})
	}
	return l, nil
}

// Slots returns the fixture's chunks with from <= begin_at < to, sorted.
func (f *Fixture) Slots(ctx context.Context, from, to time.Time) (List[Slot], error) {
	if err := f.record("Slots", from.UTC().Format(time.RFC3339), to.UTC().Format(time.RFC3339)); err != nil {
		return List[Slot]{}, err
	}
	var out []Slot
	for _, s := range f.Chunks {
		if s.BeginAt.Before(from) || !s.BeginAt.Before(to) {
			continue
		}
		out = append(out, s)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].BeginAt.Before(out[j].BeginAt) })
	return List[Slot]{Items: out, Total: len(out), Truncated: f.Truncated}, nil
}

// Locations returns the fixture's Sessions with from <= begin_at < to,
// sorted, the way /v2/users/{id}/locations answers.
func (f *Fixture) Locations(ctx context.Context, userID int64, from, to time.Time) (List[Location], error) {
	if err := f.record("Locations", userID, from.UTC().Format(time.RFC3339), to.UTC().Format(time.RFC3339)); err != nil {
		return List[Location]{}, err
	}
	var out []Location
	for _, l := range f.Sessions {
		if l.BeginAt.Before(from) || !l.BeginAt.Before(to) {
			continue
		}
		out = append(out, l)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].BeginAt.Before(out[j].BeginAt) })
	return List[Location]{Items: out, Total: len(out), Truncated: f.Truncated}, nil
}

// UserExams returns the fixture user's Exams with from <= begin_at < to,
// sorted, the way /v2/users/{id}/exams answers the application token for
// that user; another user has no registrations here.
func (f *Fixture) UserExams(ctx context.Context, userID int64, from, to time.Time) (List[Exam], error) {
	if err := f.record("UserExams", userID, from.UTC().Format(time.RFC3339), to.UTC().Format(time.RFC3339)); err != nil {
		return List[Exam]{}, err
	}
	var out []Exam
	for _, x := range f.Exams {
		if userID != f.User.ID || x.BeginAt.Before(from) || !x.BeginAt.Before(to) {
			continue
		}
		out = append(out, x)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].BeginAt.Before(out[j].BeginAt) })
	return List[Exam]{Items: out, Total: len(out), Truncated: f.Truncated}, nil
}

// Project answers from Projects or fails like the intra does for an unknown
// id (404 → KindPermanent).
func (f *Fixture) Project(ctx context.Context, id int64) (Project, error) {
	if err := f.record("Project", id); err != nil {
		return Project{}, err
	}
	p, ok := f.Projects[id]
	if !ok {
		return Project{}, &Error{Kind: KindPermanent, Op: fmt.Sprintf("GET /v2/projects/%d", id), Status: 404, Body: "fixture: unknown project"}
	}
	return p, nil
}

// Shift moves every instant in the fixture by d, so a capture from the past
// can play as "next week" in a test. Ids are unchanged and Raw keeps the
// captured (unshifted) JSON.
func (f *Fixture) Shift(d time.Duration) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for i := range f.Teams {
		s := &f.Teams[i]
		s.BeginAt = s.BeginAt.Add(d)
		s.EndAt = s.EndAt.Add(d)
		s.CreatedAt = s.CreatedAt.Add(d)
		s.UpdatedAt = s.UpdatedAt.Add(d)
		if s.FilledAt != nil {
			t := s.FilledAt.Add(d)
			s.FilledAt = &t
		}
	}
	for i := range f.Chunks {
		f.Chunks[i].BeginAt = f.Chunks[i].BeginAt.Add(d)
		f.Chunks[i].EndAt = f.Chunks[i].EndAt.Add(d)
	}
	for i := range f.Sessions {
		f.Sessions[i].BeginAt = f.Sessions[i].BeginAt.Add(d)
		if f.Sessions[i].EndAt != nil {
			t := f.Sessions[i].EndAt.Add(d)
			f.Sessions[i].EndAt = &t
		}
	}
	for i := range f.Exams {
		f.Exams[i].BeginAt = f.Exams[i].BeginAt.Add(d)
		f.Exams[i].EndAt = f.Exams[i].EndAt.Add(d)
	}
}

var (
	_ Source    = (*Fixture)(nil)
	_ AppSource = (*Fixture)(nil)
)
