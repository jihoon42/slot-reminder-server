package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"time"
)

// Exploration calls (report items 12–14). They never touch the sync code:
// the point is to learn whether the API can tell us (12) which project an
// upcoming evaluation is for when the team is hidden, (13) which campus
// events the user subscribed to, and (14) which exams exist / are booked.
//
// Responses are stored under dynamic names (scale_<id>, evaluation_<id>,
// project_scales_<id>, event_<id>) next to the fixed ones; the checks find
// them by prefix.

const (
	eventsPastDays   = 7
	eventsFutureDays = 60
)

func collectExploration(ctx context.Context, c *client, capt *Capture, now time.Time) error {
	meID, _ := capt.myID()

	// 12. scale → project
	fmt.Println("Exploring scale → project (item 12):")
	for _, sid := range capt.futureScaleIDs() {
		r, err := c.get(ctx, fmt.Sprintf("scale_%d", sid.scale), fmt.Sprintf("/v2/scales/%d", sid.scale), nil)
		if err != nil {
			return fmt.Errorf("scale %d: %w", sid.scale, err)
		}
		capt.Responses[r.Name] = r
		if sid.evaluation == 0 {
			continue
		}
		r, err = c.get(ctx, fmt.Sprintf("evaluation_%d", sid.evaluation), fmt.Sprintf("/v2/evaluations/%d", sid.evaluation), nil)
		if err != nil {
			return fmt.Errorf("evaluation %d: %w", sid.evaluation, err)
		}
		capt.Responses[r.Name] = r
	}
	for _, pid := range capt.myProjectIDs() {
		r, err := c.get(ctx, fmt.Sprintf("project_scales_%d", pid), fmt.Sprintf("/v2/projects/%d/scales", pid), nil)
		if err != nil {
			return fmt.Errorf("project %d scales: %w", pid, err)
		}
		capt.Responses[r.Name] = r
		if r.Status == http.StatusUnauthorized || r.Status == http.StatusForbidden {
			fmt.Printf("  project scales: %d on the first project — not trying the other projects\n", r.Status)
			break
		}
	}

	// 13. events
	fmt.Println("Exploring events (item 13):")
	eventsRange := now.Add(-eventsPastDays*24*time.Hour).Format(time.RFC3339) + "," + now.Add(eventsFutureDays*24*time.Hour).Format(time.RFC3339)
	if meID != 0 {
		r, err := c.getPaged(ctx, "users_events", fmt.Sprintf("/v2/users/%d/events", meID), url.Values{"range[begin_at]": {eventsRange}})
		if err != nil {
			return fmt.Errorf("users_events: %w", err)
		}
		capt.Responses[r.Name] = r
	}
	r, err := c.getPaged(ctx, "me_events", "/v2/me/events", url.Values{"range[begin_at]": {eventsRange}})
	if err != nil {
		return fmt.Errorf("me_events: %w", err)
	}
	capt.Responses[r.Name] = r
	if eid := capt.firstEventID(); eid != 0 {
		r, err := c.get(ctx, fmt.Sprintf("event_%d", eid), fmt.Sprintf("/v2/events/%d", eid), nil)
		if err != nil {
			return fmt.Errorf("event %d: %w", eid, err)
		}
		capt.Responses[r.Name] = r
	}

	// 14. exams
	fmt.Println("Exploring exams (item 14):")
	if meID != 0 {
		r, err := c.getPaged(ctx, "users_exams", fmt.Sprintf("/v2/users/%d/exams", meID), nil)
		if err != nil {
			return fmt.Errorf("users_exams: %w", err)
		}
		capt.Responses[r.Name] = r
	}
	if campusID := capt.primaryCampusID(); campusID != 0 {
		q := url.Values{
			"filter[campus_id]": {fmt.Sprint(campusID)},
			"range[begin_at]":   {now.Format(time.RFC3339) + "," + now.Add(eventsFutureDays*24*time.Hour).Format(time.RFC3339)},
		}
		r, err := c.getPaged(ctx, "campus_exams", "/v2/exams", q)
		if err != nil {
			return fmt.Errorf("campus_exams: %w", err)
		}
		capt.Responses[r.Name] = r
	}
	return nil
}

// ---------------------------------------------------------------- capture helpers

type scaleRef struct {
	scale, evaluation int64
	name              string
}

// futureScaleIDs lists the distinct scales of the upcoming evaluations, sorted by scale id.
func (c *Capture) futureScaleIDs() []scaleRef {
	items, ok := c.array("scale_teams_future")
	if !ok {
		return nil
	}
	seen := map[int64]scaleRef{}
	for _, st := range items {
		sid, ok := idOf(get(st, "scale"))
		if !ok {
			if f, ok2 := asNumber(get(st, "scale_id")); ok2 {
				sid = int64(f)
			} else {
				continue
			}
		}
		ref := scaleRef{scale: sid, name: asString(get(st, "scale.name"))}
		if f, ok := asNumber(get(st, "scale.evaluation_id")); ok {
			ref.evaluation = int64(f)
		}
		seen[sid] = ref
	}
	out := make([]scaleRef, 0, len(seen))
	for _, r := range seen {
		out = append(out, r)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].scale < out[j].scale })
	return out
}

// myProjectIDs lists the project ids of /v2/me projects_users, sorted.
func (c *Capture) myProjectIDs() []int64 {
	m := c.myProjects()
	out := make([]int64, 0, len(m))
	for id := range m {
		out = append(out, id)
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}

// myProjects maps project id → slug from /v2/me.
func (c *Capture) myProjects() map[int64]string {
	out := map[int64]string{}
	me, ok := c.object("me")
	if !ok {
		return out
	}
	for _, pu := range asSlice(me["projects_users"]) {
		if id, ok := idOf(get(pu, "project")); ok {
			out[id] = asString(get(pu, "project.slug"))
		}
	}
	return out
}

func (c *Capture) primaryCampusID() int64 {
	me, ok := c.object("me")
	if !ok {
		return 0
	}
	for _, cu := range asSlice(me["campus_users"]) {
		if b, _ := get(cu, "is_primary").(bool); b {
			if f, ok := asNumber(get(cu, "campus_id")); ok {
				return int64(f)
			}
		}
	}
	if cs := asSlice(me["campus"]); len(cs) > 0 {
		if id, ok := idOf(cs[0]); ok {
			return id
		}
	}
	return 0
}

func (c *Capture) firstEventID() int64 {
	for _, name := range []string{"users_events", "me_events"} {
		items, ok := c.array(name)
		if !ok || len(items) == 0 {
			continue
		}
		if id, ok := idOf(items[0]); ok {
			return id
		}
	}
	return 0
}

// responsesWithPrefix returns the dynamic responses whose name starts with
// prefix, sorted by name so the report is stable.
func (c *Capture) responsesWithPrefix(prefix string) []*Response {
	var out []*Response
	for name, r := range c.Responses {
		if strings.HasPrefix(name, prefix) {
			out = append(out, r)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

func decodeAny(r *Response) any {
	var v any
	if r == nil || json.Unmarshal(r.Body, &v) != nil {
		return nil
	}
	return v
}

func sortedKeys(m map[string]any) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// projectKeys returns "key=value" for the top-level keys that look like they
// point at a project (project, project_id, projects, project_gitlab_path, …).
// Values are compacted and truncated; they never contain user objects.
func projectKeys(m map[string]any) []string {
	var out []string
	for _, k := range sortedKeys(m) {
		if !strings.Contains(strings.ToLower(k), "project") {
			continue
		}
		b, _ := json.Marshal(m[k])
		out = append(out, k+"="+truncate(string(b), 160))
	}
	return out
}

// keyList renders the top-level keys of the first object in a response
// (object or array) — "(없음)" for an empty array.
func keyList(v any) string {
	switch t := v.(type) {
	case map[string]any:
		return strings.Join(sortedKeys(t), ", ")
	case []any:
		if len(t) == 0 {
			return "(빈 배열)"
		}
		return keyList(t[0])
	}
	return "(객체 아님)"
}

func statusLine(c *Capture, name string) (string, bool) {
	r, ok := c.Responses[name]
	if !ok {
		return "호출 안 됨", false
	}
	if r.Status != http.StatusOK {
		return fmt.Sprintf("status %d — %s", r.Status, c.bodySnippet(name)), false
	}
	return "200", true
}

// ---------------------------------------------------------------- 12. scale → project

// scaleByIDRe matches the dynamic scale_<id> responses (not scale_teams_*).
var scaleByIDRe = regexp.MustCompile(`^scale_[0-9]+$`)

func checkScaleProject(c *Capture) Finding {
	f := Finding{ID: 12, Title: "예정 평가의 scale.id 로 프로젝트를 알아낼 수 있는지"}
	future := c.futureScaleIDs()
	projects := c.myProjects()

	if len(future) == 0 {
		f.Details = append(f.Details, "예정 평가(scale_teams_future)가 없어 scale.id 를 뽑지 못함")
	}
	for _, s := range future {
		f.Details = append(f.Details, fmt.Sprintf("예정 평가 scale %d (name=%q, evaluation_id=%d)", s.scale, s.name, s.evaluation))
	}

	// (a) single-object endpoints
	directHit := map[int64]bool{}
	for _, s := range future {
		for _, ep := range []struct{ name, label string }{
			{fmt.Sprintf("scale_%d", s.scale), fmt.Sprintf("/v2/scales/%d", s.scale)},
			{fmt.Sprintf("evaluation_%d", s.evaluation), fmt.Sprintf("/v2/evaluations/%d", s.evaluation)},
		} {
			if s.evaluation == 0 && strings.HasPrefix(ep.name, "evaluation_") {
				f.Details = append(f.Details, fmt.Sprintf("scale %d: evaluation_id 없음 → /v2/evaluations/:id 호출 안 함", s.scale))
				continue
			}
			line, ok := statusLine(c, ep.name)
			if !ok {
				f.Details = append(f.Details, ep.label+": "+line)
				continue
			}
			obj := asMap(decodeAny(c.Responses[ep.name]))
			f.Details = append(f.Details, fmt.Sprintf("%s: 200, keys: %s", ep.label, keyList(obj)))
			if pk := projectKeys(obj); len(pk) > 0 {
				directHit[s.scale] = true
				f.Details = append(f.Details, fmt.Sprintf("%s: 프로젝트 키 %s", ep.label, strings.Join(pk, "; ")))
			}
		}
	}

	// (b) /v2/projects/:id/scales over all my projects
	scaleToProjects := map[int64][]int64{}
	listed, denied, failed := 0, 0, 0
	for _, r := range c.responsesWithPrefix("project_scales_") {
		var pid int64
		fmt.Sscanf(strings.TrimPrefix(r.Name, "project_scales_"), "%d", &pid)
		switch {
		case r.Status == http.StatusUnauthorized || r.Status == http.StatusForbidden:
			denied++
		case r.Status != http.StatusOK:
			failed++
			f.Details = append(f.Details, fmt.Sprintf("/v2/projects/%d/scales: status %d — %s", pid, r.Status, c.bodySnippet(r.Name)))
		default:
			listed++
			for _, sc := range asSlice(decodeAny(r)) {
				if sid, ok := idOf(sc); ok {
					scaleToProjects[sid] = append(scaleToProjects[sid], pid)
				}
			}
		}
	}
	switch {
	case listed+denied+failed == 0:
		f.Details = append(f.Details, "/v2/projects/:id/scales: 호출 안 됨")
	default:
		f.Details = append(f.Details, fmt.Sprintf("/v2/projects/:id/scales: 프로젝트 %d개 중 200 %d개, 401/403 %d개, 기타 %d개 (내 프로젝트 %d개); scale 총 %d개 수집",
			listed+denied+failed, listed, denied, failed, len(projects), len(scaleToProjects)))
	}
	listHit := map[int64]bool{}
	for _, s := range future {
		switch {
		case denied > 0 && listed == 0:
			f.Details = append(f.Details, fmt.Sprintf("scale %d → 403 (프로젝트 scale 목록을 읽을 수 없음)", s.scale))
		case listed == 0:
			f.Details = append(f.Details, fmt.Sprintf("scale %d → 판정 불가 (프로젝트 scale 목록 없음)", s.scale))
		case len(scaleToProjects[s.scale]) == 0:
			f.Details = append(f.Details, fmt.Sprintf("scale %d → 어느 프로젝트에도 없음", s.scale))
		default:
			listHit[s.scale] = true
			var slugs []string
			for _, pid := range scaleToProjects[s.scale] {
				slugs = append(slugs, fmt.Sprintf("%s(%d)", projects[pid], pid))
			}
			f.Details = append(f.Details, fmt.Sprintf("scale %d → %s", s.scale, strings.Join(slugs, ", ")))
		}
	}

	// (c) harvest (scale.id, team.project_id) pairs from completed evaluations
	harvest := map[int64]map[int64]bool{}
	for _, st := range c.scaleTeams() {
		sid, ok := idOf(get(st, "scale"))
		if !ok {
			continue
		}
		pf, ok := asNumber(get(st, "team.project_id"))
		if !ok {
			continue
		}
		if harvest[sid] == nil {
			harvest[sid] = map[int64]bool{}
		}
		harvest[sid][int64(pf)] = true
	}
	pairs := 0
	for _, ps := range harvest {
		pairs += len(ps)
	}
	harvestHit := map[int64]bool{}
	f.Details = append(f.Details, fmt.Sprintf("완료 객체에서 수확 가능한 (scale.id, team.project_id) 대응: scale %d개 / 쌍 %d개", len(harvest), pairs))
	for _, s := range future {
		if ps := harvest[s.scale]; len(ps) > 0 {
			harvestHit[s.scale] = true
			var names []string
			for pid := range ps {
				names = append(names, fmt.Sprintf("%s(%d)", projects[pid], pid))
			}
			sort.Strings(names)
			f.Details = append(f.Details, fmt.Sprintf("scale %d: 완료 객체에 있음 → %s", s.scale, strings.Join(names, ", ")))
		} else {
			f.Details = append(f.Details, fmt.Sprintf("scale %d: 완료 객체에 없음 (처음 보는 scale 은 수확으로는 모른다)", s.scale))
		}
	}
	// cross-check (b) against (c): do the lists agree with the pairs we already know?
	if listed > 0 && pairs > 0 {
		agree, disagree := 0, 0
		for sid, ps := range harvest {
			for pid := range ps {
				found := false
				for _, lp := range scaleToProjects[sid] {
					if lp == pid {
						found = true
					}
				}
				if found {
					agree++
				} else {
					disagree++
				}
			}
		}
		f.Details = append(f.Details, fmt.Sprintf("교차 검증: 수확한 쌍 %d개 중 프로젝트 scale 목록과 일치 %d개, 불일치 %d개", pairs, agree, disagree))
	}

	resolved := 0
	for _, s := range future {
		if directHit[s.scale] || listHit[s.scale] || harvestHit[s.scale] {
			resolved++
		}
	}
	explored := listed+denied+failed > 0
	for name := range c.Responses {
		if scaleByIDRe.MatchString(name) {
			explored = true
		}
	}
	switch {
	case len(future) == 0:
		f.Verdict = VerdictUnknown
		f.Summary = "예정 평가가 없어 판정 불가 — 엔드포인트 상태만 기록" + c.scopeHint()
	case !explored && resolved == 0:
		f.Verdict = VerdictUnknown
		f.Summary = "이 캡처에는 탐색 호출(/v2/scales, /v2/projects/:id/scales)이 없다 — 수확으로도 모르는 scale 이라 판정 불가"
	case resolved == len(future):
		var routes []string
		if len(directHit) > 0 {
			routes = append(routes, "/v2/scales·/v2/evaluations 단건에 프로젝트 키")
		}
		if len(listHit) > 0 {
			routes = append(routes, "/v2/projects/:id/scales 목록")
		}
		if len(harvestHit) > 0 {
			routes = append(routes, "완료 객체 수확")
		}
		f.Verdict = VerdictOK
		f.Summary = fmt.Sprintf("예정 scale %d개 모두 프로젝트를 알 수 있다 — 경로: %s", len(future), strings.Join(routes, ", "))
	case resolved > 0:
		f.Verdict = VerdictDiffers
		f.Summary = fmt.Sprintf("예정 scale %d개 중 %d개만 프로젝트를 알 수 있다", len(future), resolved)
	default:
		f.Verdict = VerdictDiffers
		f.Summary = "어느 경로로도 예정 평가의 프로젝트를 알 수 없다 — 시작 전까지는 scale.name 만 보여 준다"
	}
	return f
}

// ---------------------------------------------------------------- 13. events

func checkEvents(c *Capture) Finding {
	f := Finding{ID: 13, Title: "구독한 42 이벤트를 API 로 받을 수 있는지"}
	ok13 := false
	for _, ep := range []struct{ name, label string }{
		{"users_events", "/v2/users/:id/events?range[begin_at]=-7d,+60d"},
		{"me_events", "/v2/me/events?range[begin_at]=-7d,+60d"},
	} {
		line, ok := statusLine(c, ep.name)
		if !ok {
			f.Details = append(f.Details, ep.label+": "+line)
			continue
		}
		items := asSlice(decodeAny(c.Responses[ep.name]))
		if ep.name == "users_events" {
			ok13 = true
		}
		f.Details = append(f.Details, fmt.Sprintf("%s: 200, %d개 (X-Total=%s)", ep.label, len(items), c.Responses[ep.name].Headers.Get("X-Total")))
		if len(items) == 0 {
			continue
		}
		f.Details = append(f.Details, fmt.Sprintf("%s keys: %s", ep.label, keyList(items)))
		kinds := map[string]int{}
		withBegin, withEnd := 0, 0
		var names []string
		for _, it := range items {
			kinds[asString(get(it, "kind"))]++
			if _, ok := parseTime(get(it, "begin_at")); ok {
				withBegin++
			}
			if _, ok := parseTime(get(it, "end_at")); ok {
				withEnd++
			}
			if len(names) < 30 {
				names = append(names, truncate(asString(get(it, "name")), 60))
			}
		}
		var kl []string
		for k, n := range kinds {
			kl = append(kl, fmt.Sprintf("%s×%d", k, n))
		}
		sort.Strings(kl)
		f.Details = append(f.Details, fmt.Sprintf("%s kind: %s; begin_at %d/%d, end_at %d/%d", ep.label, strings.Join(kl, " "), withBegin, len(items), withEnd, len(items)))
		f.Details = append(f.Details, fmt.Sprintf("%s 이름: %s", ep.label, strings.Join(names, " | ")))
	}
	if evs := c.responsesWithPrefix("event_"); len(evs) > 0 {
		r := evs[0]
		if r.Status == http.StatusOK {
			f.Details = append(f.Details, fmt.Sprintf("/v2/events/%s: 200, keys: %s", strings.TrimPrefix(r.Name, "event_"), keyList(decodeAny(r))))
		} else {
			f.Details = append(f.Details, fmt.Sprintf("/v2/events/%s: status %d — %s", strings.TrimPrefix(r.Name, "event_"), r.Status, c.bodySnippet(r.Name)))
		}
	} else {
		f.Details = append(f.Details, "/v2/events/:id: 이벤트가 없어 호출 안 함")
	}
	switch {
	case ok13:
		f.Verdict = VerdictOK
		f.Summary = "/v2/users/:id/events 로 구독 이벤트를 받을 수 있다"
	case len(f.Details) == 0 || strings.HasSuffix(f.Details[0], "호출 안 됨"):
		f.Verdict = VerdictUnknown
		f.Summary = "이벤트 엔드포인트를 호출하지 않았다"
	default:
		f.Verdict = VerdictDiffers
		f.Summary = "/v2/users/:id/events 를 읽을 수 없다 — 이벤트 미러는 보류"
	}
	return f
}

// ---------------------------------------------------------------- 14. exams

func checkExams(c *Capture) Finding {
	f := Finding{ID: 14, Title: "시험(exam) 일정과 구독 여부를 API 로 받을 수 있는지"}
	userIDs := map[int64]bool{}
	okUser := false
	for _, ep := range []struct{ name, label string }{
		{"users_exams", "/v2/users/:id/exams"},
		{"campus_exams", "/v2/exams?filter[campus_id]=<primary>&range[begin_at]=now,+60d"},
	} {
		line, ok := statusLine(c, ep.name)
		if !ok {
			f.Details = append(f.Details, ep.label+": "+line)
			continue
		}
		items := asSlice(decodeAny(c.Responses[ep.name]))
		f.Details = append(f.Details, fmt.Sprintf("%s: 200, %d개 (X-Total=%s)", ep.label, len(items), c.Responses[ep.name].Headers.Get("X-Total")))
		if ep.name == "users_exams" {
			okUser = true
		}
		if len(items) == 0 {
			continue
		}
		f.Details = append(f.Details, fmt.Sprintf("%s keys: %s", ep.label, keyList(items)))
		var subKeys []string
		for _, k := range sortedKeys(asMap(items[0])) {
			lk := strings.ToLower(k)
			if strings.Contains(lk, "subscri") || strings.Contains(lk, "user") || strings.Contains(lk, "register") {
				subKeys = append(subKeys, k)
			}
		}
		if len(subKeys) > 0 {
			f.Details = append(f.Details, fmt.Sprintf("%s 구독 관련 키: %s", ep.label, strings.Join(subKeys, ", ")))
		} else {
			f.Details = append(f.Details, ep.label+" 구독 관련 키 없음")
		}
		var names []string
		for i, it := range items {
			id, _ := idOf(it)
			if ep.name == "users_exams" {
				userIDs[id] = true
			}
			if i < 20 {
				names = append(names, fmt.Sprintf("%d %s @%s", id, truncate(asString(get(it, "name")), 40), asString(get(it, "begin_at"))))
			}
		}
		f.Details = append(f.Details, fmt.Sprintf("%s 목록: %s", ep.label, strings.Join(names, " | ")))
	}
	if campus, ok := c.array("campus_exams"); ok && len(userIDs) > 0 {
		both := 0
		for _, it := range campus {
			if id, ok := idOf(it); ok && userIDs[id] {
				both++
			}
		}
		f.Details = append(f.Details, fmt.Sprintf("캠퍼스 시험 %d개 중 내 목록에도 있는 것 %d개 → users/:id/exams 가 구독(또는 응시) 목록인지의 단서", len(campus), both))
	}
	switch {
	case okUser:
		f.Verdict = VerdictOK
		f.Summary = "/v2/users/:id/exams 를 읽을 수 있다 — 구독 여부는 상세 항목 참고"
	case len(f.Details) == 0 || strings.HasSuffix(f.Details[0], "호출 안 됨"):
		f.Verdict = VerdictUnknown
		f.Summary = "시험 엔드포인트를 호출하지 않았다"
	default:
		f.Verdict = VerdictDiffers
		f.Summary = "/v2/users/:id/exams 를 읽을 수 없다"
	}
	return f
}
