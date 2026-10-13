package api

import (
	"net/http"
	"testing"
)

// GET /me/logtime serves the month the worker mirrored, cut in the campus
// zone, with the campus baseline; with the mirror off it says so and
// serves nothing; the review account gets its seed as of now.
func TestGetLogtime(t *testing.T) {
	enabled := func(d *Deps) {
		d.Logtime = LogtimeConfig{Enabled: true, Baselines: map[int32][]int{69: {40, 80}}, DefaultBaseline: []int{30}}
	}
	h, pool := newDBServerWith(t, enabled)
	for _, stmt := range []string{
		`INSERT INTO campuses (id, name, time_zone, language) VALUES (69, 'Gyeongsan', 'Asia/Seoul', 'ko'), (7, 'Somewhere', 'Europe/Paris', 'fr')`,
		`UPDATE intra_users SET campus_id = 69 WHERE id = 100001`,
		`INSERT INTO sync_states (user_id, logtime_synced_at) VALUES (100001, '2026-09-15T00:00:00Z')`,
		`INSERT INTO logtime_days (user_id, day, seconds) VALUES
		    (100001, '2026-09-01', 3600), (100001, '2026-09-14', 7200), (100001, '2026-09-15', 1800),
		    (100001, '2026-08-31', 100), (100001, '2026-10-01', 5),
		    (100002, '2026-09-14', 999)`,
	} {
		mustExec(t, pool, stmt)
	}

	// The current month in the campus zone (testNow is 2026-09-15 09:00 KST).
	rec, body := request(t, h, http.MethodGet, "/v1/me/logtime", goodToken, "")
	if rec.Code != 200 {
		t.Fatalf("logtime: %d %s", rec.Code, rec.Body.String())
	}
	if body["month"] != "2026-09" || body["time_zone"] != "Asia/Seoul" || body["enabled"] != true || body["as_of"] != "2026-09-15T00:00:00Z" ||
		body["total_seconds"] != float64(3600+7200+1800) {
		t.Errorf("month: %v", body)
	}
	days := body["days"].([]any)
	if len(days) != 3 {
		t.Fatalf("days: %v", days)
	}
	for i, want := range []struct {
		date    string
		seconds float64
	}{{"2026-09-01", 3600}, {"2026-09-14", 7200}, {"2026-09-15", 1800}} {
		if d := days[i].(map[string]any); d["date"] != want.date || d["seconds"] != want.seconds {
			t.Errorf("day %d: %v, want %+v", i, d, want)
		}
	}
	if hours := body["baseline_hours"].([]any); len(hours) != 2 || hours[0] != float64(40) || hours[1] != float64(80) {
		t.Errorf("baseline: %v", body["baseline_hours"])
	}

	// Another month, by parameter; a month without rows is empty, not 404.
	rec, body = request(t, h, http.MethodGet, "/v1/me/logtime?month=2026-08", goodToken, "")
	if rec.Code != 200 || body["month"] != "2026-08" || body["total_seconds"] != float64(100) || len(body["days"].([]any)) != 1 {
		t.Errorf("august: %d %v", rec.Code, body)
	}
	rec, body = request(t, h, http.MethodGet, "/v1/me/logtime?month=2025-02", goodToken, "")
	if rec.Code != 200 || body["month"] != "2025-02" || body["total_seconds"] != float64(0) || len(body["days"].([]any)) != 0 || body["as_of"] != "2026-09-15T00:00:00Z" {
		t.Errorf("empty month: %d %v", rec.Code, body)
	}
	for _, bad := range []string{"2026-13", "2026-9", "2026", "last", "2026-09-01"} {
		if rec, body := request(t, h, http.MethodGet, "/v1/me/logtime?month="+bad, goodToken, ""); rec.Code != 400 || body["code"] != "validation" {
			t.Errorf("month=%s: %d %v", bad, rec.Code, body)
		}
	}
	if rec, _ := request(t, h, http.MethodGet, "/v1/me/logtime", "nope", ""); rec.Code != 401 {
		t.Errorf("no session: %d", rec.Code)
	}

	// The campus zone decides the days and the month; without a campus the
	// user's own zone does, and the default baseline applies.
	mustExec(t, pool, `UPDATE intra_users SET campus_id = 7 WHERE id = 100001`)
	if rec, body := request(t, h, http.MethodGet, "/v1/me/logtime", goodToken, ""); rec.Code != 200 || body["time_zone"] != "Europe/Paris" || len(body["baseline_hours"].([]any)) != 1 {
		t.Errorf("paris campus: %d %v", rec.Code, body)
	}
	mustExec(t, pool, `UPDATE intra_users SET campus_id = NULL WHERE id = 100001`)
	rec, body = request(t, h, http.MethodGet, "/v1/me/logtime", goodToken, "")
	if rec.Code != 200 || body["time_zone"] != "Asia/Seoul" || body["baseline_hours"].([]any)[0] != float64(30) {
		t.Errorf("no campus: %d %v", rec.Code, body)
	}
	mustExec(t, pool, `UPDATE intra_users SET campus_id = 8 WHERE id = 100001`) // a campus the table does not have
	if rec, body := request(t, h, http.MethodGet, "/v1/me/logtime", goodToken, ""); rec.Code != 200 || body["time_zone"] != "Asia/Seoul" {
		t.Errorf("unknown campus: %d %v", rec.Code, body)
	}

	// Never read yet: as_of null, the month empty.
	mustExec(t, pool, `UPDATE sync_states SET logtime_synced_at = NULL WHERE user_id = 100001`)
	mustExec(t, pool, `DELETE FROM logtime_days WHERE user_id = 100001`)
	rec, body = request(t, h, http.MethodGet, "/v1/me/logtime", goodToken, "")
	if rec.Code != 200 || body["as_of"] != nil || body["enabled"] != true || len(body["days"].([]any)) != 0 || body["total_seconds"] != float64(0) {
		t.Errorf("unread: %d %v", rec.Code, body)
	}

	// The review account: its seed is as of now.
	for _, stmt := range []string{
		`INSERT INTO intra_users (id, login) VALUES (-1, 'demo')`,
		`INSERT INTO users (id, is_demo, timezone) VALUES (-1, true, 'Asia/Seoul')`,
		`INSERT INTO logtime_days (user_id, day, seconds) VALUES (-1, '2026-09-14', 4000)`,
	} {
		mustExec(t, pool, stmt)
	}
	rec, body = request(t, h, http.MethodGet, "/v1/me/logtime", demoToken, "")
	if rec.Code != 200 || body["as_of"] != "2026-09-15T00:00:00Z" || body["total_seconds"] != float64(4000) || body["baseline_hours"].([]any)[0] != float64(30) {
		t.Errorf("demo: %d %v", rec.Code, body)
	}

	// With the mirror off the month is empty and says so, whatever is stored.
	h, pool = newDBServer(t)
	mustExec(t, pool, `INSERT INTO logtime_days (user_id, day, seconds) VALUES (100001, '2026-09-14', 7200)`)
	rec, body = request(t, h, http.MethodGet, "/v1/me/logtime?month=2026-09", goodToken, "")
	if rec.Code != 200 || body["enabled"] != false || body["as_of"] != nil || len(body["days"].([]any)) != 0 || body["total_seconds"] != float64(0) ||
		body["month"] != "2026-09" || body["time_zone"] != "Asia/Seoul" || len(body["baseline_hours"].([]any)) != 0 {
		t.Errorf("disabled: %d %v", rec.Code, body)
	}
}
