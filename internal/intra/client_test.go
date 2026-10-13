package intra

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"testing"
	"time"
)

// fakeIntra is an httptest server that answers like api.intra.42.fr: bearer
// auth, page[size]/page[number], X-Total and the rate limit headers.
type fakeIntra struct {
	t      *testing.T
	srv    *httptest.Server
	mu     sync.Mutex
	calls  []string // "METHOD path?query"
	routes map[string]http.HandlerFunc
	token  string
}

func newFakeIntra(t *testing.T) *fakeIntra {
	f := &fakeIntra{t: t, routes: map[string]http.HandlerFunc{}, token: "tok-1"}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.calls = append(f.calls, r.Method+" "+r.URL.RequestURI())
		f.mu.Unlock()
		if r.URL.Path != "/oauth/token" && r.Header.Get("Authorization") != "Bearer "+f.token {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(401)
			fmt.Fprint(w, `{"error":"invalid_token"}`)
			return
		}
		if h, ok := f.routes[r.URL.Path]; ok {
			h(w, r)
			return
		}
		http.Error(w, `{"error":"not found"}`, 404)
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeIntra) client(opts ...Option) *Client {
	l, _ := newTestLimiter()
	return New("uid", "secret", append([]Option{WithBaseURL(f.srv.URL), WithLimiter(l)}, opts...)...)
}

// paged serves items with the intra's pagination headers.
func (f *fakeIntra) paged(items []json.RawMessage, withTotal bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		size, _ := strconv.Atoi(q.Get("page[size]"))
		page, _ := strconv.Atoi(q.Get("page[number]"))
		if size != PageSize || page < 1 {
			f.t.Errorf("bad pagination params: %s", r.URL.RawQuery)
		}
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.Header().Set("X-Hourly-Ratelimit-Limit", "1200")
		w.Header().Set("X-Hourly-Ratelimit-Remaining", "1000")
		w.Header().Set("X-Secondly-Ratelimit-Limit", "2")
		w.Header().Set("X-Page", strconv.Itoa(page))
		w.Header().Set("X-Per-Page", strconv.Itoa(size))
		if withTotal {
			w.Header().Set("X-Total", strconv.Itoa(len(items)))
		}
		from := (page - 1) * size
		to := min(from+size, len(items))
		if from > len(items) {
			from, to = 0, 0
		}
		_ = json.NewEncoder(w).Encode(items[from:to])
	}
}

func (f *fakeIntra) static(status int, body string, kv ...string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		for i := 0; i+1 < len(kv); i += 2 {
			w.Header().Set(kv[i], kv[i+1])
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		fmt.Fprint(w, body)
	}
}

func readTestdata(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func slotItems(n int) []json.RawMessage {
	items := make([]json.RawMessage, 0, n)
	begin := time.Date(2026, 9, 20, 4, 0, 0, 0, time.UTC)
	for i := 0; i < n; i++ {
		b := begin.Add(time.Duration(i) * 15 * time.Minute)
		items = append(items, json.RawMessage(fmt.Sprintf(
			`{"id": %d, "begin_at": %q, "end_at": %q, "scale_team": null, "user": {"id": 100001}}`,
			7000001+i, b.Format(time.RFC3339), b.Add(15*time.Minute).Format(time.RFC3339))))
	}
	return items
}

func TestClientMe(t *testing.T) {
	f := newFakeIntra(t)
	f.routes["/v2/me"] = f.static(200, string(readTestdata(t, "me.json")), "X-Hourly-Ratelimit-Remaining", "1137")
	c := f.client()
	me, err := c.WithToken("tok-1").Me(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if me.ID != 100001 || me.Login != "user01" {
		t.Errorf("me: %+v", me)
	}
	if campus, ok := me.PrimaryCampus(); !ok || campus.TimeZone != "Asia/Seoul" || campus.Language != "ko" {
		t.Errorf("campus: %+v", campus)
	}
	if got := c.Limiter().Budget(); got != 1137 {
		t.Errorf("budget should follow the response header: %d", got)
	}
	if len(f.calls) != 1 || f.calls[0] != "GET /v2/me" {
		t.Errorf("calls: %v", f.calls)
	}
}

func TestClientScaleTeamsFromCapture(t *testing.T) {
	f := newFakeIntra(t)
	var items []json.RawMessage
	if err := json.Unmarshal(readTestdata(t, "scale_teams.json"), &items); err != nil {
		t.Fatal(err)
	}
	f.routes["/v2/users/100001/scale_teams"] = f.paged(items, true)
	from := time.Date(2025, 9, 14, 0, 0, 0, 0, time.UTC)
	to := time.Date(2026, 10, 14, 0, 0, 0, 0, time.UTC)
	list, err := f.client().WithToken("tok-1").ScaleTeams(context.Background(), 100001, from, to)
	if err != nil {
		t.Fatal(err)
	}
	if len(list.Items) != 42 || list.Total != 42 || list.Truncated {
		t.Fatalf("list: %d items, total %d, truncated %v", len(list.Items), list.Total, list.Truncated)
	}
	want := "GET /v2/users/100001/scale_teams?page%5Bnumber%5D=1&page%5Bsize%5D=100&range%5Bbegin_at%5D=2025-09-14T00%3A00%3A00Z%2C2026-10-14T00%3A00%3A00Z"
	if len(f.calls) != 1 || f.calls[0] != want {
		t.Errorf("calls:\n got %v\nwant %s", f.calls, want)
	}
	// Every captured evaluation involves the fixture user and has a duration.
	for _, s := range list.Items {
		if !s.Involves(100001) {
			t.Errorf("scale team %d does not involve the user", s.ID)
		}
		if s.Duration != 30*time.Minute && s.Duration != time.Hour {
			t.Errorf("scale team %d: duration %v", s.ID, s.Duration)
		}
	}
}

// The range-less history read pages through the whole list (150 objects
// here: the capture repeated with fresh ids), sends no range parameter and
// comes back as pairs.
func TestClientScaleTeamHistoryPaginates(t *testing.T) {
	f := newFakeIntra(t)
	var captured []map[string]any
	if err := json.Unmarshal(readTestdata(t, "scale_teams.json"), &captured); err != nil {
		t.Fatal(err)
	}
	var items []json.RawMessage
	for i := 0; len(items) < 150; i++ {
		obj := captured[i%len(captured)]
		obj["id"] = 8000000 + i
		b, err := json.Marshal(obj)
		if err != nil {
			t.Fatal(err)
		}
		items = append(items, b)
	}
	f.routes["/v2/users/100001/scale_teams"] = f.paged(items, true)
	list, err := f.client().WithToken("tok-1").ScaleTeamHistory(context.Background(), 100001)
	if err != nil {
		t.Fatal(err)
	}
	if len(list.Items) != 150 || list.Total != 150 || list.Truncated || list.Skipped != 0 {
		t.Fatalf("list: %d pairs, total %d, truncated %v, skipped %d", len(list.Items), list.Total, list.Truncated, list.Skipped)
	}
	want := []string{
		"GET /v2/users/100001/scale_teams?page%5Bnumber%5D=1&page%5Bsize%5D=100",
		"GET /v2/users/100001/scale_teams?page%5Bnumber%5D=2&page%5Bsize%5D=100",
	}
	if len(f.calls) != 2 || f.calls[0] != want[0] || f.calls[1] != want[1] {
		t.Errorf("calls:\n got %v\nwant %v", f.calls, want)
	}
	pairs := map[int64]int64{}
	for _, p := range list.Items {
		if p.ScaleID == 0 || p.ProjectID == 0 {
			t.Errorf("pair with a zero id served: %+v", p)
		}
		pairs[p.ScaleID] = p.ProjectID
	}
	if len(pairs) != 13 {
		t.Errorf("distinct scale → project pairs: %d, want 13", len(pairs))
	}
	// The page cap truncates the history like any list; what was read is still usable.
	f.calls = nil
	list, err = f.client(WithMaxPages(1)).WithToken("tok-1").ScaleTeamHistory(context.Background(), 100001)
	if err != nil {
		t.Fatal(err)
	}
	if len(list.Items) != 100 || !list.Truncated || len(f.calls) != 1 {
		t.Errorf("capped: %d pairs, truncated %v, calls %d", len(list.Items), list.Truncated, len(f.calls))
	}
}

// Old objects the harvest cannot use — a hidden team, no team, no scale,
// a shape the mirror's decoder would reject — are skipped one by one; the
// pairs around them come through and the read succeeds.
func TestClientScaleTeamHistorySkipsOddObjects(t *testing.T) {
	f := newFakeIntra(t)
	var captured []json.RawMessage
	if err := json.Unmarshal(readTestdata(t, "scale_teams.json"), &captured); err != nil {
		t.Fatal(err)
	}
	odd := []json.RawMessage{
		json.RawMessage(`{"id": 1, "begin_at": "2020-01-01T00:00:00.000Z", "scale": {"id": 5, "duration": 1800}, "team": "invisible"}`),
		json.RawMessage(`{"id": 2, "begin_at": "2020-01-01T00:00:00.000Z", "scale": {"id": 5, "duration": 1800}}`),
		json.RawMessage(`{"id": 3, "begin_at": "2020-01-01T00:00:00.000Z", "team": {"id": 9, "project_id": 1334}}`),
		json.RawMessage(`{"id": 4, "begin_at": null, "scale": null, "team": null}`),
	}
	items := append(append(append([]json.RawMessage{}, captured[:2]...), odd...), captured[2:]...)
	f.routes["/v2/users/100001/scale_teams"] = f.paged(items, true)
	list, err := f.client().WithToken("tok-1").ScaleTeamHistory(context.Background(), 100001)
	if err != nil {
		t.Fatalf("odd objects must not fail the read: %v", err)
	}
	if len(list.Items) != len(captured) || list.Skipped != len(odd) || list.Total != len(items) || list.Truncated {
		t.Errorf("list: %d pairs (want %d), skipped %d (want %d), total %d, truncated %v",
			len(list.Items), len(captured), list.Skipped, len(odd), list.Total, list.Truncated)
	}
	for _, p := range list.Items {
		if p.ScaleID == 5 || p.ProjectID == 0 || p.ScaleID == 0 {
			t.Errorf("an odd object's pair came through: %+v", p)
		}
	}
	// The same objects through the mirror's decoder are an error: that one
	// has to know begin_at and the duration.
	if _, err := f.client().WithToken("tok-1").ScaleTeams(context.Background(), 100001, time.Time{}, time.Now()); !errors.Is(err, ErrPermanent) {
		t.Errorf("the strict decoder should reject them: %v", err)
	}
}

func TestClientUpcomingScaleTeamsFromCapture(t *testing.T) {
	f := newFakeIntra(t)
	// The corrector's view, as the intra sent it on 2026-10-08: no team,
	// correcteds hidden, a default flag on an unfilled evaluation.
	var items []json.RawMessage
	if err := json.Unmarshal(readTestdata(t, "scale_teams_future.json"), &items); err != nil {
		t.Fatal(err)
	}
	f.routes["/v2/me/scale_teams"] = f.paged(items, true)
	list, err := f.client().WithToken("tok-1").UpcomingScaleTeams(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(list.Items) != 2 || list.Total != 2 || list.Truncated {
		t.Fatalf("list: %d items, total %d, truncated %v", len(list.Items), list.Total, list.Truncated)
	}
	want := "GET /v2/me/scale_teams?filter%5Bfuture%5D=true&page%5Bnumber%5D=1&page%5Bsize%5D=100"
	if len(f.calls) != 1 || f.calls[0] != want {
		t.Errorf("calls:\n got %v\nwant %s", f.calls, want)
	}
	durations := map[int64]time.Duration{9000043: 15 * time.Minute, 9000044: 30 * time.Minute}
	for _, s := range list.Items {
		if s.Team.ID != 0 || !s.CorrectedsHidden || s.Corrector == nil || s.Corrector.ID != 100001 ||
			s.FlagName != "" || s.FinalMark != nil || s.FilledAt != nil || s.Duration != durations[s.ID] {
			t.Errorf("decoded: %+v", s)
		}
		if p := s.Participants(); len(p) != 1 || p[0].Role != RoleCorrector {
			t.Errorf("participants: %+v", p)
		}
	}
}

func TestClientPagination(t *testing.T) {
	cases := []struct {
		name      string
		n         int
		total     bool
		maxPages  int
		wantItems int
		wantCalls int
		truncated bool
	}{
		{"three full pages with X-Total", 250, true, 5, 250, 3, false},
		{"exact multiple with X-Total", 200, true, 5, 200, 2, false},
		{"exact multiple without X-Total needs an empty page", 200, false, 5, 200, 3, false},
		{"single short page", 16, false, 5, 16, 1, false},
		{"empty", 0, true, 5, 0, 1, false},
		{"page cap truncates", 250, true, 2, 200, 2, true},
		{"page cap on an exact multiple without X-Total", 200, false, 2, 200, 2, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newFakeIntra(t)
			f.routes["/v2/me/slots"] = f.paged(slotItems(tc.n), tc.total)
			from := time.Date(2026, 9, 14, 0, 0, 0, 0, time.UTC)
			list, err := f.client(WithMaxPages(tc.maxPages)).WithToken("tok-1").Slots(context.Background(), from, from.Add(30*24*time.Hour))
			if err != nil {
				t.Fatal(err)
			}
			if len(list.Items) != tc.wantItems || list.Truncated != tc.truncated || len(f.calls) != tc.wantCalls {
				t.Fatalf("items=%d truncated=%v calls=%d; want %d/%v/%d", len(list.Items), list.Truncated, len(f.calls), tc.wantItems, tc.truncated, tc.wantCalls)
			}
			if tc.total && list.Total != tc.n {
				t.Errorf("total %d, want %d", list.Total, tc.n)
			}
			if !tc.total && list.Total != tc.wantItems {
				t.Errorf("total without X-Total should be the item count: %d", list.Total)
			}
		})
	}
}

func TestClientErrorClassification(t *testing.T) {
	cases := []struct {
		name       string
		status     int
		body       string
		headers    []string
		sentinel   error
		retryAfter time.Duration
	}{
		{"401", 401, `{"error":"invalid_token"}`, nil, ErrUnauthorized, 0},
		{"403", 403, `{"error":"forbidden"}`, nil, ErrPermanent, 0},
		{"404", 404, `{"error":"not found"}`, nil, ErrPermanent, 0},
		{"429 with Retry-After", 429, `{"message":"Retry later"}`, []string{"Retry-After", "5"}, ErrRateLimited, 5 * time.Second},
		{"429 bare", 429, ``, nil, ErrRateLimited, DefaultCooldown},
		{"500", 500, `<html>oops</html>`, nil, ErrTransient, 0},
		{"503", 503, ``, nil, ErrTransient, 0},
		{"200 but not an object", 200, `[]`, nil, ErrPermanent, 0},
		{"200 but not json", 200, `<html>`, nil, ErrPermanent, 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newFakeIntra(t)
			f.routes["/v2/projects/1334"] = f.static(tc.status, tc.body, tc.headers...)
			_, err := f.client().WithToken("tok-1").Project(context.Background(), 1334)
			if !errors.Is(err, tc.sentinel) {
				t.Fatalf("got %v, want %v", err, tc.sentinel)
			}
			var e *Error
			if !errors.As(err, &e) {
				t.Fatalf("not an *Error: %T", err)
			}
			if e.Op != "GET /v2/projects/1334" {
				t.Errorf("op: %q", e.Op)
			}
			if tc.retryAfter != 0 && e.RetryAfter != tc.retryAfter {
				t.Errorf("RetryAfter %v, want %v", e.RetryAfter, tc.retryAfter)
			}
			if tc.status >= 400 && e.Status != tc.status {
				t.Errorf("status %d, want %d", e.Status, tc.status)
			}
		})
	}
}

func TestClientNetworkErrorIsTransient(t *testing.T) {
	f := newFakeIntra(t)
	c := f.client()
	f.srv.Close()
	_, err := c.WithToken("tok-1").Project(context.Background(), 1)
	if !errors.Is(err, ErrTransient) {
		t.Fatalf("got %v", err)
	}
}

func TestClientContextCancelled(t *testing.T) {
	f := newFakeIntra(t)
	f.routes["/v2/me"] = f.static(200, string(readTestdata(t, "me.json")))
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := f.client().WithToken("tok-1").Me(ctx)
	if !errors.Is(err, context.Canceled) || !errors.Is(err, ErrTransient) {
		t.Fatalf("cancelled context should surface as a transient error wrapping context.Canceled: %v", err)
	}
	if len(f.calls) != 0 {
		t.Error("no request should be sent with a cancelled context")
	}
}

func TestClientHonoursLimiterCooldown(t *testing.T) {
	f := newFakeIntra(t)
	f.routes["/v2/projects/1"] = f.static(429, `{}`, "Retry-After", "30")
	c := f.client()
	src := c.WithToken("tok-1")
	if _, err := src.Project(context.Background(), 1); !errors.Is(err, ErrRateLimited) {
		t.Fatalf("first: %v", err)
	}
	// The second call must not even reach the server.
	_, err := src.Project(context.Background(), 1)
	var e *Error
	if !errors.As(err, &e) || e.Kind != KindRateLimited || e.RetryAfter != 30*time.Second {
		t.Fatalf("second: %v", err)
	}
	if len(f.calls) != 1 {
		t.Errorf("server saw %d calls, want 1", len(f.calls))
	}
}

func TestClientDecodeFailureIsPermanent(t *testing.T) {
	f := newFakeIntra(t)
	// A scale team without scale.duration: the sync must not guess.
	f.routes["/v2/users/1/scale_teams"] = f.paged([]json.RawMessage{json.RawMessage(
		`{"id": 9, "begin_at": "2026-09-20T04:15:00.000Z", "scale": {"id": 1}, "team": {"id": 2}}`)}, true)
	_, err := f.client().WithToken("tok-1").ScaleTeams(context.Background(), 1, time.Now(), time.Now().Add(time.Hour))
	if !errors.Is(err, ErrPermanent) {
		t.Fatalf("got %v", err)
	}
	// The history read does not need the duration, only a pair — and this
	// team has no project, so the object is skipped, not fatal.
	list, err := f.client().WithToken("tok-1").ScaleTeamHistory(context.Background(), 1)
	if err != nil || len(list.Items) != 0 || list.Skipped != 1 {
		t.Errorf("history: %+v %v", list, err)
	}
	// A page that is not a JSON array is still an error for both.
	f.routes["/v2/users/1/scale_teams"] = f.static(200, `{"error": "surprise"}`)
	if _, err := f.client().WithToken("tok-1").ScaleTeamHistory(context.Background(), 1); !errors.Is(err, ErrPermanent) {
		t.Errorf("non-array page: %v", err)
	}
}

func TestClientSendsUserAgentAndAccept(t *testing.T) {
	f := newFakeIntra(t)
	var ua, accept string
	f.routes["/v2/projects/1"] = func(w http.ResponseWriter, r *http.Request) {
		ua, accept = r.Header.Get("User-Agent"), r.Header.Get("Accept")
		fmt.Fprint(w, `{"id": 1, "name": "p", "slug": "p"}`)
	}
	if _, err := f.client().WithToken("tok-1").Project(context.Background(), 1); err != nil {
		t.Fatal(err)
	}
	if ua != userAgent || accept != "application/json" {
		t.Errorf("ua=%q accept=%q", ua, accept)
	}
}

// locationItems is n sessions of an hour each, one a day backwards from
// the given day, in the intra's shape; the first one is still open.
func locationItems(n int, last time.Time) []json.RawMessage {
	items := make([]json.RawMessage, 0, n)
	for i := 0; i < n; i++ {
		b := last.AddDate(0, 0, -i)
		end := `"` + b.Add(time.Hour).Format("2006-01-02T15:04:05.000Z") + `"`
		if i == 0 {
			end = "null"
		}
		items = append(items, json.RawMessage(fmt.Sprintf(
			`{"id": %d, "begin_at": %q, "end_at": %s, "primary": true, "host": "c1r%ds1", "campus_id": 69, "user": {"id": 100001, "login": "user01"}}`,
			40000001+i, b.Format("2006-01-02T15:04:05.000Z"), end, i%10)))
	}
	return items
}

func TestClientLocationsPaginates(t *testing.T) {
	f := newFakeIntra(t)
	last := time.Date(2026, 10, 13, 1, 0, 0, 0, time.UTC)
	items := locationItems(150, last)
	odd := json.RawMessage(`{"id": 9, "begin_at": null, "end_at": null, "host": "c1r1s1"}`)
	items = append(items[:1], append([]json.RawMessage{odd}, items[1:]...)...)
	f.routes["/v2/users/100001/locations"] = f.paged(items, true)
	from, to := time.Date(2026, 9, 29, 0, 0, 0, 0, time.UTC), time.Date(2026, 10, 14, 1, 0, 0, 0, time.UTC)
	list, err := f.client().WithToken("tok-1").Locations(context.Background(), 100001, from, to)
	if err != nil {
		t.Fatal(err)
	}
	if len(list.Items) != 150 || list.Total != 151 || list.Truncated || list.Skipped != 1 {
		t.Fatalf("list: %d sessions, total %d, truncated %v, skipped %d", len(list.Items), list.Total, list.Truncated, list.Skipped)
	}
	want := []string{
		"GET /v2/users/100001/locations?page%5Bnumber%5D=1&page%5Bsize%5D=100&range%5Bbegin_at%5D=2026-09-29T00%3A00%3A00Z%2C2026-10-14T01%3A00%3A00Z",
		"GET /v2/users/100001/locations?page%5Bnumber%5D=2&page%5Bsize%5D=100&range%5Bbegin_at%5D=2026-09-29T00%3A00%3A00Z%2C2026-10-14T01%3A00%3A00Z",
	}
	if len(f.calls) != 2 || f.calls[0] != want[0] || f.calls[1] != want[1] {
		t.Errorf("calls:\n got %v\nwant %v", f.calls, want)
	}
	if first := list.Items[0]; first.EndAt != nil || !first.BeginAt.Equal(last) || first.CampusID != 69 || !first.Primary {
		t.Errorf("the open session: %+v", first)
	}
	if second := list.Items[1]; second.EndAt == nil || !second.EndAt.Equal(last.AddDate(0, 0, -1).Add(time.Hour)) {
		t.Errorf("a closed session: %+v", second)
	}
	// The page cap truncates the list like any other.
	f.calls = nil
	list, err = f.client(WithMaxPages(1)).WithToken("tok-1").Locations(context.Background(), 100001, from, to)
	if err != nil {
		t.Fatal(err)
	}
	if len(list.Items) != 99 || !list.Truncated || len(f.calls) != 1 {
		t.Errorf("capped: %d sessions, truncated %v, calls %d", len(list.Items), list.Truncated, len(f.calls))
	}
	// Errors are classified like every other call's.
	f.routes["/v2/users/100001/locations"] = f.static(403, `{"error":"Access Denied"}`)
	if _, err := f.client().WithToken("tok-1").Locations(context.Background(), 100001, from, to); !errors.Is(err, ErrPermanent) {
		t.Errorf("403: %v", err)
	}
}
