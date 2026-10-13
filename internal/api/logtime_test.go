package api

import (
	"net/http"
	"testing"
)

func newLogtimeServer(t *testing.T, cfg LogtimeConfig) (http.Handler, func(stmt string)) {
	t.Helper()
	h, pool := newDBServerWith(t, func(d *Deps) { d.Logtime = cfg })
	exec := func(stmt string) { mustExec(t, pool, stmt) }
	for _, stmt := range []string{
		`INSERT INTO campuses (id, name, time_zone, language) VALUES (69, 'Gyeongsan', 'Asia/Seoul', 'ko'), (7, 'Somewhere', 'Europe/Paris', 'fr'), (-1, 'Demo campus', 'Asia/Seoul', 'en')`,
		`UPDATE intra_users SET campus_id = 69 WHERE id = 100001`,
		`INSERT INTO sync_states (user_id, logtime_synced_at) VALUES (100001, '2026-09-15T00:00:00Z')`,
		`INSERT INTO logtime_days (user_id, day, seconds) VALUES
		    (100001, '2026-09-01', 3600), (100001, '2026-09-14', 7200), (100001, '2026-09-15', 1800),
		    (100001, '2026-08-31', 100), (100001, '2026-10-01', 5),
		    (100002, '2026-09-14', 999)`,
		`INSERT INTO intra_users (id, login, campus_id) VALUES (-1, 'demo', -1)`,
		`INSERT INTO users (id, is_demo, timezone) VALUES (-1, true, 'Asia/Seoul')`,
		`INSERT INTO logtime_days (user_id, day, seconds) VALUES (-1, '2026-09-14', 4000)`,
	} {
		exec(stmt)
	}
	return h, exec
}

// GET /me/logtime serves the month the worker mirrored, cut in the campus
// zone, with the campus's marks; a month without rows is empty, not 404.
func TestGetLogtimeMonth(t *testing.T) {
	h, exec := newLogtimeServer(t, LogtimeConfig{Enabled: true, Baselines: map[int32][]int{69: {40, 80}, -1: {40, 80}}})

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
	// user's own zone does.
	exec(`UPDATE intra_users SET campus_id = 7 WHERE id = 100001`)
	if rec, body := request(t, h, http.MethodGet, "/v1/me/logtime", goodToken, ""); rec.Code != 200 || body["time_zone"] != "Europe/Paris" {
		t.Errorf("paris campus: %d %v", rec.Code, body)
	}
	exec(`UPDATE intra_users SET campus_id = NULL WHERE id = 100001`)
	if rec, body := request(t, h, http.MethodGet, "/v1/me/logtime", goodToken, ""); rec.Code != 200 || body["time_zone"] != "Asia/Seoul" {
		t.Errorf("no campus: %d %v", rec.Code, body)
	}
	exec(`UPDATE intra_users SET campus_id = 8 WHERE id = 100001`) // a campus the table does not have
	if rec, body := request(t, h, http.MethodGet, "/v1/me/logtime", goodToken, ""); rec.Code != 200 || body["time_zone"] != "Asia/Seoul" {
		t.Errorf("unknown campus: %d %v", rec.Code, body)
	}

	// Never read yet: as_of null, the month empty, still enabled.
	exec(`UPDATE sync_states SET logtime_synced_at = NULL WHERE user_id = 100001`)
	exec(`DELETE FROM logtime_days WHERE user_id = 100001`)
	rec, body = request(t, h, http.MethodGet, "/v1/me/logtime", goodToken, "")
	if rec.Code != 200 || body["as_of"] != nil || body["enabled"] != true || len(body["days"].([]any)) != 0 || body["total_seconds"] != float64(0) {
		t.Errorf("unread: %d %v", rec.Code, body)
	}
}

// The marks are one campus's monthly rules: a campus without an entry gets
// none, whether it is known, unknown or missing; there is no default.
func TestGetLogtimeBaselineIsPerCampusOnly(t *testing.T) {
	h, exec := newLogtimeServer(t, LogtimeConfig{Enabled: true, Baselines: map[int32][]int{69: {40, 80}}})
	for _, c := range []struct {
		name  string
		stmt  string
		marks int
	}{
		{"listed campus", `UPDATE intra_users SET campus_id = 69 WHERE id = 100001`, 2},
		{"known campus without marks", `UPDATE intra_users SET campus_id = 7 WHERE id = 100001`, 0},
		{"campus the table does not have", `UPDATE intra_users SET campus_id = 8 WHERE id = 100001`, 0},
		{"no campus", `UPDATE intra_users SET campus_id = NULL WHERE id = 100001`, 0},
	} {
		exec(c.stmt)
		rec, body := request(t, h, http.MethodGet, "/v1/me/logtime", goodToken, "")
		if rec.Code != 200 || len(body["baseline_hours"].([]any)) != c.marks {
			t.Errorf("%s: %d %v", c.name, rec.Code, body["baseline_hours"])
		}
	}
	// The review account's synthetic campus is not listed here either.
	if rec, body := request(t, h, http.MethodGet, "/v1/me/logtime", demoToken, ""); rec.Code != 200 || len(body["baseline_hours"].([]any)) != 0 {
		t.Errorf("demo without marks: %d %v", rec.Code, body["baseline_hours"])
	}
}

// Whether the mirror is on is decided per account: the review account
// always (its month is seeded), pilot logins whatever the switch, everyone
// once the switch is on, and nobody else: those get enabled: false and an
// empty month, whatever is stored.
func TestGetLogtimeEnabledPerAccount(t *testing.T) {
	// Switch off, user01 a pilot (the config is lower case; the login's
	// case does not matter).
	h, _ := newLogtimeServer(t, LogtimeConfig{Enabled: false, PilotLogins: map[string]bool{"user01": true}, Baselines: map[int32][]int{-1: {40, 80}}})
	rec, body := request(t, h, http.MethodGet, "/v1/me/logtime", goodToken, "")
	if rec.Code != 200 || body["enabled"] != true || body["total_seconds"] != float64(3600+7200+1800) || body["as_of"] != "2026-09-15T00:00:00Z" {
		t.Errorf("pilot with the switch off: %d %v", rec.Code, body)
	}
	// The review account, with the switch off and not a pilot: its seed, as
	// of now, with the marks of its synthetic campus.
	rec, body = request(t, h, http.MethodGet, "/v1/me/logtime", demoToken, "")
	if rec.Code != 200 || body["enabled"] != true || body["as_of"] != "2026-09-15T00:00:00Z" || body["total_seconds"] != float64(4000) ||
		body["time_zone"] != "Asia/Seoul" || len(body["baseline_hours"].([]any)) != 2 {
		t.Errorf("demo with the switch off: %d %v", rec.Code, body)
	}

	// Switch off, user01 not a pilot: off for them, whatever is stored.
	h, _ = newLogtimeServer(t, LogtimeConfig{Enabled: false, PilotLogins: map[string]bool{"someone-else": true}, Baselines: map[int32][]int{69: {40, 80}}})
	rec, body = request(t, h, http.MethodGet, "/v1/me/logtime?month=2026-09", goodToken, "")
	if rec.Code != 200 || body["enabled"] != false || body["as_of"] != nil || len(body["days"].([]any)) != 0 || body["total_seconds"] != float64(0) ||
		body["month"] != "2026-09" || body["time_zone"] != "Asia/Seoul" || len(body["baseline_hours"].([]any)) != 2 {
		t.Errorf("not a pilot with the switch off: %d %v", rec.Code, body)
	}
	if rec, body := request(t, h, http.MethodGet, "/v1/me/logtime", demoToken, ""); rec.Code != 200 || body["enabled"] != true || body["total_seconds"] != float64(4000) {
		t.Errorf("demo is on regardless: %d %v", rec.Code, body)
	}

	// Switch on: everyone.
	h, _ = newLogtimeServer(t, LogtimeConfig{Enabled: true})
	if rec, body := request(t, h, http.MethodGet, "/v1/me/logtime", goodToken, ""); rec.Code != 200 || body["enabled"] != true || body["total_seconds"] != float64(3600+7200+1800) {
		t.Errorf("switch on: %d %v", rec.Code, body)
	}
}
