package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeState is the mutable part of the fake intra: the slots the probe
// creates and deletes, how the write endpoints should behave, and a count of
// the writes received (a run without -write must leave it at zero).
type fakeState struct {
	mu                sync.Mutex
	extra             []map[string]any // chunks created through POST /v2/slots (or pre-seeded by a test)
	nextID            int64
	writes            int
	refuseDelete      bool // DELETE answers 403
	rejectWithoutUser bool // POST without slot[user_id] answers 422
}

func (st *fakeState) writeCount() int {
	st.mu.Lock()
	defer st.mu.Unlock()
	return st.writes
}

func (st *fakeState) extraIDs() []int64 {
	st.mu.Lock()
	defer st.mu.Unlock()
	var ids []int64
	for _, ch := range st.extra {
		ids = append(ids, ch["id"].(int64))
	}
	return ids
}

// fakeIntra is just enough of api.intra.42.fr to drive the live code path:
// token exchange, refresh, /v2/me, paginated /v2/me/slots and scale_teams,
// the exploration endpoints, the logtime endpoints and the slot writes.
func fakeIntra(t *testing.T) (*httptest.Server, *fakeState) {
	t.Helper()
	st := &fakeState{nextID: 9001}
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
	// 150 free 15-minute chunks starting tomorrow (two pages at page[size]=100), plus whatever was created
	mux.HandleFunc("/v2/me/slots", auth(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if q.Get("page[size]") != "100" {
			http.Error(w, "expected page[size]=100, got "+q.Get("page[size]"), 400)
			return
		}
		page := 1
		fmt.Sscanf(q.Get("page[number]"), "%d", &page)
		start := time.Now().UTC().Add(24 * time.Hour).Truncate(time.Hour)
		var all []map[string]any
		for i := 0; i < 150; i++ {
			b := start.Add(time.Duration(i) * 15 * time.Minute)
			all = append(all, map[string]any{"id": int64(7000 + i), "begin_at": b.Format(time.RFC3339Nano),
				"end_at": b.Add(15 * time.Minute).Format(time.RFC3339Nano), "scale_team": nil, "user": map[string]any{"id": 100001, "login": "jihoon"}})
		}
		st.mu.Lock()
		all = append(all, st.extra...)
		st.mu.Unlock()
		sort.SliceStable(all, func(i, j int) bool { return all[i]["begin_at"].(string) < all[j]["begin_at"].(string) })
		items := []any{}
		for i := (page - 1) * 100; i < page*100 && i < len(all); i++ {
			items = append(items, all[i])
		}
		w.Header().Set("X-Total", fmt.Sprint(len(all)))
		json.NewEncoder(w).Encode(items)
	}))
	mux.HandleFunc("POST /v2/slots", auth(func(w http.ResponseWriter, r *http.Request) {
		st.mu.Lock()
		defer st.mu.Unlock()
		st.writes++
		if err := r.ParseForm(); err != nil {
			http.Error(w, err.Error(), 400)
			return
		}
		if st.rejectWithoutUser && r.Form.Get("slot[user_id]") == "" {
			http.Error(w, `{"error":"user must exist"}`, 422)
			return
		}
		b, err1 := time.Parse(time.RFC3339, r.Form.Get("slot[begin_at]"))
		e, err2 := time.Parse(time.RFC3339, r.Form.Get("slot[end_at]"))
		if err1 != nil || err2 != nil || !e.After(b) {
			http.Error(w, `{"error":"begin_at/end_at"}`, 422)
			return
		}
		created := []any{}
		for cur := b; cur.Before(e); cur = cur.Add(15 * time.Minute) {
			ch := map[string]any{"id": st.nextID, "begin_at": cur.Format(time.RFC3339Nano), "end_at": cur.Add(15 * time.Minute).Format(time.RFC3339Nano),
				"scale_team": nil, "user": map[string]any{"id": 100001, "login": "jihoon"}}
			st.nextID++
			st.extra = append(st.extra, ch)
			created = append(created, ch)
		}
		w.WriteHeader(201)
		json.NewEncoder(w).Encode(created)
	}))
	mux.HandleFunc("DELETE /v2/slots/{id}", auth(func(w http.ResponseWriter, r *http.Request) {
		st.mu.Lock()
		defer st.mu.Unlock()
		st.writes++
		if st.refuseDelete {
			http.Error(w, `{"error":"Access Denied"}`, 403)
			return
		}
		id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
		for i, ch := range st.extra {
			if ch["id"].(int64) == id {
				st.extra = append(st.extra[:i], st.extra[i+1:]...)
				w.WriteHeader(204)
				return
			}
		}
		http.Error(w, `{"error":"not found"}`, 404)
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
	// logtime (item 16): one closed session yesterday 07:00–10:00 KST (it
	// crosses UTC midnight) and one open since an hour ago (never before
	// today's KST midnight). Stats are keyed by KST day and count the open one.
	sessions := func() (closed, open session) {
		nowKST := time.Now().In(seoul)
		y := nowKST.AddDate(0, 0, -1)
		closed = session{begin: time.Date(y.Year(), y.Month(), y.Day(), 7, 0, 0, 0, seoul), end: time.Date(y.Year(), y.Month(), y.Day(), 10, 0, 0, 0, seoul)}
		midnight := time.Date(nowKST.Year(), nowKST.Month(), nowKST.Day(), 0, 0, 0, 0, seoul)
		begin := nowKST.Add(-time.Hour)
		if begin.Before(midnight) {
			begin = midnight
		}
		return closed, session{begin: begin, open: true}
	}
	mux.HandleFunc("/v2/users/100001/locations_stats", auth(func(w http.ResponseWriter, r *http.Request) {
		closed, open := sessions()
		hms := func(d time.Duration) string {
			return fmt.Sprintf("%02d:%02d:%02d.000000", int(d.Hours()), int(d.Minutes())%60, int(d.Seconds())%60)
		}
		json.NewEncoder(w).Encode(map[string]any{
			closed.begin.In(seoul).Format("2006-01-02"): hms(closed.end.Sub(closed.begin)),
			open.begin.In(seoul).Format("2006-01-02"):   hms(time.Since(open.begin)),
		})
	}))
	mux.HandleFunc("/v2/users/100001/locations", auth(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("range[begin_at]") == "" {
			http.Error(w, "expected range[begin_at]", 400)
			return
		}
		closed, open := sessions()
		me := map[string]any{"id": 100001, "login": "jihoon"}
		w.Header().Set("X-Total", "2")
		w.Header().Set("X-Per-Page", "100")
		json.NewEncoder(w).Encode([]any{
			map[string]any{"id": 501, "begin_at": open.begin.UTC().Format(time.RFC3339Nano), "end_at": nil, "primary": true, "host": "c1r2s3", "campus_id": 69, "user": me},
			map[string]any{"id": 500, "begin_at": closed.begin.UTC().Format(time.RFC3339Nano), "end_at": closed.end.UTC().Format(time.RFC3339Nano), "primary": true, "host": "c1r2s3", "campus_id": 69, "user": me},
		})
	}))
	return httptest.NewServer(mux), st
}

// runFlow runs the probe against srv, playing the browser for the OAuth
// redirect, and returns the loaded capture, the report and the output directory.
func runFlow(t *testing.T, srv *httptest.Server, o options) (*Capture, string, string, error) {
	t.Helper()
	old, oldSpacing := intraBase, callSpacing
	intraBase, callSpacing = srv.URL, 0
	defer func() { intraBase, callSpacing = old, oldSpacing }()
	out := t.TempDir()
	o.clientID, o.clientSecret, o.redirect, o.out = "cid", "sec", "http://127.0.0.1:18484/callback", out
	if o.days == 0 {
		o.days = 30
	}
	if o.createMinutes == 0 {
		o.createMinutes = 30
	}
	o.open = func(authURL string) error {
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
	}
	err := run(o)
	capt, lerr := loadCapture(out)
	if lerr != nil {
		t.Fatalf("loadCapture: %v (run: %v)", lerr, err)
	}
	rep, rerr := os.ReadFile(filepath.Join(out, "report.md"))
	if rerr != nil {
		t.Fatalf("report: %v (run: %v)", rerr, err)
	}
	return capt, string(rep), out, err
}

func TestLiveFlowAgainstFakeIntra(t *testing.T) {
	srv, st := fakeIntra(t)
	defer srv.Close()
	capt, rep, out, err := runFlow(t, srv, options{})
	if err != nil {
		t.Fatalf("run: %v", err)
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
	for _, needle := range []string{"| 1 | OK |", "| 6 | OK |", "| 7 | OK |", "| 8 | OK |", "청크 길이 15분: 150개",
		"| 12 | UNKNOWN |", "| 13 | OK |", "| 14 | OK |", "scale 총 1개 수집", "이름: Campus pizza night", "/v2/events/30001: 200",
		"/v2/me/events?range[begin_at]=-7d,+60d: status 404",
		"| 15a | UNKNOWN |", "| 15b | UNKNOWN |", "| 16 | OK |",
		"→ 캠퍼스 시간대의 날", "time_zone=UTC 를 줘도 키·값이 같다", "X-Total=2, X-Per-Page=100, 1페이지"} {
		if !strings.Contains(rep, needle) {
			t.Errorf("report missing %q", needle)
		}
	}
	// the fake's open session starts at most an hour ago but never before KST
	// midnight; right after midnight it is too short to tell apart from none.
	if kst := time.Now().In(seoul); (kst.Hour() > 0 || kst.Minute() >= 3) && !strings.Contains(rep, "접속 중 세션 포함") {
		t.Error("report should say the session in progress is counted")
	}
	for _, name := range []string{"slots_plain", "project_scales_1334", "users_events", "event_30001", "users_exams", "campus_exams",
		"locations_stats_default", "locations_stats_month", "locations_stats_utc", "locations_month"} {
		if _, err := os.Stat(filepath.Join(out, "raw", name+".json")); err != nil {
			t.Errorf("raw file missing: %v", err)
		}
	}
	if st.writeCount() != 0 || capt.WriteMode || len(capt.Writes) != 0 {
		t.Errorf("a run without -write must not write: writes=%d mode=%v records=%d", st.writeCount(), capt.WriteMode, len(capt.Writes))
	}
	if _, ok := capt.Responses["slots_before"]; ok {
		t.Error("slots_before should not be fetched without -write")
	}
}

func TestLiveFlowWrites(t *testing.T) {
	srv, st := fakeIntra(t)
	defer srv.Close()
	var prompts []string
	yes := func(p string) bool { prompts = append(prompts, p); return true }
	capt, rep, _, err := runFlow(t, srv, options{write: true, skipRefresh: true, confirm: yes})
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if st.writeCount() != 3 {
		t.Errorf("want 1 POST + 2 DELETE, got %d writes", st.writeCount())
	}
	if ids := st.extraIDs(); len(ids) != 0 {
		t.Errorf("the disposable slot should be gone, still have %v", ids)
	}
	if len(prompts) != 3 || !strings.HasPrefix(prompts[0], "[쓰기] POST /v2/slots  ") || !strings.Contains(prompts[0], "04:00–04:30 KST") ||
		!strings.Contains(prompts[0], "30분 = 청크 2개, 시도 A (slot[begin_at], slot[end_at])") ||
		!strings.HasPrefix(prompts[1], "[쓰기] DELETE /v2/slots/9001  청크 1/2  ") || !strings.HasPrefix(prompts[2], "[쓰기] DELETE /v2/slots/9002  청크 2/2  ") {
		t.Errorf("prompts: %q", prompts)
	}
	for _, needle := range []string{"| 15a | OK |", "| 15b | OK |", "통한 조합: 시도 A (slot[begin_at], slot[end_at])",
		"응답 배열 2개 (id 9001, 9002; 길이 15분×2; 키: begin_at, end_at, id, scale_team, user)",
		"나머지 1개 중 1개가 남았다 → 삭제는 청크 단위 (창 전부를 닫으려면 2번)",
		"전후 차이 (/v2/me/slots, 앞 15일): 처음 150개 → 끝 150개; 사라진 청크 0개 []; 새로 생긴 청크 0개 []"} {
		if !strings.Contains(rep, needle) {
			t.Errorf("report missing %q", needle)
		}
	}
	if strings.Contains(rep, "!!!") || len(capt.LeftSlots) != 0 {
		t.Errorf("nothing should be left over: %v", capt.LeftSlots)
	}
	for _, name := range []string{"slots_before", "slot_create_a", "slots_created", "slot_delete_9001", "slots_mid_created", "slot_delete_9002", "slots_after"} {
		if _, ok := capt.Responses[name]; !ok {
			t.Errorf("response %s not saved", name)
		}
	}
	if r := capt.Responses["slot_create_a"]; r.Method != "POST" || !strings.Contains(r.Form, "slot%5Bbegin_at%5D=") || strings.Contains(r.Form, "user_id") {
		t.Errorf("POST metadata: %+v", r)
	}
	// the default target: 13 days ahead at 04:00 campus time, two chunks
	begin := capt.Writes[0].Target.BeginAt.In(seoul)
	if begin.Hour() != 4 || begin.Minute() != 0 || capt.Writes[0].Target.Chunks != 2 {
		t.Errorf("default target: %v chunks=%d", begin, capt.Writes[0].Target.Chunks)
	}
	if days := int(time.Until(capt.Writes[0].Target.BeginAt).Hours() / 24); days < 12 || days > 13 {
		t.Errorf("default target should be about 13 days ahead, is %d days", days)
	}
}

func TestLiveFlowCreateNeedsUserID(t *testing.T) {
	srv, st := fakeIntra(t)
	defer srv.Close()
	st.rejectWithoutUser = true
	capt, rep, _, err := runFlow(t, srv, options{write: true, skipRefresh: true, confirm: func(string) bool { return true }})
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if st.writeCount() != 4 {
		t.Errorf("want 2 POST + 2 DELETE, got %d writes", st.writeCount())
	}
	for _, needle := range []string{"| 15a | OK |", "| 15b | OK |", "통한 조합: 시도 B (slot[user_id], slot[begin_at], slot[end_at])",
		"시도 A (slot[begin_at], slot[end_at]): status 422 — {\"error\":\"user must exist\"}"} {
		if !strings.Contains(rep, needle) {
			t.Errorf("report missing %q", needle)
		}
	}
	if r := capt.Responses["slot_create_b"]; r == nil || !strings.Contains(r.Form, "slot%5Buser_id%5D=100001") {
		t.Errorf("variant B should carry the user id: %+v", r)
	}
}

func TestLiveFlowDeleteRefusedLeavesTheSlotAndExits2(t *testing.T) {
	srv, st := fakeIntra(t)
	defer srv.Close()
	st.refuseDelete = true
	capt, rep, _, err := runFlow(t, srv, options{write: true, skipRefresh: true, confirm: func(string) bool { return true }})
	if !errors.Is(err, errSlotsLeft) {
		t.Fatalf("run should report the leftover slot, got %v", err)
	}
	if st.writeCount() != 2 {
		t.Errorf("after the refused DELETE nothing more may be written: got %d writes", st.writeCount())
	}
	if len(st.extraIDs()) != 2 || len(capt.LeftSlots) != 2 || capt.LeftSlots[0].ID != 9001 {
		t.Errorf("both chunks should be reported as left over: fake=%v left=%v", st.extraIDs(), capt.LeftSlots)
	}
	for _, needle := range []string{"| 15a | DIFFERS |", "| 15b | OK |", "status 403 — {\"error\":\"Access Denied\"}",
		"!!! 남은 슬롯 (프로브가 만들었으나 지우지 못함)", "새로 생긴 청크 2개 [id 9001"} {
		if !strings.Contains(rep, needle) {
			t.Errorf("report missing %q", needle)
		}
	}
	if _, ok := capt.Responses["slot_delete_9002"]; ok {
		t.Error("the second chunk must not be tried after a refusal")
	}
}

func TestLiveFlowNoAtThePromptWritesNothing(t *testing.T) {
	srv, st := fakeIntra(t)
	defer srv.Close()
	capt, rep, _, err := runFlow(t, srv, options{write: true, skipRefresh: true, confirm: func(string) bool { return false }})
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if st.writeCount() != 0 || len(capt.Writes) != 1 || capt.Writes[0].Confirmed {
		t.Errorf("a no must send nothing: writes=%d records=%+v", st.writeCount(), capt.Writes)
	}
	for _, needle := range []string{"| 15a | UNKNOWN |", "| 15b | UNKNOWN |", "보내지 않음 — 확인 입력이 yes 가 아니라 건너뜀"} {
		if !strings.Contains(rep, needle) {
			t.Errorf("report missing %q", needle)
		}
	}
}

func TestLiveFlowDesignatedWindow(t *testing.T) {
	srv, st := fakeIntra(t)
	defer srv.Close()
	// a two-chunk window the user "opened on the intra" ten days ahead
	begin := time.Now().UTC().Add(10 * 24 * time.Hour).Truncate(time.Hour)
	for i, id := range []int64{9101, 9102} {
		b := begin.Add(time.Duration(i) * 15 * time.Minute)
		st.extra = append(st.extra, map[string]any{"id": id, "begin_at": b.Format(time.RFC3339Nano), "end_at": b.Add(15 * time.Minute).Format(time.RFC3339Nano),
			"scale_team": nil, "user": map[string]any{"id": 100001, "login": "jihoon"}})
	}
	var prompts []string
	yes := func(p string) bool { prompts = append(prompts, p); return true }
	capt, rep, _, err := runFlow(t, srv, options{write: true, skipCreate: true, deleteAt: begin.Format(time.RFC3339), skipRefresh: true, confirm: yes})
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if st.writeCount() != 2 || len(st.extraIDs()) != 0 {
		t.Errorf("want exactly the two chunks deleted: writes=%d left=%v", st.writeCount(), st.extraIDs())
	}
	if len(prompts) != 2 || !strings.Contains(prompts[0], "DELETE /v2/slots/9101  청크 1/2") || !strings.Contains(prompts[0], "-delete-at 로 지정한 창") {
		t.Errorf("prompts: %q", prompts)
	}
	for _, needle := range []string{"| 15a | OK |", "| 15b | UNKNOWN |", "POST 를 고려하지 않았다 (-skip-create",
		"-delete-at 로 지정한 창 (2청크 창): 청크 1개를 지운 뒤 나머지 1개 중 1개가 남았다",
		"사라진 청크 2개 [id 9101"} {
		if !strings.Contains(rep, needle) {
			t.Errorf("report missing %q", needle)
		}
	}
	if len(capt.LeftSlots) != 0 {
		t.Errorf("nothing created, nothing left: %v", capt.LeftSlots)
	}
	// the guard: a window that starts within 24 hours is never touched
	st.mu.Lock()
	st.writes = 0
	soon := time.Now().UTC().Add(2 * time.Hour).Truncate(time.Hour)
	st.extra = append(st.extra, map[string]any{"id": int64(9201), "begin_at": soon.Format(time.RFC3339Nano), "end_at": soon.Add(15 * time.Minute).Format(time.RFC3339Nano),
		"scale_team": nil, "user": map[string]any{"id": 100001, "login": "jihoon"}})
	st.mu.Unlock()
	_, rep, _, err = runFlow(t, srv, options{write: true, skipCreate: true, deleteAt: soon.Format(time.RFC3339), skipRefresh: true, confirm: yes})
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if st.writeCount() != 0 || !strings.Contains(rep, "보내지 않음 — 가드: 24시간 안에 시작") {
		t.Errorf("the 24 h guard did not hold: writes=%d", st.writeCount())
	}
}
