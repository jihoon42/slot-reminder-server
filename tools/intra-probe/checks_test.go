package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"
)

var now = time.Date(2026, 9, 14, 3, 0, 0, 0, time.UTC)

func user(id int64, login string) map[string]any {
	return map[string]any{"id": id, "login": login, "url": "https://api.intra.42.fr/v2/users/" + login}
}

// scaleTeam builds an API-shaped scale_team; corrector may be a user map or the string "invisible".
func scaleTeam(id int64, begin time.Time, duration int, corrector any, correcteds ...map[string]any) map[string]any {
	cs := make([]any, 0, len(correcteds))
	for _, c := range correcteds {
		cs = append(cs, c)
	}
	return map[string]any{
		"id": id, "scale_id": 21000, "comment": nil, "created_at": begin.Add(-48 * time.Hour).Format(time.RFC3339Nano),
		"updated_at": begin.Add(-47 * time.Hour).Format(time.RFC3339Nano), "feedback": nil, "final_mark": nil,
		"flag":     map[string]any{"id": 1, "name": "Ok", "positive": true, "icon": "check-4"},
		"begin_at": begin.Format(time.RFC3339Nano), "correcteds": cs, "corrector": corrector, "truant": map[string]any{},
		"filled_at": nil, "questions_with_answers": []any{},
		"scale": map[string]any{"id": 21000, "evaluation_id": 9559, "name": "scale 6.3", "duration": duration, "correction_number": 3, "manual_subscription": true},
		"team":  map[string]any{"id": 9001, "name": "jihoon's group", "project_id": 1334, "status": "waiting_for_correction", "users": cs},
	}
}

func slot(id int64, begin time.Time, scaleTeam any) map[string]any {
	return map[string]any{"id": id, "begin_at": begin.Format(time.RFC3339Nano),
		"end_at": begin.Add(15 * time.Minute).Format(time.RFC3339Nano), "scale_team": scaleTeam, "user": user(100001, "jihoon")}
}

func jsonBody(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func resp(t *testing.T, name, u string, status int, v any, headers http.Header) *Response {
	t.Helper()
	if headers == nil {
		headers = http.Header{}
	}
	return &Response{Name: name, URL: u, Status: status, Headers: headers, Pages: 1, Elapsed: "1ms", Body: jsonBody(t, v)}
}

// happyCapture models a user with an open Thu 14:00-16:00 KST window whose
// 14:30-15:00 got booked (eval 502, user is corrector), plus one evaluation
// where the user is corrected (501), plus an old slot from last week.
func happyCapture(t *testing.T) *Capture {
	me := user(100001, "jihoon")
	alice, bob := user(100002, "alice"), user(100003, "bob")
	c := newCapture()
	c.Now = now
	c.Token = TokenSummary{ExpiresIn: 7200, Scope: "public", HasRefreshToken: true}
	c.Refresh = &RefreshSummary{Attempted: true, Status: 200, ExpiresIn: 7200, HasRefreshToken: true, NewTokenStatus: 200, OldTokenStatus: 401}

	meObj := map[string]any{"id": 100001, "login": "jihoon", "displayname": "JiHoon", "image": map[string]any{"link": "https://x/y.jpg"},
		"campus":         []any{map[string]any{"id": 69, "name": "Gyeongsan", "time_zone": "Asia/Seoul"}},
		"projects_users": []any{map[string]any{"id": 1, "project": map[string]any{"id": 1334, "name": "cub3d", "slug": "cub3d"}}}}

	ev501 := scaleTeam(501, now.Add(50*time.Hour), 3600, alice, me, bob)
	ev502 := scaleTeam(502, now.Add(74*time.Hour+30*time.Minute), 1800, me, alice)

	winStart := now.Add(74 * time.Hour) // Thu 14:00 KST
	var slots []any
	for i := 0; i < 8; i++ {
		var st any
		if i == 2 || i == 3 {
			st = ev502
		}
		slots = append(slots, slot(int64(7000+i), winStart.Add(time.Duration(i)*15*time.Minute), st))
	}
	old := slot(6999, now.Add(-7*24*time.Hour), nil)
	plain := append([]any{old}, slots...)

	rangeURL := "https://api.intra.42.fr/v2/me/slots?page%5Bnumber%5D=1&page%5Bsize%5D=100&range%5Bbegin_at%5D=" +
		now.Format(time.RFC3339) + "%2C" + now.Add(30*24*time.Hour).Format(time.RFC3339)
	rl := http.Header{"X-Hourly-Ratelimit-Remaining": {"1187"}, "X-Total": {"9"}, "X-Per-Page": {"100"}}

	c.Responses["me"] = resp(t, "me", intraBase+"/v2/me", 200, meObj, rl)
	c.Responses["slots_plain"] = resp(t, "slots_plain", intraBase+"/v2/me/slots", 200, plain, rl)
	c.Responses["slots_range"] = resp(t, "slots_range", rangeURL, 200, slots, nil)
	c.Responses["slots_future"] = resp(t, "slots_future", intraBase+"/v2/me/slots?filter%5Bfuture%5D=true", 200, slots, nil)
	c.Responses["scale_teams_future"] = resp(t, "scale_teams_future", intraBase+"/v2/me/scale_teams", 200, []any{ev501, ev502}, nil)
	c.Responses["scale_teams_as_corrector"] = resp(t, "scale_teams_as_corrector", intraBase+"/v2/me/scale_teams/as_corrector", 200, []any{ev502}, nil)
	c.Responses["scale_teams_as_corrected"] = resp(t, "scale_teams_as_corrected", intraBase+"/v2/me/scale_teams/as_corrected", 200, []any{ev501}, nil)
	c.Responses["scale_teams_range"] = resp(t, "scale_teams_range", intraBase+"/v2/me/scale_teams", 200, []any{}, nil)
	c.Responses["scale_teams_as_corrector_range"] = resp(t, "scale_teams_as_corrector_range", intraBase+"/v2/me/scale_teams/as_corrector", 200, []any{}, nil)
	c.Responses["scale_teams_as_corrected_range"] = resp(t, "scale_teams_as_corrected_range", intraBase+"/v2/me/scale_teams/as_corrected", 200, []any{}, nil)
	return c
}

// verdicts indexes the single-verdict findings by number (15a/15b are looked up by label).
func verdicts(fs []Finding) map[int]Verdict {
	m := map[int]Verdict{}
	for _, f := range fs {
		if f.Sub == "" {
			m[f.ID] = f.Verdict
		}
	}
	return m
}

func TestHappyPathAllAssumptionsHold(t *testing.T) {
	fs := runChecks(happyCapture(t))
	if len(fs) != 17 {
		t.Fatalf("want 17 findings, got %d", len(fs))
	}
	want := map[int]Verdict{1: VerdictOK, 2: VerdictOK, 3: VerdictOK, 4: VerdictOK, 5: VerdictOK,
		6: VerdictOK, 7: VerdictOK, 8: VerdictOK, 9: VerdictOK, 10: VerdictManual}
	got := verdicts(fs)
	for id, w := range want {
		if got[id] != w {
			t.Errorf("finding %d: want %s, got %s (%s)", id, w, got[id], fs[id-1].Summary)
		}
	}
	if fs[1].Summary != "슬롯 청크 합과 대조해 초 단위로 확인" {
		t.Errorf("duration check should have been cross-checked against chunks: %q", fs[1].Summary)
	}
}

func TestDetectsDeviations(t *testing.T) {
	c := happyCapture(t)
	me, alice, bob := user(100001, "jihoon"), user(100002, "alice"), user(100003, "bob")
	// duration in minutes, corrector hidden from the corrected, combined endpoint missing one
	ev501 := scaleTeam(501, now.Add(50*time.Hour), 60, "invisible", me, bob)
	ev502 := scaleTeam(502, now.Add(74*time.Hour+30*time.Minute), 30, me, alice)
	delete(ev502, "truant")
	c.Responses["scale_teams_future"] = resp(t, "scale_teams_future", "", 200, []any{ev501}, nil)
	c.Responses["scale_teams_as_corrector"] = resp(t, "scale_teams_as_corrector", "", 200, []any{ev502}, nil)
	c.Responses["scale_teams_as_corrected"] = resp(t, "scale_teams_as_corrected", "", 200, []any{ev501}, nil)
	// slots must point at the new ev502 for the chunk cross-check
	var plain []any
	json.Unmarshal(c.Responses["slots_plain"].Body, &plain)
	for _, s := range plain {
		if kindOf(get(s, "scale_team")) == "object" {
			asMap(s)["scale_team"] = ev502
		}
	}
	c.Responses["slots_plain"].Body = jsonBody(t, plain)
	// range param rejected, no refresh token
	c.Responses["slots_range"].Status = 422
	c.Token.HasRefreshToken = false
	// no rate-limit headers anywhere
	for _, r := range c.Responses {
		r.Headers = http.Header{}
	}

	got := verdicts(runChecks(c))
	want := map[int]Verdict{2: VerdictDiffers, 3: VerdictDiffers, 4: VerdictDiffers, 5: VerdictDiffers,
		7: VerdictDiffers, 8: VerdictUnknown, 9: VerdictDiffers}
	for id, w := range want {
		if got[id] != w {
			t.Errorf("finding %d: want %s, got %s", id, w, got[id])
		}
	}
}

func TestHistoryOnlyCaptureStillJudgesDurationAndFields(t *testing.T) {
	c := happyCapture(t)
	me, alice, bob := user(100001, "jihoon"), user(100002, "alice"), user(100003, "bob")
	// nothing upcoming …
	for _, n := range []string{"scale_teams_future", "scale_teams_as_corrector", "scale_teams_as_corrected"} {
		c.Responses[n] = resp(t, n, "", 200, []any{}, nil)
	}
	// … but two evaluations last month: one given (chunks booked on my slot), one received
	given := scaleTeam(401, now.Add(-30*24*time.Hour), 1800, me, alice)
	received := scaleTeam(402, now.Add(-20*24*time.Hour), 3600, bob, me)
	c.Responses["scale_teams_range"] = resp(t, "scale_teams_range", "", 200, []any{given, received}, nil)
	c.Responses["scale_teams_as_corrector_range"] = resp(t, "scale_teams_as_corrector_range", "", 200, []any{given}, nil)
	c.Responses["scale_teams_as_corrected_range"] = resp(t, "scale_teams_as_corrected_range", "", 200, []any{received}, nil)
	var plain []any
	json.Unmarshal(c.Responses["slots_plain"].Body, &plain)
	// the two booked chunks now belong to evaluation 401 (a 30-minute one); the slot embeds only a summary
	for _, s := range plain {
		if kindOf(get(s, "scale_team")) == "object" {
			asMap(s)["scale_team"] = map[string]any{"id": 401, "begin_at": given["begin_at"]}
		}
	}
	c.Responses["slots_plain"].Body = jsonBody(t, plain)

	fs := runChecks(c)
	got := verdicts(fs)
	want := map[int]Verdict{2: VerdictOK, 3: VerdictOK, 4: VerdictOK, 9: VerdictOK}
	for id, w := range want {
		if got[id] != w {
			t.Errorf("finding %d: want %s, got %s (%s)", id, w, got[id], fs[id-1].Summary)
		}
	}
	if !contains(fs[2].Summary, "미확인") {
		t.Errorf("finding 3 should say the pre-start visibility is unverified: %q", fs[2].Summary)
	}
}

func TestUnknownWhenNothingToLookAt(t *testing.T) {
	c := newCapture()
	c.Now = now
	c.Responses["me"] = resp(t, "me", "", 200, map[string]any{"id": 1, "login": "x", "displayname": "x", "image": map[string]any{"link": ""},
		"campus": []any{}, "projects_users": []any{}}, nil)
	c.Responses["slots_plain"] = resp(t, "slots_plain", "", 200, []any{}, nil)
	c.Responses["scale_teams_future"] = resp(t, "scale_teams_future", "", 200, []any{}, nil)
	c.Responses["scale_teams_as_corrector"] = resp(t, "scale_teams_as_corrector", "", 200, []any{}, nil)
	c.Responses["scale_teams_as_corrected"] = resp(t, "scale_teams_as_corrected", "", 200, []any{}, nil)
	got := verdicts(runChecks(c))
	for _, id := range []int{1, 2, 3, 4, 5, 9} {
		if got[id] != VerdictUnknown {
			t.Errorf("finding %d: want UNKNOWN, got %s", id, got[id])
		}
	}
}

func TestSaveLoadRoundTripAndReport(t *testing.T) {
	dir := t.TempDir()
	c := happyCapture(t)
	if err := os.MkdirAll(filepath.Join(dir, "raw"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := saveCapture(dir, c); err != nil {
		t.Fatal(err)
	}
	loaded, err := loadCapture(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(loaded.Responses) != len(c.Responses) {
		t.Fatalf("responses: want %d, got %d", len(c.Responses), len(loaded.Responses))
	}
	if !loaded.Now.Equal(c.Now) || loaded.Refresh == nil || loaded.Refresh.OldTokenStatus != 401 {
		t.Errorf("capture metadata not preserved: %+v", loaded)
	}
	a, b := verdicts(runChecks(c)), verdicts(runChecks(loaded))
	for id := range a {
		if a[id] != b[id] {
			t.Errorf("finding %d differs after reload: %s vs %s", id, a[id], b[id])
		}
	}
	if err := writeReport(dir, runChecks(loaded)); err != nil {
		t.Fatal(err)
	}
	rep, err := os.ReadFile(filepath.Join(dir, "report.md"))
	if err != nil {
		t.Fatal(err)
	}
	for _, needle := range []string{"| 1 | OK |", "| 10 | MANUAL |", "| 15a | UNKNOWN |", "| 15b | UNKNOWN |", "| 16 | UNKNOWN |", "청크 길이 15분: 9개", "corrector=(login)"} {
		if !contains(string(rep), needle) {
			t.Errorf("report missing %q", needle)
		}
	}
	// the report is meant to be pasted as is: no login may appear in it
	for _, login := range []string{"jihoon", "alice", "bob"} {
		if contains(string(rep), login) {
			t.Errorf("report leaks login %q", login)
		}
	}
	// the capture file must never contain the tokens themselves
	meta, _ := os.ReadFile(filepath.Join(dir, "capture.json"))
	for _, secret := range []string{`"access_token":`, `"refresh_token":`} {
		if contains(string(meta), secret) {
			t.Errorf("capture.json leaks %q", secret)
		}
	}
}

func TestRangeEndFromURL(t *testing.T) {
	u := fmt.Sprintf("%s/v2/me/slots?page%%5Bsize%%5D=100&range%%5Bbegin_at%%5D=2026-09-14T03%%3A00%%3A00Z%%2C2026-10-14T03%%3A00%%3A00Z", intraBase)
	got, ok := rangeEndFromURL(u)
	if !ok || !got.Equal(time.Date(2026, 10, 14, 3, 0, 0, 0, time.UTC)) {
		t.Fatalf("got %v %v", got, ok)
	}
}

func contains(s, sub string) bool {
	return len(sub) == 0 || (len(s) >= len(sub) && indexOf(s, sub) >= 0)
}

func indexOf(s, sub string) int {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return i
		}
	}
	return -1
}

// explorationCapture adds the item 12–14 responses to the happy capture:
// the upcoming evaluation 502 uses scale 21000 which /v2/projects/1334/scales
// lists, /v2/scales/21000 carries no project key, and the user subscribed to
// one event and one exam.
func explorationCapture(t *testing.T) *Capture {
	c := happyCapture(t)
	c.Responses["scale_21000"] = resp(t, "scale_21000", intraBase+"/v2/scales/21000", 200,
		map[string]any{"id": 21000, "evaluation_id": 9559, "name": "scale 6.3", "duration": 1800, "correction_number": 3}, nil)
	c.Responses["evaluation_9559"] = resp(t, "evaluation_9559", intraBase+"/v2/evaluations/9559", 403,
		map[string]any{"error": "Access Denied"}, nil)
	c.Responses["project_scales_1334"] = resp(t, "project_scales_1334", intraBase+"/v2/projects/1334/scales", 200,
		[]any{map[string]any{"id": 21000, "name": "scale 6.3"}, map[string]any{"id": 20999, "name": "scale 6.2"}}, nil)
	ev := map[string]any{"id": 30001, "name": "Campus pizza night", "kind": "association", "begin_at": now.Add(48 * time.Hour).Format(time.RFC3339Nano),
		"end_at": now.Add(50 * time.Hour).Format(time.RFC3339Nano), "campus_ids": []any{69}, "nbr_subscribers": 12}
	c.Responses["users_events"] = resp(t, "users_events", intraBase+"/v2/users/100001/events", 200, []any{ev}, http.Header{"X-Total": {"1"}})
	c.Responses["me_events"] = resp(t, "me_events", intraBase+"/v2/me/events", 404, map[string]any{"error": "not found"}, nil)
	c.Responses["event_30001"] = resp(t, "event_30001", intraBase+"/v2/events/30001", 200, ev, nil)
	exam := map[string]any{"id": 40001, "name": "Exam Rank 04", "begin_at": now.Add(72 * time.Hour).Format(time.RFC3339Nano),
		"end_at": now.Add(75 * time.Hour).Format(time.RFC3339Nano), "nbr_subscribers": 3, "max_people": 20}
	c.Responses["users_exams"] = resp(t, "users_exams", intraBase+"/v2/users/100001/exams", 200, []any{exam}, nil)
	c.Responses["campus_exams"] = resp(t, "campus_exams", intraBase+"/v2/exams", 200,
		[]any{exam, map[string]any{"id": 40002, "name": "Exam Rank 05", "begin_at": now.Add(96 * time.Hour).Format(time.RFC3339Nano)}}, nil)
	return c
}

func TestScaleProjectResolvedThroughProjectScalesList(t *testing.T) {
	fs := runChecks(explorationCapture(t))
	f := fs[11]
	if f.ID != 12 || f.Verdict != VerdictOK {
		t.Fatalf("finding 12: want OK, got %s (%s)", f.Verdict, f.Summary)
	}
	for _, needle := range []string{"scale 21000 → cub3d(1334)", "/v2/evaluations/9559: status 403", "/v2/scales/21000: 200, keys: correction_number, duration, evaluation_id, id, name",
		"수확 가능한 (scale.id, team.project_id) 대응: scale 1개 / 쌍 1개", "scale 21000: 완료 객체에 있음 → cub3d(1334)", "일치 1개, 불일치 0개"} {
		if !containsAny(f.Details, needle) {
			t.Errorf("finding 12 missing %q in %q", needle, f.Details)
		}
	}
	if !contains(f.Summary, "/v2/projects/:id/scales 목록") || contains(f.Summary, "단건에 프로젝트 키") {
		t.Errorf("summary should credit the list route only: %q", f.Summary)
	}
}

func TestScaleProjectDeniedAndUnknown(t *testing.T) {
	c := explorationCapture(t)
	c.Responses["project_scales_1334"].Status = 403
	c.Responses["project_scales_1334"].Body = []byte(`{"error":"Access Denied"}`)
	// a scale nobody completed before: the harvest cannot help either
	var future []any
	json.Unmarshal(c.Responses["scale_teams_future"].Body, &future)
	for _, st := range future {
		asMap(st)["scale"] = map[string]any{"id": 21001, "duration": 1800, "name": "scale 7.0"}
	}
	c.Responses["scale_teams_future"].Body = jsonBody(t, future)
	delete(c.Responses, "scale_21000")
	delete(c.Responses, "evaluation_9559")
	f := runChecks(c)[11]
	if f.Verdict != VerdictDiffers {
		t.Fatalf("finding 12: want DIFFERS, got %s (%s)", f.Verdict, f.Summary)
	}
	for _, needle := range []string{"scale 21001 → 403", "scale 21001: 완료 객체에 없음", "/v2/scales/21001: 호출 안 됨"} {
		if !containsAny(f.Details, needle) {
			t.Errorf("finding 12 missing %q in %q", needle, f.Details)
		}
	}
	// an old capture without the exploration calls → UNKNOWN, not DIFFERS
	delete(c.Responses, "project_scales_1334")
	if f := runChecks(c)[11]; f.Verdict != VerdictUnknown || !contains(f.Summary, "탐색 호출") {
		t.Errorf("finding 12 without exploration calls: want UNKNOWN, got %s (%s)", f.Verdict, f.Summary)
	}
	// no upcoming evaluation at all → UNKNOWN
	c.Responses["scale_teams_future"] = resp(t, "scale_teams_future", "", 200, []any{}, nil)
	if f := runChecks(c)[11]; f.Verdict != VerdictUnknown {
		t.Errorf("finding 12 without upcoming evaluations: want UNKNOWN, got %s", f.Verdict)
	}
}

func TestEventsAndExams(t *testing.T) {
	fs := runChecks(explorationCapture(t))
	ev, ex := fs[12], fs[13]
	if ev.ID != 13 || ev.Verdict != VerdictOK {
		t.Fatalf("finding 13: want OK, got %s (%s)", ev.Verdict, ev.Summary)
	}
	for _, needle := range []string{"/v2/users/:id/events?range[begin_at]=-7d,+60d: 200, 1개 (X-Total=1)", "kind: association×1; begin_at 1/1, end_at 1/1",
		"이름: Campus pizza night", "/v2/me/events?range[begin_at]=-7d,+60d: status 404", "/v2/events/30001: 200, keys: begin_at, campus_ids, end_at, id, kind, name, nbr_subscribers"} {
		if !containsAny(ev.Details, needle) {
			t.Errorf("finding 13 missing %q in %q", needle, ev.Details)
		}
	}
	if ex.ID != 14 || ex.Verdict != VerdictOK {
		t.Fatalf("finding 14: want OK, got %s (%s)", ex.Verdict, ex.Summary)
	}
	for _, needle := range []string{"/v2/users/:id/exams: 200, 1개", "구독 관련 키: nbr_subscribers", "캠퍼스 시험 2개 중 내 목록에도 있는 것 1개"} {
		if !containsAny(ex.Details, needle) {
			t.Errorf("finding 14 missing %q in %q", needle, ex.Details)
		}
	}

	// endpoints refused → DIFFERS; not called → UNKNOWN
	c := explorationCapture(t)
	c.Responses["users_events"].Status = 403
	c.Responses["users_exams"].Status = 403
	got := verdicts(runChecks(c))
	if got[13] != VerdictDiffers || got[14] != VerdictDiffers {
		t.Errorf("refused endpoints: want DIFFERS/DIFFERS, got %s/%s", got[13], got[14])
	}
	got = verdicts(runChecks(happyCapture(t)))
	if got[13] != VerdictUnknown || got[14] != VerdictUnknown {
		t.Errorf("uncalled endpoints: want UNKNOWN/UNKNOWN, got %s/%s", got[13], got[14])
	}
}

func TestCaptureHelpersForExploration(t *testing.T) {
	c := explorationCapture(t)
	refs := c.futureScaleIDs()
	if len(refs) != 1 || refs[0].scale != 21000 || refs[0].evaluation != 9559 || refs[0].name != "scale 6.3" {
		t.Errorf("futureScaleIDs: %+v", refs)
	}
	if ids := c.myProjectIDs(); len(ids) != 1 || ids[0] != 1334 {
		t.Errorf("myProjectIDs: %v", ids)
	}
	if id := c.primaryCampusID(); id != 69 {
		t.Errorf("primaryCampusID (campus[0] fallback): %d", id)
	}
	if id := c.firstEventID(); id != 30001 {
		t.Errorf("firstEventID: %d", id)
	}
	// campus_users[].is_primary wins over campus[0]
	var me map[string]any
	json.Unmarshal(c.Responses["me"].Body, &me)
	me["campus_users"] = []any{map[string]any{"campus_id": 1, "is_primary": false}, map[string]any{"campus_id": 70, "is_primary": true}}
	c.Responses["me"].Body = jsonBody(t, me)
	if id := c.primaryCampusID(); id != 70 {
		t.Errorf("primaryCampusID (campus_users): %d", id)
	}
}

func containsAny(lines []string, sub string) bool {
	for _, l := range lines {
		if contains(l, sub) {
			return true
		}
	}
	return false
}
