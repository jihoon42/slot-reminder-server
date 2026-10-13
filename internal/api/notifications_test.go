package api

import (
	"context"
	"net/http"
	"net/url"
	"testing"
	"time"

	"github.com/jihoon42/slot-reminder-server/internal/store"
	"github.com/jihoon42/slot-reminder-server/internal/testdb"
)

// testNow pins the API clock: the feed's ±30/90-day window then covers the
// September 2026 rows the tests seed.
var testNow = time.Date(2026, 9, 15, 0, 0, 0, 0, time.UTC)

// newDBServer is the test server with a real database behind the devices,
// settings and history handlers; the session still comes from fakeAuth
// (user 100001).
func newDBServer(t *testing.T) (http.Handler, *store.Pool) {
	t.Helper()
	return newDBServerWith(t, nil)
}

// newDBServerWith is newDBServer with a hand on the Deps before the server
// is built (the logtime settings).
func newDBServerWith(t *testing.T, tweak func(*Deps)) (http.Handler, *store.Pool) {
	t.Helper()
	pool := testdb.New(t)
	ctx := context.Background()
	for _, stmt := range []string{
		`INSERT INTO intra_users (id, login) VALUES (100001, 'user01'), (100002, 'user02')`,
		`INSERT INTO users (id, timezone, locale) VALUES (100001, 'Asia/Seoul', 'ko'), (100002, 'UTC', 'en')`,
		`INSERT INTO notification_settings (user_id) VALUES (100001), (100002)`,
	} {
		if _, err := pool.Exec(ctx, stmt); err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}
	base, _ := url.Parse("https://api.example.com")
	deps := Deps{DB: fakeDB{}, Queries: pool, Tx: pool, Version: "test", Auth: &fakeAuth{}, PublicBaseURL: base,
		Now: func() time.Time { return testNow }}
	if tweak != nil {
		tweak(&deps)
	}
	return New(deps), pool
}

const installA = "11111111-2222-4333-8444-555555555555"

func TestRegisterDeviceIsIdempotentAndValidated(t *testing.T) {
	h, pool := newDBServer(t)
	rec, body := request(t, h, http.MethodPut, "/v1/me/devices/"+installA, goodToken,
		`{"platform":"ios","push_token":"abc123","push_env":"sandbox","push_enabled":true,"app_version":"1.0","timezone":"Asia/Seoul"}`)
	if rec.Code != 200 {
		t.Fatalf("register: %d %s", rec.Code, rec.Body.String())
	}
	if body["install_id"] != installA || body["platform"] != "ios" || body["push_token"] != "abc123" || body["push_env"] != "sandbox" ||
		body["push_enabled"] != true || body["app_version"] != "1.0" || body["invalidated_at"] != nil {
		t.Errorf("device: %v", body)
	}
	id := body["id"].(float64)

	// Same install, new token: same row, token replaced, invalidation cleared.
	if _, err := pool.Exec(context.Background(), `UPDATE devices SET invalidated_at = now()`); err != nil {
		t.Fatal(err)
	}
	rec, body = request(t, h, http.MethodPut, "/v1/me/devices/"+installA, goodToken,
		`{"platform":"ios","push_token":"def456","push_env":"production","push_enabled":false}`)
	if rec.Code != 200 || body["id"].(float64) != id || body["push_token"] != "def456" || body["push_env"] != "production" ||
		body["push_enabled"] != false || body["invalidated_at"] != nil || body["app_version"] != nil {
		t.Errorf("re-register: %d %v", rec.Code, body)
	}

	// Another install claiming the same token takes it over (reinstall).
	installB := "66666666-7777-4888-8999-000000000000"
	rec, _ = request(t, h, http.MethodPut, "/v1/me/devices/"+installB, goodToken,
		`{"platform":"ios","push_token":"def456","push_env":"production","push_enabled":true}`)
	if rec.Code != 200 {
		t.Fatalf("second install with the same token: %d %s", rec.Code, rec.Body.String())
	}
	var tokenA *string
	if err := pool.QueryRow(context.Background(), `SELECT push_token FROM devices WHERE install_id = $1`, installA).Scan(&tokenA); err != nil {
		t.Fatal(err)
	}
	if tokenA != nil {
		t.Errorf("install A kept the token: %q", *tokenA)
	}

	// Validation.
	cases := map[string]string{
		"ios token without env": `{"platform":"ios","push_token":"x","push_enabled":true}`,
		"android with env":      `{"platform":"android","push_token":"x","push_env":"sandbox","push_enabled":true}`,
		"bad env":               `{"platform":"ios","push_token":"x","push_env":"staging","push_enabled":true}`,
		"bad platform":          `{"platform":"web","push_enabled":true}`,
		"bad timezone":          `{"platform":"android","push_enabled":true,"timezone":"Mars/Olympus"}`,
		"no body":               ``,
	}
	for name, b := range cases {
		rec, body := request(t, h, http.MethodPut, "/v1/me/devices/"+installA, goodToken, b)
		if rec.Code != 400 || body["code"] != "validation" {
			t.Errorf("%s: %d %v", name, rec.Code, body)
		}
	}
	rec, _ = request(t, h, http.MethodPut, "/v1/me/devices/not-a-uuid", goodToken, `{"platform":"android","push_enabled":true}`)
	if rec.Code != 400 {
		t.Errorf("bad uuid: %d", rec.Code)
	}
	rec, _ = request(t, h, http.MethodPut, "/v1/me/devices/"+installA, "", `{"platform":"android","push_enabled":true}`)
	if rec.Code != 401 {
		t.Errorf("no session: %d", rec.Code)
	}
}

func TestUnregisterDeviceOnlyTouchesOwnInstall(t *testing.T) {
	h, pool := newDBServer(t)
	request(t, h, http.MethodPut, "/v1/me/devices/"+installA, goodToken, `{"platform":"android","push_token":"t1","push_enabled":true}`)
	other := "99999999-8888-4777-8666-555555555555"
	if _, err := pool.Exec(context.Background(), `INSERT INTO devices (user_id, install_id, platform, push_enabled) VALUES (100002, $1, 'android', true)`, other); err != nil {
		t.Fatal(err)
	}
	rec, _ := request(t, h, http.MethodDelete, "/v1/me/devices/"+other, goodToken, "")
	if rec.Code != 204 {
		t.Errorf("deleting someone else's install: %d", rec.Code)
	}
	var n int
	if err := pool.QueryRow(context.Background(), `SELECT count(*) FROM devices`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 2 {
		t.Errorf("another user's device was deleted: %d rows left", n)
	}
	rec, _ = request(t, h, http.MethodDelete, "/v1/me/devices/"+installA, goodToken, "")
	if rec.Code != 204 {
		t.Errorf("delete own: %d", rec.Code)
	}
	if err := pool.QueryRow(context.Background(), `SELECT count(*) FROM devices WHERE user_id = 100001`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Errorf("own device still there")
	}
	// Deleting again is fine.
	if rec, _ := request(t, h, http.MethodDelete, "/v1/me/devices/"+installA, goodToken, ""); rec.Code != 204 {
		t.Errorf("second delete: %d", rec.Code)
	}
}

func TestNotificationSettingsRoundTrip(t *testing.T) {
	h, _ := newDBServer(t)
	rec, body := request(t, h, http.MethodGet, "/v1/me/settings", goodToken, "")
	if rec.Code != 200 {
		t.Fatalf("get: %d %s", rec.Code, rec.Body.String())
	}
	leads := body["eval_reminder_leads"].([]any)
	if len(leads) != 3 || leads[0].(float64) != 1440 || body["notify_conflict"] != true || body["daily_digest_minute"] != nil || body["quiet_hours"] != nil {
		t.Errorf("defaults: %v", body)
	}

	rec, body = request(t, h, http.MethodPut, "/v1/me/settings", goodToken,
		`{"eval_reminder_leads":[15,60,60,120],"slot_reminder_leads":[],"notify_eval_created":false,"notify_eval_cancelled":true,"notify_conflict":false,
		  "daily_digest_minute":480,"quiet_hours":{"start_minute":1380,"end_minute":480}}`)
	if rec.Code != 200 {
		t.Fatalf("put: %d %s", rec.Code, rec.Body.String())
	}
	leads = body["eval_reminder_leads"].([]any)
	if len(leads) != 3 || leads[0].(float64) != 120 || leads[2].(float64) != 15 { // deduplicated, descending
		t.Errorf("leads: %v", leads)
	}
	if len(body["slot_reminder_leads"].([]any)) != 0 || body["notify_eval_created"] != false || body["daily_digest_minute"].(float64) != 480 {
		t.Errorf("stored: %v", body)
	}
	if q := body["quiet_hours"].(map[string]any); q["start_minute"].(float64) != 1380 || q["end_minute"].(float64) != 480 {
		t.Errorf("quiet hours: %v", q)
	}
	// GET shows the same.
	rec, again := request(t, h, http.MethodGet, "/v1/me/settings", goodToken, "")
	if rec.Code != 200 || again["daily_digest_minute"].(float64) != 480 || again["quiet_hours"] == nil {
		t.Errorf("get after put: %v", again)
	}
	// Turning options off.
	rec, body = request(t, h, http.MethodPut, "/v1/me/settings", goodToken,
		`{"eval_reminder_leads":[15],"slot_reminder_leads":[30],"notify_eval_created":true,"notify_eval_cancelled":true,"notify_conflict":true}`)
	if rec.Code != 200 || body["daily_digest_minute"] != nil || body["quiet_hours"] != nil {
		t.Errorf("clearing: %d %v", rec.Code, body)
	}

	cases := map[string]string{
		"lead too big": `{"eval_reminder_leads":[20000],"slot_reminder_leads":[],"notify_eval_created":true,"notify_eval_cancelled":true,"notify_conflict":true}`,
		"lead zero":    `{"eval_reminder_leads":[0],"slot_reminder_leads":[],"notify_eval_created":true,"notify_eval_cancelled":true,"notify_conflict":true}`,
		"digest range": `{"eval_reminder_leads":[],"slot_reminder_leads":[],"notify_eval_created":true,"notify_eval_cancelled":true,"notify_conflict":true,"daily_digest_minute":1440}`,
		"quiet empty":  `{"eval_reminder_leads":[],"slot_reminder_leads":[],"notify_eval_created":true,"notify_eval_cancelled":true,"notify_conflict":true,"quiet_hours":{"start_minute":60,"end_minute":60}}`,
		"no body":      ``,
	}
	for name, b := range cases {
		rec, body := request(t, h, http.MethodPut, "/v1/me/settings", goodToken, b)
		if rec.Code != 400 {
			t.Errorf("%s: %d %v", name, rec.Code, body)
		}
	}
}

func TestListNotificationsPages(t *testing.T) {
	h, pool := newDBServer(t)
	ctx := context.Background()
	for i := 0; i < 5; i++ {
		if _, err := pool.Exec(ctx,
			`INSERT INTO notifications (user_id, kind, dedupe_key, scheduled_for, title, body, data, status, sent_at, created_at)
			 VALUES (100001, 'eval_reminder', $1, now(), 'title', 'body', '{"evaluation_id": 9}', 'sent', now(), now() - ($2 * interval '1 minute'))`,
			"k"+string(rune('a'+i)), i); err != nil {
			t.Fatal(err)
		}
	}
	// Someone else's row never shows.
	if _, err := pool.Exec(ctx, `INSERT INTO notifications (user_id, kind, dedupe_key, scheduled_for, title, body) VALUES (100002, 'conflict', 'other', now(), 't', 'b')`); err != nil {
		t.Fatal(err)
	}
	rec, body := request(t, h, http.MethodGet, "/v1/me/notifications?limit=2", goodToken, "")
	if rec.Code != 200 {
		t.Fatalf("list: %d %s", rec.Code, rec.Body.String())
	}
	items := body["items"].([]any)
	if len(items) != 2 || body["next_offset"].(float64) != 2 {
		t.Errorf("page 1: %v", body)
	}
	first := items[0].(map[string]any)
	if first["kind"] != "eval_reminder" || first["status"] != "sent" || first["data"].(map[string]any)["evaluation_id"].(float64) != 9 ||
		first["sent_at"] == nil || first["created_at"].(string)[len(first["created_at"].(string))-1] != 'Z' {
		t.Errorf("item: %v", first)
	}
	rec, body = request(t, h, http.MethodGet, "/v1/me/notifications?limit=2&offset=4", goodToken, "")
	if rec.Code != 200 || len(body["items"].([]any)) != 1 || body["next_offset"] != nil {
		t.Errorf("last page: %d %v", rec.Code, body)
	}
	rec, body = request(t, h, http.MethodGet, "/v1/me/notifications", goodToken, "")
	if rec.Code != 200 || len(body["items"].([]any)) != 5 || body["next_offset"] != nil {
		t.Errorf("default page: %d %v", rec.Code, body)
	}
	for _, q := range []string{"limit=0", "limit=101", "offset=-1", "limit=x"} {
		if rec, _ := request(t, h, http.MethodGet, "/v1/me/notifications?"+q, goodToken, ""); rec.Code != 400 {
			t.Errorf("%s: %d", q, rec.Code)
		}
	}
	_ = time.Now
}

func TestWithoutDatabaseTheseAnswer503(t *testing.T) {
	h := newTestServer(t, &fakeAuth{})
	for _, c := range []struct{ method, path string }{
		{http.MethodGet, "/v1/me/settings"},
		{http.MethodGet, "/v1/me/notifications"},
		{http.MethodDelete, "/v1/me/devices/" + installA},
	} {
		if rec, _ := request(t, h, c.method, c.path, goodToken, ""); rec.Code != 503 {
			t.Errorf("%s %s: %d", c.method, c.path, rec.Code)
		}
	}
}
