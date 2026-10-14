package api

import (
	"net/http"
	"testing"
)

// newExamsServer seeds, next to the test users, one exam of user01's on
// Wednesday 2026-09-16 14:00–17:00 KST (05:00Z–08:00Z) with a class, a
// timed event and an all-day event over it and an open window across its
// start; another of theirs in October; one of user02's only; and the
// review account with a seeded exam.
func newExamsServer(t *testing.T, cfg ExamsConfig) (http.Handler, func(stmt string)) {
	t.Helper()
	h, pool := newDBServerWith(t, func(d *Deps) { d.Exams = cfg })
	exec := func(stmt string) { mustExec(t, pool, stmt) }
	for _, stmt := range []string{
		`INSERT INTO exams (id, name, begin_at, end_at, location, campus_id) VALUES
		    (20001, 'EXAM', '2026-09-16T05:00:00Z', '2026-09-16T08:00:00Z', 'cluster3', 69),
		    (20002, 'EXAM', '2026-10-30T05:00:00Z', '2026-10-30T08:00:00Z', NULL, NULL),
		    (20003, 'EXAM', '2026-09-18T05:00:00Z', '2026-09-18T08:00:00Z', 'cluster1', 69),
		    (-1, 'Exam Rank 02', '2026-09-16T06:00:00Z', '2026-09-16T09:00:00Z', 'Cluster 3', -1)`,
		`INSERT INTO intra_users (id, login, campus_id) VALUES (-1, 'demo', -1)`,
		`INSERT INTO users (id, is_demo, timezone) VALUES (-1, true, 'Asia/Seoul')`,
		`INSERT INTO exam_registrations (user_id, exam_id) VALUES (100001, 20001), (100001, 20002), (100002, 20003), (-1, -1)`,
		`INSERT INTO sync_states (user_id, exams_synced_at) VALUES (100001, '2026-09-15T00:00:00Z')`,
		// A class on Wednesdays 15:00–16:30 KST, a dentist 15:00–16:00 KST, a
		// holiday all day (never a conflict).
		`INSERT INTO timetables (id, user_id, name, valid_from, valid_to) OVERRIDING SYSTEM VALUE VALUES (1, 100001, '2026-2', '2026-09-01', '2026-12-20')`,
		`INSERT INTO timetable_items (id, timetable_id, title) OVERRIDING SYSTEM VALUE VALUES (1, 1, '운영체제')`,
		`INSERT INTO timetable_item_times (item_id, timetable_id, weekday, start_minute, end_minute) VALUES (1, 1, 3, 900, 990)`,
		`INSERT INTO personal_events (user_id, title, starts_at, ends_at) VALUES (100001, 'Dentist', '2026-09-16T06:00:00Z', '2026-09-16T07:00:00Z')`,
		`INSERT INTO personal_events (user_id, title, starts_at, ends_at, all_day) VALUES (100001, 'Holiday', '2026-09-15T15:00:00Z', '2026-09-16T15:00:00Z', true)`,
		// Four free chunks 13:30–14:30 KST (across the exam's start), four
		// more 18:00–19:00 KST (after it).
		`INSERT INTO slots (id, user_id, begin_at, end_at, booking)
		 SELECT 7000 + i, 100001, '2026-09-16T04:30:00Z'::timestamptz + (i * interval '15 min'), '2026-09-16T04:30:00Z'::timestamptz + ((i + 1) * interval '15 min'), 'free'
		 FROM generate_series(0, 3) AS i`,
		`INSERT INTO slots (id, user_id, begin_at, end_at, booking)
		 SELECT 7100 + i, 100001, '2026-09-16T09:00:00Z'::timestamptz + (i * interval '15 min'), '2026-09-16T09:00:00Z'::timestamptz + ((i + 1) * interval '15 min'), 'free'
		 FROM generate_series(0, 3) AS i`,
	} {
		exec(stmt)
	}
	return h, exec
}

const examWeek = "/v1/me/exams?from=2026-09-14T00:00:00Z&to=2026-09-21T00:00:00Z"

// GET /me/exams serves the user's registered exams in the range with what
// overlaps them; the range is validated like the agenda's.
func TestListExams(t *testing.T) {
	h, exec := newExamsServer(t, ExamsConfig{Enabled: true})
	rec, body := request(t, h, http.MethodGet, examWeek, goodToken, "")
	if rec.Code != 200 {
		t.Fatalf("exams: %d %s", rec.Code, rec.Body.String())
	}
	if body["enabled"] != true || body["as_of"] != "2026-09-15T00:00:00Z" {
		t.Errorf("list: %v", body)
	}
	items := body["items"].([]any)
	if len(items) != 1 {
		t.Fatalf("items: %v", items)
	}
	x := items[0].(map[string]any)
	if x["id"] != float64(20001) || x["name"] != "EXAM" || x["location"] != "cluster3" || x["campus_id"] != float64(69) ||
		x["begin_at"] != "2026-09-16T05:00:00Z" || x["end_at"] != "2026-09-16T08:00:00Z" {
		t.Errorf("exam: %v", x)
	}
	conflicts := x["conflicts"].([]any)
	if len(conflicts) != 2 {
		t.Fatalf("conflicts: %v", conflicts)
	}
	if c := conflicts[0].(map[string]any); c["type"] != "class" || c["title"] != "운영체제" || c["starts_at"] != "2026-09-16T06:00:00Z" || c["ends_at"] != "2026-09-16T07:30:00Z" {
		t.Errorf("class conflict: %v", c)
	}
	if c := conflicts[1].(map[string]any); c["type"] != "event" || c["title"] != "Dentist" {
		t.Errorf("event conflict (the all-day one never is): %v", c)
	}
	windows := x["open_slot_windows"].([]any)
	if len(windows) != 1 {
		t.Fatalf("open windows during the exam: %v", windows)
	}
	if w := windows[0].(map[string]any); w["begin_at"] != "2026-09-16T04:30:00Z" || w["end_at"] != "2026-09-16T05:30:00Z" || w["chunk_count"] != float64(4) {
		t.Errorf("window: %v", w)
	}

	// October: the other registration, bare; nothing of user02's ever.
	rec, body = request(t, h, http.MethodGet, "/v1/me/exams?from=2026-10-01T00:00:00Z&to=2026-11-01T00:00:00Z", goodToken, "")
	if rec.Code != 200 || len(body["items"].([]any)) != 1 {
		t.Fatalf("october: %d %v", rec.Code, body)
	}
	if x := body["items"].([]any)[0].(map[string]any); x["id"] != float64(20002) || x["location"] != nil || x["campus_id"] != nil ||
		len(x["conflicts"].([]any)) != 0 || len(x["open_slot_windows"].([]any)) != 0 {
		t.Errorf("bare exam: %v", x)
	}
	rec, body = request(t, h, http.MethodGet, "/v1/me/exams?from=2026-09-17T00:00:00Z&to=2026-09-19T00:00:00Z", goodToken, "")
	if rec.Code != 200 || len(body["items"].([]any)) != 0 || body["enabled"] != true {
		t.Errorf("a range with only user02's exam: %d %v", rec.Code, body)
	}
	// An exam overlapping the range's edge is in it, with its overlaps.
	rec, body = request(t, h, http.MethodGet, "/v1/me/exams?from=2026-09-16T07:00:00Z&to=2026-09-17T00:00:00Z", goodToken, "")
	if rec.Code != 200 || len(body["items"].([]any)) != 1 || len(body["items"].([]any)[0].(map[string]any)["conflicts"].([]any)) != 2 ||
		len(body["items"].([]any)[0].(map[string]any)["open_slot_windows"].([]any)) != 1 {
		t.Errorf("edge of the range: %d %v", rec.Code, body)
	}

	// Validation and the session.
	for name, path := range map[string]string{
		"no range":  "/v1/me/exams",
		"no to":     "/v1/me/exams?from=2026-09-14T00:00:00Z",
		"reversed":  "/v1/me/exams?from=2026-09-21T00:00:00Z&to=2026-09-14T00:00:00Z",
		"too long":  "/v1/me/exams?from=2026-09-01T00:00:00Z&to=2026-11-15T00:00:00Z",
		"bad value": "/v1/me/exams?from=yesterday&to=2026-09-14T00:00:00Z",
	} {
		if rec, body := request(t, h, http.MethodGet, path, goodToken, ""); rec.Code != 400 || body["code"] != "validation" {
			t.Errorf("%s: %d %v", name, rec.Code, body)
		}
	}
	if rec, _ := request(t, h, http.MethodGet, examWeek, "nope", ""); rec.Code != 401 {
		t.Errorf("no session: %d", rec.Code)
	}

	// Never read yet: as_of null, still enabled, the rows still served.
	exec(`UPDATE sync_states SET exams_synced_at = NULL WHERE user_id = 100001`)
	if rec, body := request(t, h, http.MethodGet, examWeek, goodToken, ""); rec.Code != 200 || body["as_of"] != nil || body["enabled"] != true || len(body["items"].([]any)) != 1 {
		t.Errorf("unread: %d %v", rec.Code, body)
	}
}

// Whether the mirror is on is decided per account: the review account
// always (its exam is seeded, as of now), pilot logins whatever the switch,
// everyone once the switch is on, and nobody else: those get enabled: false
// and nothing, whatever is stored.
func TestListExamsEnabledPerAccount(t *testing.T) {
	// Switch off, user01 a pilot (lower case in the config).
	h, _ := newExamsServer(t, ExamsConfig{Enabled: false, PilotLogins: map[string]bool{"user01": true}})
	if rec, body := request(t, h, http.MethodGet, examWeek, goodToken, ""); rec.Code != 200 || body["enabled"] != true || len(body["items"].([]any)) != 1 || body["as_of"] != "2026-09-15T00:00:00Z" {
		t.Errorf("pilot with the switch off: %d %v", rec.Code, body)
	}
	// The review account, not a pilot: its seed, as of the request.
	rec, body := request(t, h, http.MethodGet, examWeek, demoToken, "")
	if rec.Code != 200 || body["enabled"] != true || body["as_of"] != "2026-09-15T00:00:00Z" || len(body["items"].([]any)) != 1 {
		t.Errorf("demo with the switch off: %d %v", rec.Code, body)
	}
	if x := body["items"].([]any)[0].(map[string]any); x["id"] != float64(-1) || x["name"] != "Exam Rank 02" || x["campus_id"] != float64(-1) {
		t.Errorf("demo exam: %v", x)
	}

	// Switch off, user01 not a pilot: off for them, whatever is stored.
	h, _ = newExamsServer(t, ExamsConfig{Enabled: false, PilotLogins: map[string]bool{"someone-else": true}})
	if rec, body := request(t, h, http.MethodGet, examWeek, goodToken, ""); rec.Code != 200 || body["enabled"] != false || body["as_of"] != nil || len(body["items"].([]any)) != 0 {
		t.Errorf("not a pilot with the switch off: %d %v", rec.Code, body)
	}
	if rec, body := request(t, h, http.MethodGet, examWeek, demoToken, ""); rec.Code != 200 || body["enabled"] != true || len(body["items"].([]any)) != 1 {
		t.Errorf("demo is on regardless: %d %v", rec.Code, body)
	}

	// Switch on: everyone.
	h, _ = newExamsServer(t, ExamsConfig{Enabled: true})
	if rec, body := request(t, h, http.MethodGet, examWeek, goodToken, ""); rec.Code != 200 || body["enabled"] != true || len(body["items"].([]any)) != 1 {
		t.Errorf("switch on: %d %v", rec.Code, body)
	}
}
