package api

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jihoon42/slot-reminder-server/internal/store"
)

// The fakeAuth principal is user 100001 in Asia/Seoul.

func seoulZone(t *testing.T) *time.Location {
	t.Helper()
	loc, err := time.LoadLocation("Asia/Seoul")
	if err != nil {
		t.Fatal(err)
	}
	return loc
}

func mustExec(t *testing.T, pool *store.Pool, stmt string, args ...any) {
	t.Helper()
	if _, err := pool.Exec(context.Background(), stmt, args...); err != nil {
		t.Fatalf("%s: %v", stmt, err)
	}
}

// ---------------------------------------------------------------- timetables

func TestTimetableCRUD(t *testing.T) {
	h, pool := newDBServer(t)
	rec, body := request(t, h, http.MethodPost, "/v1/me/timetables", goodToken, `{"name":"2026-2","valid_from":"2026-09-01","valid_to":"2026-12-20"}`)
	if rec.Code != 201 {
		t.Fatalf("create: %d %s", rec.Code, rec.Body.String())
	}
	if body["name"] != "2026-2" || body["valid_from"] != "2026-09-01" || body["valid_to"] != "2026-12-20" || len(body["items"].([]any)) != 0 {
		t.Errorf("created: %v", body)
	}
	id := int64(body["id"].(float64))
	path := fmt.Sprintf("/v1/me/timetables/%d", id)

	rec, body = request(t, h, http.MethodPatch, path, goodToken, `{"name":"2026 가을","valid_from":"2026-09-01","valid_to":"2026-12-31"}`)
	if rec.Code != 200 || body["name"] != "2026 가을" || body["valid_to"] != "2026-12-31" {
		t.Errorf("patch: %d %v", rec.Code, body)
	}
	rec, list := requestList(t, h, http.MethodGet, "/v1/me/timetables", goodToken, "")
	if rec.Code != 200 || len(list) != 1 || list[0]["name"] != "2026 가을" {
		t.Errorf("list: %d %v", rec.Code, list)
	}

	// Someone else's timetable is invisible.
	mustExec(t, pool, `INSERT INTO timetables (user_id, name, valid_from, valid_to) VALUES (100002, 'theirs', '2026-01-01', '2026-12-31')`)
	var otherID int64
	if err := pool.QueryRow(context.Background(), `SELECT id FROM timetables WHERE user_id = 100002`).Scan(&otherID); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ method, body string }{{http.MethodGet, ""}, {http.MethodPatch, `{"name":"x","valid_from":"2026-01-01","valid_to":"2026-01-02"}`}, {http.MethodDelete, ""}} {
		if rec, _ := request(t, h, c.method, fmt.Sprintf("/v1/me/timetables/%d", otherID), goodToken, c.body); rec.Code != 404 {
			t.Errorf("%s on another user's timetable: %d", c.method, rec.Code)
		}
	}

	// Validation.
	for name, b := range map[string]string{
		"blank name": `{"name":"  ","valid_from":"2026-09-01","valid_to":"2026-12-20"}`,
		"reversed":   `{"name":"x","valid_from":"2026-12-20","valid_to":"2026-09-01"}`,
		"bad date":   `{"name":"x","valid_from":"2026-13-01","valid_to":"2026-12-20"}`,
		"missing":    `{"name":"x"}`,
		"empty body": ``,
		"long name":  `{"name":"` + strings.Repeat("n", 101) + `","valid_from":"2026-09-01","valid_to":"2026-12-20"}`,
	} {
		if rec, _ := request(t, h, http.MethodPost, "/v1/me/timetables", goodToken, b); rec.Code != 400 {
			t.Errorf("%s: %d %s", name, rec.Code, rec.Body.String())
		}
	}

	rec, _ = request(t, h, http.MethodDelete, path, goodToken, "")
	if rec.Code != 204 {
		t.Errorf("delete: %d", rec.Code)
	}
	if rec, _ := request(t, h, http.MethodGet, path, goodToken, ""); rec.Code != 404 {
		t.Errorf("get after delete: %d", rec.Code)
	}
}

func TestTimetableItemsAndOverlap(t *testing.T) {
	h, pool := newDBServer(t)
	_, tt := request(t, h, http.MethodPost, "/v1/me/timetables", goodToken, `{"name":"2026-2","valid_from":"2026-09-01","valid_to":"2026-12-20"}`)
	ttID := int64(tt["id"].(float64))
	items := fmt.Sprintf("/v1/me/timetables/%d/items", ttID)

	rec, body := request(t, h, http.MethodPost, items, goodToken,
		`{"title":"운영체제","color":"#3366FF","location":"T동 301","times":[{"weekday":3,"start_minute":540,"end_minute":630},{"weekday":1,"start_minute":540,"end_minute":630,"location":"온라인"}]}`)
	if rec.Code != 201 {
		t.Fatalf("create item: %d %s", rec.Code, rec.Body.String())
	}
	times := body["times"].([]any)
	if body["title"] != "운영체제" || body["color"] != "#3366FF" || len(times) != 2 ||
		times[0].(map[string]any)["weekday"].(float64) != 1 || times[0].(map[string]any)["location"] != "온라인" || times[1].(map[string]any)["location"] != nil {
		t.Errorf("item: %v", body)
	}
	itemID := int64(body["id"].(float64))
	itemPath := fmt.Sprintf("%s/%d", items, itemID)

	// A second item overlapping Monday 09:00–10:30 is refused as a whole.
	rec, body = request(t, h, http.MethodPost, items, goodToken,
		`{"title":"알고리즘","times":[{"weekday":2,"start_minute":600,"end_minute":690},{"weekday":1,"start_minute":600,"end_minute":690}]}`)
	if rec.Code != 409 || body["code"] != "overlap" {
		t.Fatalf("overlap: %d %v", rec.Code, body)
	}
	var n int
	if err := pool.QueryRow(context.Background(), `SELECT count(*) FROM timetable_items`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Errorf("refused item left rows behind: %d items", n)
	}
	// Back to back is fine (half-open intervals).
	rec, _ = request(t, h, http.MethodPost, items, goodToken, `{"title":"알고리즘","times":[{"weekday":1,"start_minute":630,"end_minute":720}]}`)
	if rec.Code != 201 {
		t.Errorf("adjacent cell: %d %s", rec.Code, rec.Body.String())
	}

	// Moving a cell onto its own old position is fine; onto the other item is not,
	// and a refused replace leaves the old cells untouched.
	rec, body = request(t, h, http.MethodPut, itemPath, goodToken, `{"title":"운영체제","times":[{"weekday":1,"start_minute":560,"end_minute":630}]}`)
	if rec.Code != 200 || len(body["times"].([]any)) != 1 || body["color"] != nil {
		t.Errorf("replace: %d %v", rec.Code, body)
	}
	rec, body = request(t, h, http.MethodPut, itemPath, goodToken, `{"title":"운영체제","times":[{"weekday":1,"start_minute":600,"end_minute":700}]}`)
	if rec.Code != 409 || body["code"] != "overlap" {
		t.Errorf("replace overlap: %d %v", rec.Code, body)
	}
	_, got := request(t, h, http.MethodGet, fmt.Sprintf("/v1/me/timetables/%d", ttID), goodToken, "")
	for _, it := range got["items"].([]any) {
		m := it.(map[string]any)
		if int64(m["id"].(float64)) == itemID {
			cell := m["times"].([]any)[0].(map[string]any)
			if cell["start_minute"].(float64) != 560 || cell["end_minute"].(float64) != 630 {
				t.Errorf("failed replace changed the cells: %v", cell)
			}
		}
	}

	// Validation.
	for name, b := range map[string]string{
		"no cells":      `{"title":"x","times":[]}`,
		"weekday 8":     `{"title":"x","times":[{"weekday":8,"start_minute":0,"end_minute":60}]}`,
		"end<=start":    `{"title":"x","times":[{"weekday":1,"start_minute":60,"end_minute":60}]}`,
		"end too large": `{"title":"x","times":[{"weekday":1,"start_minute":60,"end_minute":1441}]}`,
		"bad color":     `{"title":"x","color":"blue","times":[{"weekday":1,"start_minute":0,"end_minute":60}]}`,
		"blank title":   `{"title":" ","times":[{"weekday":1,"start_minute":0,"end_minute":60}]}`,
	} {
		if rec, _ := request(t, h, http.MethodPost, items, goodToken, b); rec.Code != 400 {
			t.Errorf("%s: %d %s", name, rec.Code, rec.Body.String())
		}
	}
	// Unknown timetable: 404, nothing written.
	if rec, _ := request(t, h, http.MethodPost, "/v1/me/timetables/999999/items", goodToken, `{"title":"x","times":[{"weekday":1,"start_minute":0,"end_minute":60}]}`); rec.Code != 404 {
		t.Errorf("item on unknown timetable: %d", rec.Code)
	}
	if rec, _ := request(t, h, http.MethodDelete, itemPath, goodToken, ""); rec.Code != 204 {
		t.Errorf("delete item: %d", rec.Code)
	}
	if rec, _ := request(t, h, http.MethodDelete, itemPath, goodToken, ""); rec.Code != 404 {
		t.Errorf("delete item twice: %d", rec.Code)
	}
}

// ---------------------------------------------------------------- events

func TestEventsCRUDAndAllDayRule(t *testing.T) {
	h, _ := newDBServer(t)
	rec, body := request(t, h, http.MethodPost, "/v1/me/events", goodToken,
		`{"title":"치과","starts_at":"2026-09-18T05:00:00Z","ends_at":"2026-09-18T06:00:00Z","location":"강남"}`)
	if rec.Code != 201 || body["type"] != "event" || body["all_day"] != false || body["starts_at"] != "2026-09-18T05:00:00Z" {
		t.Fatalf("create: %d %v", rec.Code, body)
	}
	id := int64(body["id"].(float64))
	path := fmt.Sprintf("/v1/me/events/%d", id)

	// All-day: Seoul midnight is 15:00Z the day before.
	rec, body = request(t, h, http.MethodPatch, path, goodToken,
		`{"title":"휴가","starts_at":"2026-09-17T15:00:00Z","ends_at":"2026-09-18T15:00:00Z","all_day":true}`)
	if rec.Code != 200 || body["all_day"] != true || body["location"] != nil {
		t.Errorf("all-day patch: %d %v", rec.Code, body)
	}
	rec, body = request(t, h, http.MethodPatch, path, goodToken,
		`{"title":"휴가","starts_at":"2026-09-18T00:00:00Z","ends_at":"2026-09-19T00:00:00Z","all_day":true}`)
	if rec.Code != 400 || body["details"].(map[string]any)["all_day"] == nil {
		t.Errorf("all-day on UTC midnight must be refused for a Seoul user: %d %v", rec.Code, body)
	}
	for name, b := range map[string]string{
		"reversed":  `{"title":"x","starts_at":"2026-09-18T06:00:00Z","ends_at":"2026-09-18T05:00:00Z"}`,
		"bad color": `{"title":"x","starts_at":"2026-09-18T05:00:00Z","ends_at":"2026-09-18T06:00:00Z","color":"red"}`,
		"no title":  `{"starts_at":"2026-09-18T05:00:00Z","ends_at":"2026-09-18T06:00:00Z"}`,
		"bad time":  `{"title":"x","starts_at":"tomorrow","ends_at":"2026-09-18T06:00:00Z"}`,
	} {
		if rec, _ := request(t, h, http.MethodPost, "/v1/me/events", goodToken, b); rec.Code != 400 {
			t.Errorf("%s: %d %s", name, rec.Code, rec.Body.String())
		}
	}
	rec, list := requestList(t, h, http.MethodGet, "/v1/me/events?from=2026-09-17T00:00:00Z&to=2026-09-19T00:00:00Z", goodToken, "")
	if rec.Code != 200 || len(list) != 1 || list[0]["title"] != "휴가" {
		t.Errorf("list: %d %v", rec.Code, list)
	}
	rec, list = requestList(t, h, http.MethodGet, "/v1/me/events?from=2026-09-18T15:00:00Z&to=2026-09-19T00:00:00Z", goodToken, "")
	if rec.Code != 200 || len(list) != 0 {
		t.Errorf("range starting at the event's end must not include it: %v", list)
	}
	if rec, _ := request(t, h, http.MethodDelete, path, goodToken, ""); rec.Code != 204 {
		t.Errorf("delete: %d", rec.Code)
	}
	if rec, _ := request(t, h, http.MethodPatch, path, goodToken, `{"title":"x","starts_at":"2026-09-18T05:00:00Z","ends_at":"2026-09-18T06:00:00Z"}`); rec.Code != 404 {
		t.Errorf("patch after delete: %d", rec.Code)
	}
}

// ---------------------------------------------------------------- string limits

// The spec's maxLength counts characters (Unicode code points, which is what
// the apps count too), not UTF-8 bytes: 한글 is three bytes per character, so
// 100 of them are 300 bytes and must still fit a 100-character limit.
func TestStringLimitsCountCharacters(t *testing.T) {
	h, _ := newDBServer(t)
	_, tt := request(t, h, http.MethodPost, "/v1/me/timetables", goodToken, `{"name":"2026-2","valid_from":"2026-09-01","valid_to":"2026-12-20"}`)
	items := fmt.Sprintf("/v1/me/timetables/%d/items", int64(tt["id"].(float64)))
	ko := func(n int) string { return strings.Repeat("가", n) }
	timetable := func(name string) string {
		return `{"name":"` + name + `","valid_from":"2026-09-01","valid_to":"2026-12-20"}`
	}
	item := func(title, location, memo, cell string) string {
		return `{"title":"` + title + `","location":"` + location + `","memo":"` + memo +
			`","times":[{"weekday":1,"start_minute":540,"end_minute":630,"location":"` + cell + `"}]}`
	}
	event := func(title, location, memo string) string {
		return `{"title":"` + title + `","starts_at":"2026-09-18T05:00:00Z","ends_at":"2026-09-18T06:00:00Z","location":"` + location + `","memo":"` + memo + `"}`
	}
	cases := []struct {
		name, path, body string
		want             int
		field            string // the details key a 400 must name
	}{
		{"timetable name 100", "/v1/me/timetables", timetable(ko(100)), 201, ""},
		{"timetable name 101", "/v1/me/timetables", timetable(ko(101)), 400, "name"},
		{"item title 67 (201 bytes, refused while bytes were counted)", items, item(ko(67), "x", "x", "x"), 201, ""},
		{"item title 200", items, item(ko(200), "x", "x", "x"), 201, ""},
		{"item title 201", items, item(ko(201), "x", "x", "x"), 400, "title"},
		{"item location 200", items, item("x", ko(200), "x", "x"), 201, ""},
		{"item location 201", items, item("x", ko(201), "x", "x"), 400, "location"},
		{"item memo 2000", items, item("x", "x", ko(2000), "x"), 201, ""},
		{"item memo 2001", items, item("x", "x", ko(2001), "x"), 400, "memo"},
		{"cell location 200", items, item("x", "x", "x", ko(200)), 201, ""},
		{"cell location 201", items, item("x", "x", "x", ko(201)), 400, "times[0].location"},
		{"event title 200", "/v1/me/events", event(ko(200), "x", "x"), 201, ""},
		{"event title 201", "/v1/me/events", event(ko(201), "x", "x"), 400, "title"},
		{"event location 200", "/v1/me/events", event("x", ko(200), "x"), 201, ""},
		{"event location 201", "/v1/me/events", event("x", ko(201), "x"), 400, "location"},
		{"event memo 2000", "/v1/me/events", event("x", "x", ko(2000)), 201, ""},
		{"event memo 2001", "/v1/me/events", event("x", "x", ko(2001)), 400, "memo"},
	}
	for _, c := range cases {
		rec, body := request(t, h, http.MethodPost, c.path, goodToken, c.body)
		if rec.Code != c.want {
			t.Errorf("%s: %d %s", c.name, rec.Code, rec.Body.String())
			continue
		}
		if c.want == 400 {
			if details, _ := body["details"].(map[string]any); details[c.field] == nil {
				t.Errorf("%s: details must name %s: %v", c.name, c.field, body)
			}
			continue
		}
		// The item cases share one cell, so each accepted row goes before the next.
		if rec, _ := request(t, h, http.MethodDelete, fmt.Sprintf("%s/%d", c.path, int64(body["id"].(float64))), goodToken, ""); rec.Code != 204 {
			t.Errorf("%s: delete: %d", c.name, rec.Code)
		}
	}
}

// ---------------------------------------------------------------- agenda

// seedAgenda: a timetable with 운영체제 on Wednesdays 14:00–15:30 KST, a
// dentist event, an evaluation on Wednesday 2026-09-16 14:00 KST (in the
// class), one open 2 h window on Thursday, and a sync state.
func seedAgenda(t *testing.T, h http.Handler, pool *store.Pool) {
	t.Helper()
	_, tt := request(t, h, http.MethodPost, "/v1/me/timetables", goodToken, `{"name":"2026-2","valid_from":"2026-09-01","valid_to":"2026-12-20"}`)
	ttID := int64(tt["id"].(float64))
	if rec, _ := request(t, h, http.MethodPost, fmt.Sprintf("/v1/me/timetables/%d/items", ttID), goodToken,
		`{"title":"운영체제","times":[{"weekday":3,"start_minute":840,"end_minute":930}]}`); rec.Code != 201 {
		t.Fatalf("seed item: %d %s", rec.Code, rec.Body.String())
	}
	if rec, _ := request(t, h, http.MethodPost, "/v1/me/events", goodToken,
		`{"title":"치과","starts_at":"2026-09-17T09:00:00Z","ends_at":"2026-09-17T10:00:00Z"}`); rec.Code != 201 {
		t.Fatalf("seed event: %d %s", rec.Code, rec.Body.String())
	}
	seoul := seoulZone(t)
	eval := time.Date(2026, 9, 16, 14, 0, 0, 0, seoul)
	mustExec(t, pool, `INSERT INTO projects (id, name, slug) VALUES (1327, 'Philosophers', 'philosophers')`)
	mustExec(t, pool, `INSERT INTO evaluations (id, team_id, team_name, project_id, begin_at, duration_seconds, end_at) VALUES (9000001, 8000001, 'user01''s group', 1327, $1, 1800, $2)`, eval, eval.Add(30*time.Minute))
	mustExec(t, pool, `INSERT INTO evaluation_participants (evaluation_id, intra_user_id, role) VALUES (9000001, 100002, 'corrector'), (9000001, 100001, 'corrected')`)
	// A cancelled one on Friday, hidden corrector.
	cancelled := time.Date(2026, 9, 18, 10, 0, 0, 0, seoul)
	mustExec(t, pool, `INSERT INTO evaluations (id, team_id, project_id, begin_at, duration_seconds, end_at, cancelled_at) VALUES (9000002, 8000002, 1327, $1, 3600, $2, now())`, cancelled, cancelled.Add(time.Hour))
	mustExec(t, pool, `INSERT INTO evaluation_participants (evaluation_id, intra_user_id, role) VALUES (9000002, 100001, 'corrected')`)
	w := time.Date(2026, 9, 17, 17, 0, 0, 0, seoul)
	for i := 0; i < 8; i++ {
		b := w.Add(time.Duration(i) * 15 * time.Minute)
		mustExec(t, pool, `INSERT INTO slots (id, user_id, begin_at, end_at, booking) VALUES ($1, 100001, $2, $3, 'free')`, int64(7000001+i), b, b.Add(15*time.Minute))
	}
	mustExec(t, pool, `INSERT INTO sync_states (user_id, next_sync_at, last_success_at) VALUES (100001, now() + interval '1 hour', '2026-09-15T01:00:00Z')`)
}

func TestAgendaMergesEverything(t *testing.T) {
	h, pool := newDBServer(t)
	seedAgenda(t, h, pool)
	// Mon 14 Sep 00:00 KST .. Mon 21 Sep 00:00 KST
	rec, body := request(t, h, http.MethodGet, "/v1/me/agenda?from=2026-09-13T15:00:00Z&to=2026-09-20T15:00:00Z", goodToken, "")
	if rec.Code != 200 {
		t.Fatalf("agenda: %d %s", rec.Code, rec.Body.String())
	}
	if body["last_sync_at"] != "2026-09-15T01:00:00Z" || body["from"] != "2026-09-13T15:00:00Z" {
		t.Errorf("header: %v", body)
	}
	items := body["items"].([]any)
	var kinds []string
	for _, it := range items {
		kinds = append(kinds, it.(map[string]any)["type"].(string))
	}
	// Wed 14:00 class and evaluation (same start: class first), Thu 17:00 window, Thu 18:00 dentist.
	want := []string{"class", "evaluation", "slot_window", "event"}
	if strings.Join(kinds, ",") != strings.Join(want, ",") {
		t.Fatalf("kinds: %v (want %v)", kinds, want)
	}
	class := items[0].(map[string]any)
	if class["title"] != "운영체제" || class["starts_at"] != "2026-09-16T05:00:00Z" || class["ends_at"] != "2026-09-16T06:30:00Z" {
		t.Errorf("class occurrence: %v", class)
	}
	eval := items[1].(map[string]any)
	conflicts := eval["conflicts"].([]any)
	if eval["id"].(float64) != 9000001 || eval["role"] != "corrected" || eval["status"] != "scheduled" || eval["corrector_login"] != "user02" ||
		eval["project"].(map[string]any)["slug"] != "philosophers" || eval["team"].(map[string]any)["name"] != "user01's group" ||
		len(conflicts) != 1 || conflicts[0].(map[string]any)["type"] != "class" || conflicts[0].(map[string]any)["title"] != "운영체제" {
		t.Errorf("evaluation: %v", eval)
	}
	window := items[2].(map[string]any)
	if window["chunk_count"].(float64) != 8 || window["begin_at"] != "2026-09-17T08:00:00Z" || len(window["conflicts"].([]any)) != 1 {
		t.Errorf("window (dentist 18:00 KST overlaps 17:00–19:00): %v", window)
	}
	// The cancelled evaluation is not in the agenda.
	for _, it := range items {
		if m := it.(map[string]any); m["type"] == "evaluation" && m["id"].(float64) == 9000002 {
			t.Error("cancelled evaluation in the agenda")
		}
	}

	// Range validation.
	for name, q := range map[string]string{
		"missing to": "from=2026-09-13T15:00:00Z",
		"reversed":   "from=2026-09-20T15:00:00Z&to=2026-09-13T15:00:00Z",
		"too long":   "from=2026-09-13T15:00:00Z&to=2026-12-13T15:00:00Z",
		"not a time": "from=yesterday&to=2026-09-20T15:00:00Z",
	} {
		if rec, _ := request(t, h, http.MethodGet, "/v1/me/agenda?"+q, goodToken, ""); rec.Code != 400 {
			t.Errorf("%s: %d", name, rec.Code)
		}
	}
	if rec, _ := request(t, h, http.MethodGet, "/v1/me/agenda?from=2026-09-13T15:00:00Z&to=2026-09-20T15:00:00Z", "", ""); rec.Code != 401 {
		t.Errorf("no session: %d", rec.Code)
	}
}

func TestEvaluationAndWindowLists(t *testing.T) {
	h, pool := newDBServer(t)
	seedAgenda(t, h, pool)
	rng := "from=2026-09-13T15:00:00Z&to=2026-09-20T15:00:00Z"
	rec, list := requestList(t, h, http.MethodGet, "/v1/me/evaluations?"+rng, goodToken, "")
	if rec.Code != 200 || len(list) != 1 {
		t.Fatalf("evaluations: %d %v", rec.Code, list)
	}
	rec, list = requestList(t, h, http.MethodGet, "/v1/me/evaluations?"+rng+"&include_cancelled=true", goodToken, "")
	if rec.Code != 200 || len(list) != 2 || list[1]["status"] != "cancelled" || list[1]["corrector_login"] != nil || list[1]["cancelled_at"] == nil {
		t.Errorf("with cancelled: %d %v", rec.Code, list)
	}
	rec, list = requestList(t, h, http.MethodGet, "/v1/me/slots/windows?"+rng, goodToken, "")
	if rec.Code != 200 || len(list) != 1 || list[0]["type"] != "slot_window" || len(list[0]["conflicts"].([]any)) != 1 {
		t.Errorf("windows: %d %v", rec.Code, list)
	}
}

// An upcoming evaluation seen by its corrector has no team yet (the intra
// hides it until the evaluation starts): the API keeps the Evaluation shape
// and spells the hidden team as id 0 with a null name (api/openapi.yaml).
func TestHiddenTeamIsSpelledAsZero(t *testing.T) {
	h, pool := newDBServer(t)
	begin := time.Date(2026, 9, 18, 2, 0, 0, 0, time.UTC)
	mustExec(t, pool, `INSERT INTO evaluations (id, begin_at, duration_seconds, end_at) VALUES (9000003, $1, 900, $2)`, begin, begin.Add(15*time.Minute))
	mustExec(t, pool, `INSERT INTO evaluation_participants (evaluation_id, intra_user_id, role) VALUES (9000003, 100001, 'corrector')`)
	rec, list := requestList(t, h, http.MethodGet, "/v1/me/evaluations?from=2026-09-13T15:00:00Z&to=2026-09-20T15:00:00Z", goodToken, "")
	if rec.Code != 200 || len(list) != 1 {
		t.Fatalf("evaluations: %d %v", rec.Code, list)
	}
	e := list[0]
	team := e["team"].(map[string]any)
	if team["id"].(float64) != 0 || team["name"] != nil || e["project"] != nil || e["role"] != "corrector" || e["status"] != "scheduled" ||
		e["corrector_login"] != "user01" || len(e["corrected_logins"].([]any)) != 0 || e["duration_seconds"].(float64) != 900 {
		t.Errorf("hidden-team evaluation: %v", e)
	}
}

// All-day events are in the agenda but never in conflicts: an all-day
// Wednesday under the evaluation and a three-day one under the window too
// leave each with only its class or dentist.
func TestAllDayEventsStayInTheAgendaWithoutConflicts(t *testing.T) {
	h, pool := newDBServer(t)
	seedAgenda(t, h, pool)
	for _, e := range []string{
		`{"title":"휴가","starts_at":"2026-09-15T15:00:00Z","ends_at":"2026-09-16T15:00:00Z","all_day":true}`,    // Wed (KST)
		`{"title":"추석 연휴","starts_at":"2026-09-15T15:00:00Z","ends_at":"2026-09-18T15:00:00Z","all_day":true}`, // Wed–Fri
	} {
		if rec, _ := request(t, h, http.MethodPost, "/v1/me/events", goodToken, e); rec.Code != 201 {
			t.Fatalf("all-day event: %d %s", rec.Code, rec.Body.String())
		}
	}
	titles := func(item map[string]any) []string {
		var out []string
		for _, c := range item["conflicts"].([]any) {
			out = append(out, c.(map[string]any)["title"].(string))
		}
		return out
	}
	rng := "from=2026-09-13T15:00:00Z&to=2026-09-20T15:00:00Z"
	rec, body := request(t, h, http.MethodGet, "/v1/me/agenda?"+rng, goodToken, "")
	if rec.Code != 200 {
		t.Fatalf("agenda: %d %s", rec.Code, rec.Body.String())
	}
	allDay := 0
	for _, it := range body["items"].([]any) {
		item := it.(map[string]any)
		switch item["type"] {
		case "event":
			if item["all_day"] == true {
				allDay++
			}
		case "evaluation":
			if got := titles(item); len(got) != 1 || got[0] != "운영체제" {
				t.Errorf("evaluation conflicts: %v", got)
			}
		case "slot_window":
			if got := titles(item); len(got) != 1 || got[0] != "치과" {
				t.Errorf("window conflicts: %v", got)
			}
		}
	}
	if allDay != 2 {
		t.Errorf("all-day events in the agenda: %d, want 2", allDay)
	}
	// The lists attach conflicts by the same rule.
	_, list := requestList(t, h, http.MethodGet, "/v1/me/evaluations?"+rng, goodToken, "")
	if len(list) != 1 || len(titles(list[0])) != 1 {
		t.Errorf("evaluations: %v", list)
	}
	_, list = requestList(t, h, http.MethodGet, "/v1/me/slots/windows?"+rng, goodToken, "")
	if len(list) != 1 || len(titles(list[0])) != 1 {
		t.Errorf("windows: %v", list)
	}
}

// ---------------------------------------------------------------- sync

func TestSyncStatusAndRequest(t *testing.T) {
	h, pool := newDBServer(t)
	// No row yet (demo-like): 404.
	if rec, _ := request(t, h, http.MethodGet, "/v1/me/sync", goodToken, ""); rec.Code != 404 {
		t.Errorf("no sync row: %d", rec.Code)
	}
	mustExec(t, pool, `INSERT INTO sync_states (user_id, next_sync_at, last_success_at, consecutive_failures) VALUES (100001, now() + interval '30 minutes', now() - interval '10 minutes', 2)`)
	rec, body := request(t, h, http.MethodGet, "/v1/me/sync", goodToken, "")
	if rec.Code != 200 || body["consecutive_failures"].(float64) != 2 || body["requested"] != false || body["paused_reason"] != nil || body["last_success_at"] == nil {
		t.Errorf("status: %d %v", rec.Code, body)
	}
	rec, body = request(t, h, http.MethodPost, "/v1/me/sync", goodToken, "")
	if rec.Code != 202 || body["requested"] != true {
		t.Errorf("request: %d %v", rec.Code, body)
	}
	next, err := time.Parse(time.RFC3339Nano, body["next_sync_at"].(string))
	if err != nil || time.Until(next) > time.Second {
		t.Errorf("next_sync_at not moved to now: %v %v", body["next_sync_at"], err)
	}
	// Already due: nothing to move.
	rec, body = request(t, h, http.MethodPost, "/v1/me/sync", goodToken, "")
	if rec.Code != 202 || body["requested"] != false {
		t.Errorf("second request: %d %v", rec.Code, body)
	}
	// A sync that started seconds ago holds the request back.
	mustExec(t, pool, `UPDATE sync_states SET next_sync_at = now() + interval '5 minutes', last_started_at = now() - interval '5 seconds'`)
	rec, body = request(t, h, http.MethodPost, "/v1/me/sync", goodToken, "")
	if rec.Code != 202 || body["requested"] != false {
		t.Errorf("recent sync: %d %v", rec.Code, body)
	}
	// Paused: 409 with the sync_paused code.
	mustExec(t, pool, `UPDATE sync_states SET paused_reason = 'token_invalid'`)
	rec, body = request(t, h, http.MethodPost, "/v1/me/sync", goodToken, "")
	if rec.Code != 409 || body["code"] != "sync_paused" {
		t.Errorf("paused: %d %v", rec.Code, body)
	}
	rec, body = request(t, h, http.MethodGet, "/v1/me/sync", goodToken, "")
	if rec.Code != 200 || body["paused_reason"] != "token_invalid" {
		t.Errorf("paused status: %d %v", rec.Code, body)
	}
}
