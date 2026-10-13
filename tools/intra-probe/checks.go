package main

import (
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"time"
)

// Verdict says what the probe concluded about one assumption.
type Verdict string

const (
	VerdictOK      Verdict = "OK"      // assumption holds
	VerdictDiffers Verdict = "DIFFERS" // assumption does not hold: adjust schema / sync
	VerdictUnknown Verdict = "UNKNOWN" // not enough data in this capture
	VerdictManual  Verdict = "MANUAL"  // cannot be probed automatically
)

// Finding is one row of the report.
type Finding struct {
	ID      int
	Sub     string // "a", "b" when one item has several verdicts (15a, 15b)
	Title   string
	Verdict Verdict
	Summary string
	Details []string
}

func (f Finding) label() string { return fmt.Sprintf("%d%s", f.ID, f.Sub) }

func runChecks(cap *Capture) []Finding {
	return []Finding{
		checkSlotChunks(cap),
		checkDurationUnit(cap),
		checkCorrectorVisibility(cap),
		checkCombinedEndpoint(cap),
		checkSlotParams(cap),
		checkMeFields(cap),
		checkRefresh(cap),
		checkRateLimitHeaders(cap),
		checkSchemaFields(cap),
		checkRescheduling(cap),
		checkPastEvaluationSources(cap),
		checkScaleProject(cap),
		checkEvents(cap),
		checkExams(cap),
		checkSlotDelete(cap),
		checkSlotCreate(cap),
		checkLogtime(cap),
	}
}

// ---------------------------------------------------------------- JSON helpers

func asMap(v any) map[string]any { m, _ := v.(map[string]any); return m }
func asSlice(v any) []any        { s, _ := v.([]any); return s }
func asString(v any) string      { s, _ := v.(string); return s }

// asNumber reads a JSON number (float64); ints are accepted for hand-built fixtures.
func asNumber(v any) (float64, bool) {
	switch f := v.(type) {
	case float64:
		return f, true
	case int:
		return float64(f), true
	case int64:
		return float64(f), true
	}
	return 0, false
}

// get walks a dotted path through nested maps; nil when any step is missing.
func get(v any, path string) any {
	for _, p := range strings.Split(path, ".") {
		m := asMap(v)
		if m == nil {
			return nil
		}
		var ok bool
		if v, ok = m[p]; !ok {
			return nil
		}
	}
	return v
}

func has(v any, path string) bool {
	parts := strings.Split(path, ".")
	for i, p := range parts {
		m := asMap(v)
		if m == nil {
			return false
		}
		nv, ok := m[p]
		if !ok {
			return false
		}
		if i == len(parts)-1 {
			return true
		}
		v = nv
	}
	return false
}

func parseTime(v any) (time.Time, bool) {
	s := asString(v)
	if s == "" {
		return time.Time{}, false
	}
	t, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		return time.Time{}, false
	}
	return t, true
}

func idOf(v any) (int64, bool) {
	f, ok := asNumber(get(v, "id"))
	if !ok {
		return 0, false
	}
	return int64(f), true
}

// kindOf classifies a polymorphic API value: "null", "object", "array", or
// the literal string (e.g. "invisible").
func kindOf(v any) string {
	switch t := v.(type) {
	case nil:
		return "null"
	case map[string]any:
		return "object"
	case []any:
		return "array"
	case string:
		return t
	default:
		return fmt.Sprintf("%T", v)
	}
}

func (c *Capture) array(name string) ([]any, bool) {
	r, ok := c.Responses[name]
	if !ok || r.Status != http.StatusOK {
		return nil, false
	}
	var v any
	if err := json.Unmarshal(r.Body, &v); err != nil {
		return nil, false
	}
	s, ok := v.([]any)
	return s, ok
}

func (c *Capture) object(name string) (map[string]any, bool) {
	r, ok := c.Responses[name]
	if !ok || r.Status != http.StatusOK {
		return nil, false
	}
	var v any
	if err := json.Unmarshal(r.Body, &v); err != nil {
		return nil, false
	}
	m, ok := v.(map[string]any)
	return m, ok
}

func (c *Capture) status(name string) (int, bool) {
	r, ok := c.Responses[name]
	if !ok {
		return 0, false
	}
	return r.Status, true
}

// scaleTeams merges every scale_team seen in the capture, by id.
func (c *Capture) scaleTeams() map[int64]map[string]any {
	out := map[int64]map[string]any{}
	for _, name := range []string{"scale_teams_future", "scale_teams_as_corrector", "scale_teams_as_corrected",
		"scale_teams_range", "scale_teams_as_corrector_range", "scale_teams_as_corrected_range", "scale_teams_recent",
		"scale_teams_all", "users_scale_teams", "users_scale_teams_as_corrector", "users_scale_teams_as_corrected"} {
		items, ok := c.array(name)
		if !ok {
			continue
		}
		for _, it := range items {
			if id, ok := idOf(it); ok {
				out[id] = asMap(it)
			}
		}
	}
	if one, ok := c.object("scale_team_by_id"); ok {
		if id, ok := idOf(one); ok {
			out[id] = one
		}
	}
	return out
}

// tokenScopes reads the scopes granted to the captured token from /oauth/token/info.
func (c *Capture) tokenScopes() []string {
	info, ok := c.object("token_info")
	if !ok {
		return nil
	}
	var out []string
	for _, v := range asSlice(info["scopes"]) {
		if s := asString(v); s != "" {
			out = append(out, s)
		}
	}
	return out
}

func (c *Capture) hasScope(name string) bool {
	for _, s := range c.tokenScopes() {
		if s == name {
			return true
		}
	}
	return false
}

// bodySnippet returns the start of a non-JSON-array response body (error messages).
func (c *Capture) bodySnippet(name string) string {
	r, ok := c.Responses[name]
	if !ok || len(r.Body) == 0 {
		return ""
	}
	return truncate(strings.TrimSpace(string(r.Body)), 200)
}

// scopeHint explains an empty scale_team list when the token lacks the projects scope.
func (c *Capture) scopeHint() string {
	if c.hasScope("projects") {
		return ""
	}
	return " (토큰 스코프에 projects 가 없다 — 빈 결과가 스코프 때문일 수 있으니 앱에 스코프를 켜고 다시 실행)"
}

func (c *Capture) myID() (int64, bool) {
	me, ok := c.object("me")
	if !ok {
		return 0, false
	}
	return idOf(me)
}

func sortedInts(m map[int]int) []int {
	keys := make([]int, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Ints(keys)
	return keys
}

// ---------------------------------------------------------------- 1. slot chunks

func checkSlotChunks(c *Capture) Finding {
	f := Finding{ID: 1, Title: "슬롯 청크 길이·예약된 청크 노출 (/v2/me/slots)"}
	slots, ok := c.array("slots_plain")
	if !ok {
		st, _ := c.status("slots_plain")
		f.Verdict = VerdictUnknown
		f.Summary = fmt.Sprintf("slots_plain 응답을 쓸 수 없음 (status %d)", st)
		if st == http.StatusForbidden {
			f.Summary += " — public 스코프로는 슬롯을 못 읽는다: 인트라 앱에 'Manage teams, slots and all projects related stuff' 스코프를 켜고 -scope \"public projects\" 로 재실행"
		}
		if b := c.bodySnippet("slots_plain"); b != "" {
			f.Details = append(f.Details, "응답 본문: "+b)
		}
		return f
	}
	if len(slots) == 0 {
		f.Verdict = VerdictUnknown
		f.Summary = "열린 슬롯이 없어 판단 불가 — 인트라에서 슬롯을 하나 연 뒤 다시 실행"
		return f
	}
	lengths := map[int]int{}
	kinds := map[string]int{}
	past, future := 0, 0
	for _, s := range slots {
		b, ok1 := parseTime(get(s, "begin_at"))
		e, ok2 := parseTime(get(s, "end_at"))
		if ok1 && ok2 {
			lengths[int(math.Round(e.Sub(b).Minutes()))]++
			if b.Before(c.Now) {
				past++
			} else {
				future++
			}
		}
		kinds[kindOf(get(s, "scale_team"))]++
	}
	for _, k := range sortedInts(lengths) {
		f.Details = append(f.Details, fmt.Sprintf("청크 길이 %d분: %d개", k, lengths[k]))
	}
	for k, n := range kinds {
		f.Details = append(f.Details, fmt.Sprintf("scale_team = %s: %d개", k, n))
	}
	f.Details = append(f.Details, fmt.Sprintf("과거 청크 %d개 / 미래 청크 %d개 (파라미터 없는 호출이 과거 슬롯도 돌려주는지)", past, future))
	if r, ok := c.Responses["slots_plain"]; ok {
		if total := r.Headers.Get("X-Total"); total != "" {
			f.Details = append(f.Details, fmt.Sprintf("X-Total=%s (파라미터 없는 호출의 전체 청크 수; %d페이지만 받음) → 동기화는 항상 range[begin_at] 사용", total, r.Pages))
		}
	}
	only15 := len(lengths) == 1 && lengths[15] > 0
	switch {
	case only15 && kinds["object"] > 0:
		f.Verdict = VerdictOK
		f.Summary = "모든 청크가 15분이고, 예약된 청크(scale_team 객체)도 목록에 남는다"
	case only15:
		f.Verdict = VerdictOK
		f.Summary = "모든 청크가 15분. 예약된 청크는 이번 캡처에 없어 노출 여부는 미확인"
	default:
		f.Verdict = VerdictDiffers
		f.Summary = "15분이 아닌 청크가 있다 — open_slot_windows 뷰는 길이에 의존하지 않지만 문서 가정은 수정"
	}
	return f
}

// ---------------------------------------------------------------- 2. duration unit

func checkDurationUnit(c *Capture) Finding {
	f := Finding{ID: 2, Title: "scale.duration 의 단위"}
	teams := c.scaleTeams()
	if len(teams) == 0 {
		f.Verdict = VerdictUnknown
		f.Summary = "scale_team 응답이 없어 판단 불가" + c.scopeHint()
		return f
	}
	durations := map[int]int{}
	for _, st := range teams {
		if d, ok := asNumber(get(st, "scale.duration")); ok {
			durations[int(d)]++
		}
	}
	for _, d := range sortedInts(durations) {
		f.Details = append(f.Details, fmt.Sprintf("duration=%d: %d개", d, durations[d]))
	}
	// Cross-check with slot chunks that carry the same scale_team id.
	chunkMinutes := map[int64]float64{}
	if slots, ok := c.array("slots_plain"); ok {
		for _, s := range slots {
			stObj := get(s, "scale_team")
			if kindOf(stObj) != "object" {
				continue
			}
			id, ok := idOf(stObj)
			if !ok {
				continue
			}
			b, ok1 := parseTime(get(s, "begin_at"))
			e, ok2 := parseTime(get(s, "end_at"))
			if ok1 && ok2 {
				chunkMinutes[id] += e.Sub(b).Minutes()
			}
		}
	}
	seconds, minutes := 0, 0
	for id, mins := range chunkMinutes {
		st, ok := teams[id]
		if !ok {
			continue
		}
		d, ok := asNumber(get(st, "scale.duration"))
		if !ok {
			continue
		}
		switch {
		case math.Abs(d-mins*60) < 1:
			seconds++
			f.Details = append(f.Details, fmt.Sprintf("scale_team %d: 청크 합 %.0f분, duration %.0f → 초 단위", id, mins, d))
		case math.Abs(d-mins) < 1:
			minutes++
			f.Details = append(f.Details, fmt.Sprintf("scale_team %d: 청크 합 %.0f분, duration %.0f → 분 단위", id, mins, d))
		default:
			f.Details = append(f.Details, fmt.Sprintf("scale_team %d: 청크 합 %.0f분, duration %.0f → 불일치(청크가 평가보다 길게 예약됐거나 다른 단위)", id, mins, d))
		}
	}
	switch {
	case seconds > 0 && minutes == 0:
		f.Verdict = VerdictOK
		f.Summary = "슬롯 청크 합과 대조해 초 단위로 확인"
	case minutes > 0:
		f.Verdict = VerdictDiffers
		f.Summary = "분 단위로 보인다 — 동기화에서 ×60 해서 duration_seconds 에 넣을 것"
	default:
		allLarge := len(durations) > 0
		for d := range durations {
			if d < 600 {
				allLarge = false
			}
		}
		if allLarge {
			f.Verdict = VerdictOK
			f.Summary = "교차 검증할 예약 청크는 없지만 값이 모두 600 이상이라 초 단위로 보인다"
		} else {
			f.Verdict = VerdictUnknown
			f.Summary = "값이 작아 단위를 단정할 수 없다 — 본인 슬롯이 예약된 상태에서 다시 실행"
		}
	}
	return f
}

// ---------------------------------------------------------------- 3. corrector visibility

func checkCorrectorVisibility(c *Capture) Finding {
	f := Finding{ID: 3, Title: "피평가자에게 corrector 가 보이는지 (\"invisible\")"}
	me, ok := c.myID()
	if !ok {
		f.Verdict = VerdictUnknown
		f.Summary = "/v2/me 에서 내 id 를 읽지 못함"
		return f
	}
	teams := c.scaleTeams()
	asCorrected, upcoming, visible, invisible, other := 0, 0, 0, 0, 0
	for id, st := range teams {
		if !containsUser(get(st, "correcteds"), me) {
			continue
		}
		asCorrected++
		corr := get(st, "corrector")
		kind := kindOf(corr)
		begin, _ := parseTime(get(st, "begin_at"))
		rel := "?"
		if !begin.IsZero() {
			rel = fmt.Sprintf("%+.1fh", begin.Sub(c.Now).Hours())
			if begin.After(c.Now) {
				upcoming++
			}
		}
		switch kind {
		case "object":
			visible++
			// The login is masked so the report can be pasted as is.
			f.Details = append(f.Details, fmt.Sprintf("scale_team %d (begin %s): corrector=(login)", id, rel))
		case "invisible":
			invisible++
			f.Details = append(f.Details, fmt.Sprintf("scale_team %d (begin %s): corrector=\"invisible\"", id, rel))
		default:
			other++
			f.Details = append(f.Details, fmt.Sprintf("scale_team %d (begin %s): corrector kind=%s", id, rel, kind))
		}
	}
	switch {
	case asCorrected == 0:
		f.Verdict = VerdictUnknown
		f.Summary = "피평가자로 참여한 평가가 캡처에 없다" + c.scopeHint()
	case invisible == 0 && other == 0 && upcoming > 0:
		f.Verdict = VerdictOK
		f.Summary = fmt.Sprintf("피평가자 평가 %d개(예정 %d개 포함) 모두 corrector 객체가 보인다", asCorrected, upcoming)
	case invisible == 0 && other == 0:
		f.Verdict = VerdictOK
		f.Summary = fmt.Sprintf("지난 피평가자 평가 %d개는 모두 corrector 가 보인다. 예정된 평가는 캡처에 없어 시작 전 숨김 여부는 미확인", asCorrected)
	default:
		f.Verdict = VerdictDiffers
		f.Summary = fmt.Sprintf("피평가자 평가 %d개 중 invisible %d개, 기타 %d개 — 참여자 행 없이도 알림이 나가도록 동기화에서 처리", asCorrected, invisible, other)
	}
	return f
}

func containsUser(v any, id int64) bool {
	for _, u := range asSlice(v) {
		if uid, ok := idOf(u); ok && uid == id {
			return true
		}
	}
	return false
}

// ---------------------------------------------------------------- 4. combined endpoint

func checkCombinedEndpoint(c *Capture) Finding {
	f := Finding{ID: 4, Title: "/v2/me/scale_teams 가 corrector·corrected 양쪽을 모두 돌려주는지"}
	ids := func(items []any) map[int64]bool {
		m := map[int64]bool{}
		for _, it := range items {
			if id, ok := idOf(it); ok {
				m[id] = true
			}
		}
		return m
	}
	type set struct{ label, combined, corr, corrd string }
	sets := []set{
		{"future", "scale_teams_future", "scale_teams_as_corrector", "scale_teams_as_corrected"},
		{"history", "scale_teams_range", "scale_teams_as_corrector_range", "scale_teams_as_corrected_range"},
		{"users/:id history", "users_scale_teams", "users_scale_teams_as_corrector", "users_scale_teams_as_corrected"},
	}
	evaluated, missingTotal, seen := 0, 0, 0
	for _, st := range sets {
		combined, ok1 := c.array(st.combined)
		asCorr, ok2 := c.array(st.corr)
		asCorrd, ok3 := c.array(st.corrd)
		if !ok1 || !ok2 || !ok3 {
			s1, _ := c.status(st.combined)
			s2, _ := c.status(st.corr)
			s3, _ := c.status(st.corrd)
			f.Details = append(f.Details, fmt.Sprintf("%s: 응답 상태 combined %d, as_corrector %d, as_corrected %d — 비교 불가", st.label, s1, s2, s3))
			if s1 == http.StatusForbidden || s2 == http.StatusForbidden || s3 == http.StatusForbidden {
				f.Details = append(f.Details, "403 이면 스코프 문제: 앱에 projects 스코프를 켜고 다시 실행")
			}
			continue
		}
		comb, corr, corrd := ids(combined), ids(asCorr), ids(asCorrd)
		missing := 0
		for id := range corr {
			if !comb[id] {
				missing++
			}
		}
		for id := range corrd {
			if !comb[id] {
				missing++
			}
		}
		f.Details = append(f.Details, fmt.Sprintf("%s: combined %d개, as_corrector %d개, as_corrected %d개, combined 에 없는 것 %d개",
			st.label, len(comb), len(corr), len(corrd), missing))
		if len(corr)+len(corrd) > 0 {
			evaluated++
			seen += len(corr) + len(corrd)
			missingTotal += missing
		}
	}
	switch {
	case evaluated == 0:
		f.Verdict = VerdictUnknown
		f.Summary = "미래에도 지난 기간에도 평가가 하나도 없어 판단 불가" + c.scopeHint()
	case missingTotal == 0:
		f.Verdict = VerdictOK
		f.Summary = fmt.Sprintf("combined 하나로 양쪽을 다 얻는다 (%d개 대조) → 사용자당 동기화 2회 호출 유지", seen)
	default:
		f.Verdict = VerdictDiffers
		f.Summary = fmt.Sprintf("combined 가 %d개를 빠뜨린다 → as_corrector + as_corrected 두 번 호출(사용자당 3회), 레이트 예산 재계산", missingTotal)
	}
	return f
}

// ---------------------------------------------------------------- 5. slot query params

func checkSlotParams(c *Capture) Finding {
	f := Finding{ID: 5, Title: "슬롯 엔드포인트가 range[begin_at] / filter[future] 를 받는지"}
	plain, ok := c.array("slots_plain")
	if !ok {
		f.Verdict = VerdictUnknown
		f.Summary = "slots_plain 을 쓸 수 없음"
		return f
	}
	future, outsideRange := 0, 0
	rangeEnd := c.Now.Add(30 * 24 * time.Hour) // matches the default -days; recorded in the response URL
	if r, ok := c.Responses["slots_range"]; ok {
		if re, ok := rangeEndFromURL(r.URL); ok {
			rangeEnd = re
		}
	}
	for _, s := range plain {
		b, ok := parseTime(get(s, "begin_at"))
		if !ok {
			continue
		}
		if b.After(c.Now) {
			future++
		}
		if b.Before(c.Now) || b.After(rangeEnd) {
			outsideRange++
		}
	}
	verdict := VerdictOK
	report := func(name string, expected int, label string) {
		st, ok := c.status(name)
		if !ok {
			f.Details = append(f.Details, name+": 호출 안 됨")
			verdict = VerdictUnknown
			return
		}
		items, isArr := c.array(name)
		switch {
		case st != http.StatusOK:
			f.Details = append(f.Details, fmt.Sprintf("%s: status %d → 파라미터 거부", name, st))
			verdict = VerdictDiffers
		case !isArr:
			f.Details = append(f.Details, fmt.Sprintf("%s: 배열이 아닌 응답", name))
			verdict = VerdictUnknown
		case len(items) == expected && expected != len(plain):
			f.Details = append(f.Details, fmt.Sprintf("%s: %d개 (기대 %d개) → %s 적용됨", name, len(items), expected, label))
		case len(items) == len(plain) && expected == len(plain):
			f.Details = append(f.Details, fmt.Sprintf("%s: %d개, plain 과 같고 걸러질 항목도 없어 적용/무시 구분 불가", name, len(items)))
			if verdict == VerdictOK {
				verdict = VerdictUnknown
			}
		default:
			f.Details = append(f.Details, fmt.Sprintf("%s: %d개 (plain %d개, 기대 %d개) → 무시되거나 다른 의미", name, len(items), len(plain), expected))
			verdict = VerdictDiffers
		}
	}
	report("slots_range", len(plain)-outsideRange, "range[begin_at]")
	report("slots_future", future, "filter[future]")
	f.Verdict = verdict
	switch verdict {
	case VerdictOK:
		f.Summary = "두 파라미터 모두 서버에서 적용된다"
	case VerdictDiffers:
		f.Summary = "일부 파라미터가 거부되거나 무시된다 — 동기화는 전체를 받아 클라이언트에서 창을 자를 것"
	default:
		f.Summary = "이 캡처로는 적용 여부를 가릴 수 없다(과거 슬롯이 없거나 응답 동일)"
	}
	return f
}

func rangeEndFromURL(u string) (time.Time, bool) {
	pu, err := url.Parse(u)
	if err != nil {
		return time.Time{}, false
	}
	parts := strings.SplitN(pu.Query().Get("range[begin_at]"), ",", 2)
	if len(parts) != 2 {
		return time.Time{}, false
	}
	t, err := time.Parse(time.RFC3339, parts[1])
	return t, err == nil
}

// ---------------------------------------------------------------- 6. /v2/me fields

func checkMeFields(c *Capture) Finding {
	f := Finding{ID: 6, Title: "/v2/me 에 projects_users[].project 와 campus[].time_zone 이 있는지"}
	me, ok := c.object("me")
	if !ok {
		f.Verdict = VerdictUnknown
		f.Summary = "/v2/me 를 읽지 못함"
		return f
	}
	var missing []string
	pus := asSlice(me["projects_users"])
	if pus == nil {
		missing = append(missing, "projects_users")
	} else {
		f.Details = append(f.Details, fmt.Sprintf("projects_users: %d개", len(pus)))
		if len(pus) > 0 {
			for _, p := range []string{"project.id", "project.name", "project.slug"} {
				if !has(pus[0], p) {
					missing = append(missing, "projects_users[0]."+p)
				}
			}
		}
	}
	campuses := asSlice(me["campus"])
	if campuses == nil {
		missing = append(missing, "campus")
	} else {
		for i, cp := range campuses {
			f.Details = append(f.Details, fmt.Sprintf("campus[%d]: id=%v name=%s time_zone=%s language=%s",
				i, get(cp, "id"), asString(get(cp, "name")), asString(get(cp, "time_zone")), asString(get(cp, "language.identifier"))))
			if !has(cp, "time_zone") {
				missing = append(missing, fmt.Sprintf("campus[%d].time_zone", i))
			}
			if !has(cp, "language.identifier") {
				f.Details = append(f.Details, fmt.Sprintf("campus[%d].language.identifier 없음 → locale 기본값 en 사용", i))
			}
		}
	}
	for _, p := range []string{"id", "login", "displayname", "image.link"} {
		if !has(me, p) {
			missing = append(missing, p)
		}
	}
	if len(missing) == 0 {
		f.Verdict = VerdictOK
		f.Summary = "가입 시 필요한 필드가 모두 있다 (projects 선적재, timezone 초기화 가능)"
	} else {
		f.Verdict = VerdictDiffers
		f.Summary = "빠진 필드: " + strings.Join(missing, ", ")
	}
	return f
}

// ---------------------------------------------------------------- 7. refresh token

func checkRefresh(c *Capture) Finding {
	f := Finding{ID: 7, Title: "refresh_token 발급·갱신 동작"}
	f.Details = append(f.Details, fmt.Sprintf("최초 토큰: expires_in=%d scope=%q refresh_token=%v (token/info scopes: %s)", c.Token.ExpiresIn, c.Token.Scope, c.Token.HasRefreshToken, strings.Join(c.tokenScopes(), ",")))
	if !c.Token.HasRefreshToken {
		f.Verdict = VerdictDiffers
		f.Summary = "refresh_token 이 내려오지 않는다 — 2시간마다 재로그인이 필요하므로 intra_tokens.refresh_token_enc 를 nullable 로"
		return f
	}
	r := c.Refresh
	if r == nil || !r.Attempted {
		f.Verdict = VerdictUnknown
		f.Summary = "refresh 를 시도하지 않았다 (-skip-refresh)"
		return f
	}
	if r.Error != "" {
		f.Verdict = VerdictDiffers
		f.Summary = "refresh 실패: " + r.Error
		return f
	}
	f.Details = append(f.Details,
		fmt.Sprintf("refresh 후: expires_in=%d 새 refresh_token=%v, 새 토큰 /oauth/token/info=%d, 옛 토큰=%d", r.ExpiresIn, r.HasRefreshToken, r.NewTokenStatus, r.OldTokenStatus))
	switch {
	case r.NewTokenStatus == http.StatusOK && r.OldTokenStatus == http.StatusUnauthorized:
		f.Verdict = VerdictOK
		f.Summary = "갱신되고 옛 액세스 토큰은 즉시 무효 → 갱신 직후 DB 저장을 같은 트랜잭션에서"
	case r.NewTokenStatus == http.StatusOK:
		f.Verdict = VerdictOK
		f.Summary = "갱신된다; 옛 액세스 토큰은 만료까지 유효"
	default:
		f.Verdict = VerdictDiffers
		f.Summary = "갱신 응답은 200 이었지만 새 토큰으로 호출이 실패했다"
	}
	if r.HasRefreshToken {
		f.Details = append(f.Details, "리프레시 토큰이 회전한다 → 매 갱신마다 refresh_token_enc 도 갱신 저장")
	}
	return f
}

// ---------------------------------------------------------------- 8. rate-limit headers

var rateHeaderRe = regexp.MustCompile(`(?i)ratelimit|rate-limit|retry-after|x-application|x-secondly|x-hourly`)

func checkRateLimitHeaders(c *Capture) Finding {
	f := Finding{ID: 8, Title: "레이트 리밋·페이지네이션 응답 헤더"}
	seen := map[string]string{}
	pagination := map[string]string{}
	for _, r := range c.Responses {
		for k, v := range r.Headers {
			if rateHeaderRe.MatchString(k) {
				if _, ok := seen[k]; !ok {
					seen[k] = strings.Join(v, ",")
				}
			}
			switch strings.ToLower(k) {
			case "x-total", "x-per-page", "x-page", "link":
				if _, ok := pagination[k]; !ok {
					pagination[k] = truncate(strings.Join(v, ","), 80)
				}
			}
		}
	}
	keys := make([]string, 0, len(seen))
	for k := range seen {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		f.Details = append(f.Details, fmt.Sprintf("%s: %s", k, seen[k]))
	}
	pk := make([]string, 0, len(pagination))
	for k := range pagination {
		pk = append(pk, k)
	}
	sort.Strings(pk)
	for _, k := range pk {
		f.Details = append(f.Details, fmt.Sprintf("(pagination) %s: %s", k, pagination[k]))
	}
	if len(seen) > 0 {
		f.Verdict = VerdictOK
		f.Summary = "레이트 리밋 헤더가 있다 → 토큰 버킷을 헤더 값으로 보정 가능"
	} else {
		f.Verdict = VerdictUnknown
		f.Summary = "레이트 리밋 관련 헤더가 없다 → 클라이언트 측 카운팅(2/s, 1200/h)에만 의존"
	}
	return f
}

// ---------------------------------------------------------------- 9. schema fields

var expectedScaleTeamFields = []string{
	"id", "scale_id", "begin_at", "filled_at", "final_mark", "created_at", "updated_at",
	"flag.name", "scale.duration", "scale.correction_number",
	"team.id", "team.name", "team.project_id", "team.status", "team.users",
	"corrector", "correcteds", "truant",
}

func checkSchemaFields(c *Capture) Finding {
	f := Finding{ID: 9, Title: "scale_team 객체에 스키마가 기대하는 필드가 있는지"}
	teams := c.scaleTeams()
	if len(teams) == 0 {
		f.Verdict = VerdictUnknown
		f.Summary = "scale_team 응답이 없다" + c.scopeHint()
		return f
	}
	ids := make([]int64, 0, len(teams))
	for id := range teams {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	var missing []string
	for _, p := range expectedScaleTeamFields {
		present := 0
		kinds := map[string]int{}
		for _, id := range ids {
			if has(teams[id], p) {
				present++
				k := kindOf(get(teams[id], p))
				if p == "team.name" && k != "null" {
					k = "string" // "<login>'s group": never put logins in the report
				}
				kinds[k]++
			}
		}
		kindList := make([]string, 0, len(kinds))
		for k, n := range kinds {
			kindList = append(kindList, fmt.Sprintf("%s×%d", k, n))
		}
		sort.Strings(kindList)
		f.Details = append(f.Details, fmt.Sprintf("%-24s %d/%d  %s", p, present, len(ids), strings.Join(kindList, " ")))
		if present < len(ids) {
			missing = append(missing, fmt.Sprintf("%s (%d/%d)", p, present, len(ids)))
		}
	}
	if len(missing) == 0 {
		f.Verdict = VerdictOK
		f.Summary = fmt.Sprintf("scale_team %d개 모두에 기대 필드 %d개가 있다", len(ids), len(expectedScaleTeamFields))
	} else {
		f.Verdict = VerdictDiffers
		f.Summary = "일부 객체에 없는 필드: " + strings.Join(missing, ", ")
	}
	return f
}

// ---------------------------------------------------------------- 10. rescheduling

func checkRescheduling(c *Capture) Finding {
	return Finding{
		ID: 10, Title: "예약을 옮길 때 같은 scale_team id 의 begin_at 이 바뀌는지",
		Verdict: VerdictManual,
		Summary: "프로브로는 알 수 없다. 인트라에서 예약을 취소·재예약한 뒤 -from 없이 다시 실행해 id 가 바뀌는지 raw/scale_teams_future.json 을 비교",
	}
}

// ---------------------------------------------------------------- 11. which endpoint returns past evaluations

func checkPastEvaluationSources(c *Capture) Finding {
	f := Finding{ID: 11, Title: "지난 평가를 돌려주는 엔드포인트 탐색"}
	variants := []struct{ name, label string }{
		{"scale_teams_all", "/v2/me/scale_teams (파라미터 없음)"},
		{"scale_teams_range", "/v2/me/scale_teams?range[begin_at]=1년"},
		{"users_scale_teams", "/v2/users/:id/scale_teams?range[begin_at]=지난 1년~앞 30일"},
		{"users_scale_teams_as_corrector", "/v2/users/:id/scale_teams/as_corrector?range=같은 창"},
		{"users_scale_teams_as_corrected", "/v2/users/:id/scale_teams/as_corrected?range=같은 창"},
	}
	found := ""
	for _, v := range variants {
		r, ok := c.Responses[v.name]
		if !ok {
			f.Details = append(f.Details, v.label+": 호출 안 됨")
			continue
		}
		items, isArr := c.array(v.name)
		total := r.Headers.Get("X-Total")
		switch {
		case r.Status != http.StatusOK:
			f.Details = append(f.Details, fmt.Sprintf("%s: status %d — %s", v.label, r.Status, c.bodySnippet(v.name)))
		case !isArr:
			f.Details = append(f.Details, fmt.Sprintf("%s: 배열이 아닌 응답", v.label))
		default:
			f.Details = append(f.Details, fmt.Sprintf("%s: %d개 (X-Total=%s, %d페이지)", v.label, len(items), total, r.Pages))
			if len(items) > 0 && found == "" {
				found = v.label
			}
		}
	}
	if r, ok := c.Responses["scale_team_by_id"]; ok {
		one, isObj := c.object("scale_team_by_id")
		switch {
		case r.Status != http.StatusOK:
			f.Details = append(f.Details, fmt.Sprintf("/v2/scale_teams/:id (슬롯에 박힌 지난 평가 id): status %d — %s", r.Status, c.bodySnippet("scale_team_by_id")))
		case !isObj:
			f.Details = append(f.Details, "/v2/scale_teams/:id: 객체가 아닌 응답")
		default:
			id, _ := idOf(one)
			f.Details = append(f.Details, fmt.Sprintf("/v2/scale_teams/%d: 200, scale.duration=%v, team.id=%v, corrector=%s, correcteds=%s, filled_at=%v",
				id, get(one, "scale.duration"), get(one, "team.id"), kindOf(get(one, "corrector")), kindOf(get(one, "correcteds")), get(one, "filled_at")))
			if found == "" {
				found = "/v2/scale_teams/:id"
			}
		}
	} else {
		f.Details = append(f.Details, "/v2/scale_teams/:id: 슬롯에 박힌 지난 평가가 없어 호출 안 함")
	}
	if found == "" {
		f.Verdict = VerdictUnknown
		f.Summary = "지난 평가를 돌려주는 엔드포인트를 찾지 못했다 — /v2/me/scale_teams 계열은 예정된(미완료) 평가만 주는 것으로 보인다"
	} else {
		f.Verdict = VerdictOK
		f.Summary = "지난 평가는 " + found + " 에서 받을 수 있다 — 2·3·4·9번 판정에 사용"
	}
	return f
}

// ---------------------------------------------------------------- report

func writeReport(dir string, findings []Finding) error {
	var b strings.Builder
	fmt.Fprintf(&b, "# intra-probe report\n\n생성: %s\n\n", time.Now().UTC().Format(time.RFC3339))
	fmt.Fprintf(&b, "| # | 판정 | 항목 | 요약 |\n|---|---|---|---|\n")
	for _, f := range findings {
		fmt.Fprintf(&b, "| %s | %s | %s | %s |\n", f.label(), f.Verdict, f.Title, f.Summary)
	}
	b.WriteString("\n")
	for _, f := range findings {
		fmt.Fprintf(&b, "## %s. %s — %s\n\n%s\n\n", f.label(), f.Title, f.Verdict, f.Summary)
		for _, d := range f.Details {
			fmt.Fprintf(&b, "- %s\n", d)
		}
		b.WriteString("\n")
	}
	b.WriteString("원본 응답은 raw/ 아래에 있다. 다른 사람의 로그인이 들어 있으니 저장소에 커밋하지 말 것. 이 보고서에는 로그인을 적지 않는다.\n")
	fmt.Print(b.String())
	return writeFile(dir, "report.md", []byte(b.String()))
}
