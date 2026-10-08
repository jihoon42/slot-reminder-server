package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// fakeIntra is just enough of api.intra.42.fr to drive the live code path:
// token exchange, refresh, /v2/me, paginated /v2/me/slots and scale_teams.
func fakeIntra(t *testing.T) *httptest.Server {
	t.Helper()
	tokens := map[string]bool{} // access token -> valid
	mux := http.NewServeMux()
	mux.HandleFunc("/oauth/token", func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil {
			http.Error(w, err.Error(), 400)
			return
		}
		switch r.Form.Get("grant_type") {
		case "authorization_code":
			if r.Form.Get("code") != "CODE123" || r.Form.Get("client_secret") != "sec" {
				http.Error(w, `{"error":"invalid_grant"}`, 401)
				return
			}
			tokens["AT1"] = true
			json.NewEncoder(w).Encode(map[string]any{"access_token": "AT1", "token_type": "bearer", "expires_in": 7200,
				"refresh_token": "RT1", "scope": "public", "created_at": time.Now().Unix()})
		case "refresh_token":
			if r.Form.Get("refresh_token") != "RT1" {
				http.Error(w, `{"error":"invalid_grant"}`, 401)
				return
			}
			tokens["AT1"] = false // old token revoked on refresh
			tokens["AT2"] = true
			json.NewEncoder(w).Encode(map[string]any{"access_token": "AT2", "token_type": "bearer", "expires_in": 7200,
				"refresh_token": "RT2", "scope": "public", "created_at": time.Now().Unix()})
		default:
			http.Error(w, "bad grant", 400)
		}
	})
	auth := func(next func(w http.ResponseWriter, r *http.Request)) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			tok := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
			if !tokens[tok] {
				http.Error(w, `{"error":"unauthorized"}`, 401)
				return
			}
			w.Header().Set("X-Hourly-RateLimit-Remaining", "1190")
			next(w, r)
		}
	}
	mux.HandleFunc("/oauth/token/info", auth(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"resource_owner_id":100001,"scopes":["public"],"expires_in_seconds":7000}`)
	}))
	mux.HandleFunc("/v2/me", auth(func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]any{"id": 100001, "login": "jihoon", "displayname": "JiHoon",
			"image": map[string]any{"link": "x"}, "campus": []any{map[string]any{"id": 69, "name": "Gyeongsan", "time_zone": "Asia/Seoul"}},
			"projects_users": []any{map[string]any{"project": map[string]any{"id": 1334, "name": "cub3d", "slug": "cub3d"}}}})
	}))
	// 150 free 15-minute chunks starting tomorrow => two pages at page[size]=100
	mux.HandleFunc("/v2/me/slots", auth(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if q.Get("page[size]") != "100" {
			http.Error(w, "expected page[size]=100, got "+q.Get("page[size]"), 400)
			return
		}
		page := 1
		fmt.Sscanf(q.Get("page[number]"), "%d", &page)
		start := time.Now().UTC().Add(24 * time.Hour).Truncate(time.Hour)
		var items []any
		for i := (page - 1) * 100; i < page*100 && i < 150; i++ {
			b := start.Add(time.Duration(i) * 15 * time.Minute)
			items = append(items, map[string]any{"id": 7000 + i, "begin_at": b.Format(time.RFC3339Nano),
				"end_at": b.Add(15 * time.Minute).Format(time.RFC3339Nano), "scale_team": nil, "user": map[string]any{"id": 100001, "login": "jihoon"}})
		}
		if items == nil {
			items = []any{}
		}
		w.Header().Set("X-Total", "150")
		json.NewEncoder(w).Encode(items)
	}))
	empty := auth(func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, "[]") })
	mux.HandleFunc("/v2/me/scale_teams", empty)
	mux.HandleFunc("/v2/me/scale_teams/as_corrector", empty)
	mux.HandleFunc("/v2/me/scale_teams/as_corrected", empty)
	mux.HandleFunc("/v2/users/100001/scale_teams", empty)
	mux.HandleFunc("/v2/users/100001/scale_teams/as_corrector", empty)
	mux.HandleFunc("/v2/users/100001/scale_teams/as_corrected", empty)
	// exploration (items 12–14): no upcoming evaluation, so no /v2/scales call;
	// one project list, one subscribed event, no exams.
	mux.HandleFunc("/v2/projects/1334/scales", auth(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `[{"id":21000,"name":"scale 6.3"}]`)
	}))
	event := `{"id":30001,"name":"Campus pizza night","kind":"association","begin_at":"2026-10-10T09:00:00.000Z","end_at":"2026-10-10T11:00:00.000Z"}`
	mux.HandleFunc("/v2/users/100001/events", auth(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("range[begin_at]") == "" {
			http.Error(w, "expected range[begin_at]", 400)
			return
		}
		fmt.Fprint(w, "["+event+"]")
	}))
	mux.HandleFunc("/v2/events/30001", auth(func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, event) }))
	mux.HandleFunc("/v2/users/100001/exams", empty)
	mux.HandleFunc("/v2/exams", auth(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("filter[campus_id]") != "69" {
			http.Error(w, "expected filter[campus_id]=69", 400)
			return
		}
		fmt.Fprint(w, "[]")
	}))
	return httptest.NewServer(mux)
}

func TestLiveFlowAgainstFakeIntra(t *testing.T) {
	srv := fakeIntra(t)
	defer srv.Close()
	old := intraBase
	intraBase = srv.URL
	defer func() { intraBase = old }()

	out := t.TempDir()
	o := options{clientID: "cid", clientSecret: "sec", redirect: "http://127.0.0.1:18484/callback", out: out, days: 30,
		open: func(authURL string) error {
			u, err := url.Parse(authURL)
			if err != nil {
				return err
			}
			if !strings.HasPrefix(authURL, srv.URL+"/oauth/authorize?") {
				return fmt.Errorf("unexpected authorize url %s", authURL)
			}
			// Play the browser: the intra would redirect here after login.
			cb := "http://127.0.0.1:18484/callback?" + url.Values{"code": {"CODE123"}, "state": {u.Query().Get("state")}}.Encode()
			go func() {
				time.Sleep(50 * time.Millisecond)
				resp, err := http.Get(cb)
				if err == nil {
					resp.Body.Close()
				}
			}()
			return nil
		}}
	if err := run(o); err != nil {
		t.Fatalf("run: %v", err)
	}
	capt, err := loadCapture(out)
	if err != nil {
		t.Fatal(err)
	}
	slots, ok := capt.array("slots_plain")
	if !ok || len(slots) != 150 {
		t.Fatalf("expected 150 merged slot chunks over two pages, got %d (ok=%v)", len(slots), ok)
	}
	if capt.Responses["slots_plain"].Pages != 2 {
		t.Errorf("expected 2 pages, got %d", capt.Responses["slots_plain"].Pages)
	}
	if capt.Refresh == nil || !capt.Refresh.Attempted || capt.Refresh.NewTokenStatus != 200 || capt.Refresh.OldTokenStatus != 401 {
		t.Errorf("refresh summary wrong: %+v", capt.Refresh)
	}
	if !capt.Token.HasRefreshToken || capt.Token.ExpiresIn != 7200 {
		t.Errorf("token summary wrong: %+v", capt.Token)
	}
	rep, err := os.ReadFile(filepath.Join(out, "report.md"))
	if err != nil {
		t.Fatal(err)
	}
	for _, needle := range []string{"| 1 | OK |", "| 6 | OK |", "| 7 | OK |", "| 8 | OK |", "청크 길이 15분: 150개",
		"| 12 | UNKNOWN |", "| 13 | OK |", "| 14 | OK |", "scale 총 1개 수집", "이름: Campus pizza night", "/v2/events/30001: 200",
		"/v2/me/events?range[begin_at]=-7d,+60d: status 404"} {
		if !strings.Contains(string(rep), needle) {
			t.Errorf("report missing %q", needle)
		}
	}
	for _, name := range []string{"slots_plain", "project_scales_1334", "users_events", "event_30001", "users_exams", "campus_exams"} {
		if _, err := os.Stat(filepath.Join(out, "raw", name+".json")); err != nil {
			t.Errorf("raw file missing: %v", err)
		}
	}
}
