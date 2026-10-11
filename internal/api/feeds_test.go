package api

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"
)

// icsLines returns the unfolded content lines of a feed body.
func icsLines(body string) []string {
	return strings.Split(strings.TrimSuffix(strings.ReplaceAll(body, "\r\n ", ""), "\r\n"), "\r\n")
}

func hasLine(lines []string, want string) bool {
	for _, l := range lines {
		if l == want {
			return true
		}
	}
	return false
}

func hasPrefix(lines []string, prefix string) bool {
	for _, l := range lines {
		if strings.HasPrefix(l, prefix) {
			return true
		}
	}
	return false
}

func TestFeedLifecycle(t *testing.T) {
	h, pool := newDBServer(t)
	seedAgenda(t, h, pool)

	// Create with the defaults: evaluations and slots only.
	rec, body := request(t, h, http.MethodPost, "/v1/me/feeds", goodToken, `{}`)
	if rec.Code != 201 {
		t.Fatalf("create: %d %s", rec.Code, rec.Body.String())
	}
	feed := body["feed"].(map[string]any)
	if feed["include_evaluations"] != true || feed["include_slots"] != true || feed["include_timetable"] != false || feed["include_personal"] != false ||
		feed["last_fetched_at"] != nil || feed["created_at"] == nil {
		t.Errorf("feed: %v", feed)
	}
	feedURL := body["url"].(string)
	const prefix = "https://api.example.com/v1/feeds/"
	if !strings.HasPrefix(feedURL, prefix) || !strings.HasSuffix(feedURL, ".ics") {
		t.Fatalf("url: %s", feedURL)
	}
	token := strings.TrimSuffix(strings.TrimPrefix(feedURL, prefix), ".ics")
	if len(token) != 43 {
		t.Errorf("token length %d: %q", len(token), token)
	}
	path := strings.TrimPrefix(feedURL, "https://api.example.com")

	// The list never shows the URL again.
	rec, list := requestList(t, h, http.MethodGet, "/v1/me/feeds", goodToken, "")
	if rec.Code != 200 || len(list) != 1 || list[0]["url"] != nil || list[0]["id"] != feed["id"] {
		t.Errorf("list: %d %v", rec.Code, list)
	}

	// Fetching needs no session; the calendar covers the seeded week.
	rec, _ = request(t, h, http.MethodGet, path, "", "")
	if rec.Code != 200 {
		t.Fatalf("fetch: %d %s", rec.Code, rec.Body.String())
	}
	if ct := rec.Header().Get("Content-Type"); ct != "text/calendar; charset=utf-8" {
		t.Errorf("content type %q", ct)
	}
	if cc := rec.Header().Get("Cache-Control"); cc != "private, max-age=300" {
		t.Errorf("cache control %q", cc)
	}
	if cl := rec.Header().Get("Content-Length"); cl != fmt.Sprint(rec.Body.Len()) {
		t.Errorf("content length %q for %d bytes", cl, rec.Body.Len())
	}
	lines := icsLines(rec.Body.String())
	for _, want := range []string{
		"BEGIN:VCALENDAR", "X-WR-CALNAME:Telecadeta", "X-WR-TIMEZONE:Asia/Seoul", "DTSTAMP:20260915T000000Z",
		"UID:eval-9000001@api.example.com", "SUMMARY:Philosophers · 피평가", "DESCRIPTION:평가자: user02\\n팀: user01's group", "STATUS:CONFIRMED",
		"UID:eval-9000002@api.example.com", "SUMMARY:[취소됨] Philosophers · 피평가", "STATUS:CANCELLED",
		"UID:slot-100001-1789632000@api.example.com", "SUMMARY:열린 슬롯 (2시간)", "TRANSP:TRANSPARENT",
		"END:VCALENDAR",
	} {
		if !hasLine(lines, want) {
			t.Errorf("missing %q", want)
		}
	}
	// Timetable and personal events are off by default, and so are the
	// conflict lines that would mention them.
	if hasPrefix(lines, "UID:class-") || hasPrefix(lines, "UID:event-") || hasPrefix(lines, "DESCRIPTION:겹침") {
		t.Errorf("default feed leaks classes or events:\n%s", strings.Join(lines, "\n"))
	}

	// last_fetched_at is set by the fetch and not moved again within five minutes.
	_, list = requestList(t, h, http.MethodGet, "/v1/me/feeds", goodToken, "")
	first, _ := list[0]["last_fetched_at"].(string)
	if first == "" {
		t.Fatalf("last_fetched_at not set: %v", list)
	}
	if rec, _ = request(t, h, http.MethodGet, path, "", ""); rec.Code != 200 {
		t.Fatalf("second fetch: %d", rec.Code)
	}
	_, list = requestList(t, h, http.MethodGet, "/v1/me/feeds", goodToken, "")
	if list[0]["last_fetched_at"] != first {
		t.Errorf("last_fetched_at moved within five minutes: %v → %v", first, list[0]["last_fetched_at"])
	}

	// Everything on: classes, events and the conflict lines appear.
	rec, body = request(t, h, http.MethodPost, "/v1/me/feeds", goodToken, `{"include_timetable":true,"include_personal":true}`)
	if rec.Code != 201 {
		t.Fatalf("create full: %d %s", rec.Code, rec.Body.String())
	}
	fullPath := strings.TrimPrefix(body["url"].(string), "https://api.example.com")
	rec, _ = request(t, h, http.MethodGet, fullPath, "", "")
	lines = icsLines(rec.Body.String())
	for _, want := range []string{"UID:class-", "SUMMARY:운영체제", "UID:event-", "SUMMARY:치과", "DESCRIPTION:평가자: user02\\n팀: user01's group\\n겹침: 운영체제",
		"DESCRIPTION:겹침: 치과"} {
		if !hasPrefix(lines, want) {
			t.Errorf("full feed: missing %q", want)
		}
	}
	rec, body = request(t, h, http.MethodPost, "/v1/me/feeds", goodToken, `{"include_evaluations":false,"include_slots":false}`)
	if rec.Code != 201 {
		t.Fatalf("create empty: %d %s", rec.Code, rec.Body.String())
	}
	rec, _ = request(t, h, http.MethodGet, strings.TrimPrefix(body["url"].(string), "https://api.example.com"), "", "")
	if rec.Code != 200 || strings.Contains(rec.Body.String(), "BEGIN:VEVENT") {
		t.Errorf("feed with nothing selected should be an empty calendar: %d %s", rec.Code, rec.Body.String())
	}

	// Revoke: gone from the list, the URL is dead, revoking again is 404.
	revoke := fmt.Sprintf("/v1/me/feeds/%v", int64(feed["id"].(float64)))
	if rec, _ = request(t, h, http.MethodDelete, revoke, goodToken, ""); rec.Code != 204 {
		t.Errorf("revoke: %d", rec.Code)
	}
	rec, body = request(t, h, http.MethodGet, path, "", "")
	if rec.Code != 404 || body["code"] != "not_found" {
		t.Errorf("fetch after revoke: %d %v", rec.Code, body)
	}
	_, list = requestList(t, h, http.MethodGet, "/v1/me/feeds", goodToken, "")
	if len(list) != 2 {
		t.Errorf("list after revoke: %v", list)
	}
	if rec, _ = request(t, h, http.MethodDelete, revoke, goodToken, ""); rec.Code != 404 {
		t.Errorf("revoke twice: %d", rec.Code)
	}
	// Someone else's feed cannot be revoked.
	mustExec(t, pool, `INSERT INTO calendar_feeds (user_id, token_hash) VALUES (100002, '\x00')`)
	var otherID int64
	if err := pool.QueryRow(context.Background(), `SELECT id FROM calendar_feeds WHERE user_id = 100002`).Scan(&otherID); err != nil {
		t.Fatal(err)
	}
	if rec, _ = request(t, h, http.MethodDelete, fmt.Sprintf("/v1/me/feeds/%d", otherID), goodToken, ""); rec.Code != 404 {
		t.Errorf("revoke another user's feed: %d", rec.Code)
	}
	var revoked *string
	if err := pool.QueryRow(context.Background(), `SELECT revoked_at::text FROM calendar_feeds WHERE id = $1`, otherID).Scan(&revoked); err != nil || revoked != nil {
		t.Errorf("another user's feed touched: %v %v", revoked, err)
	}

	// Wrong tokens are all "not found".
	for _, p := range []string{"/v1/feeds/nope.ics", "/v1/feeds/" + strings.Repeat("a", 200) + ".ics", "/v1/feeds/" + token + "x.ics", "/v1/feeds/a.b.ics"} {
		if rec, _ = request(t, h, http.MethodGet, p, "", ""); rec.Code != 404 {
			t.Errorf("%s: %d", p, rec.Code)
		}
	}
	// No session: 401 for the management endpoints.
	if rec, _ = request(t, h, http.MethodPost, "/v1/me/feeds", "", `{}`); rec.Code != 401 {
		t.Errorf("create without session: %d", rec.Code)
	}
}

func TestFeedLimitAndOffline(t *testing.T) {
	h, pool := newDBServer(t)
	for i := 0; i < maxActiveFeeds; i++ {
		if rec, _ := request(t, h, http.MethodPost, "/v1/me/feeds", goodToken, `{}`); rec.Code != 201 {
			t.Fatalf("feed %d: %d %s", i, rec.Code, rec.Body.String())
		}
	}
	rec, body := request(t, h, http.MethodPost, "/v1/me/feeds", goodToken, `{}`)
	if rec.Code != 400 || body["code"] != "validation" {
		t.Errorf("over the limit: %d %v", rec.Code, body)
	}
	// Revoking one makes room again.
	_, list := requestList(t, h, http.MethodGet, "/v1/me/feeds", goodToken, "")
	if rec, _ := request(t, h, http.MethodDelete, fmt.Sprintf("/v1/me/feeds/%v", int64(list[0]["id"].(float64))), goodToken, ""); rec.Code != 204 {
		t.Fatalf("revoke: %d", rec.Code)
	}
	if rec, _ := request(t, h, http.MethodPost, "/v1/me/feeds", goodToken, `{}`); rec.Code != 201 {
		t.Errorf("after revoke: %d", rec.Code)
	}

	// Without PUBLIC_BASE_URL there is no URL to hand out.
	offline := New(Deps{DB: fakeDB{}, Queries: pool, Tx: pool, Version: "test", Auth: &fakeAuth{}})
	rec, body = request(t, offline, http.MethodPost, "/v1/me/feeds", goodToken, `{}`)
	if rec.Code != 503 || body["code"] != "internal" {
		t.Errorf("no base url: %d %v", rec.Code, body)
	}
	// ...but existing feeds are still served (UIDs fall back to a fixed host).
	_, list = requestList(t, h, http.MethodGet, "/v1/me/feeds", goodToken, "")
	if len(list) != maxActiveFeeds {
		t.Fatalf("expected %d feeds, got %d", maxActiveFeeds, len(list))
	}
	if rec, _ := request(t, offline, http.MethodGet, "/v1/me/feeds", goodToken, ""); rec.Code != 200 {
		t.Errorf("list offline: %d", rec.Code)
	}
}
