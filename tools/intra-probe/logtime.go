package main

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Item 16: logtime (read-only). The home tab wants "study time this month";
// the server can mirror either the per-day totals of
// /v2/users/:id/locations_stats or the sessions of /v2/users/:id/locations.
// This records what each returns, which calendar day the stats keys mean,
// whether the session in progress is already counted, and the month total
// to compare with the intra profile. A handful of calls, nothing written.

// statsValueRe matches the "HH:MM:SS.ffffff" values of locations_stats.
var statsValueRe = regexp.MustCompile(`^(\d+):(\d{2}):(\d{2})(?:\.(\d+))?$`)

const statsTolerance = 2 * time.Minute

func collectLogtime(ctx context.Context, c *client, capt *Capture, now time.Time) error {
	meID, ok := capt.myID()
	if !ok {
		return nil
	}
	loc := capt.campusLocation()
	today := now.In(loc)
	monthStart := time.Date(today.Year(), today.Month(), 1, 0, 0, 0, 0, loc)
	fmt.Println("Exploring logtime (item 16):")
	statsPath := fmt.Sprintf("/v2/users/%d/locations_stats", meID)
	month := url.Values{"begin_at": {monthStart.Format("2006-01-02")}, "end_at": {today.Format("2006-01-02")}}
	utc := url.Values{"begin_at": {monthStart.Format("2006-01-02")}, "end_at": {today.Format("2006-01-02")}, "time_zone": {"UTC"}}
	for _, s := range []struct {
		name string
		q    url.Values
	}{
		{"locations_stats_default", nil},
		{"locations_stats_month", month},
		{"locations_stats_utc", utc},
	} {
		r, err := c.get(ctx, s.name, statsPath, s.q)
		if err != nil {
			return fmt.Errorf("%s: %w", s.name, err)
		}
		capt.Responses[r.Name] = r
	}
	// Sessions from a day before the month starts, so a session that crosses
	// into the month is counted on the right day, up to tomorrow.
	q := url.Values{"range[begin_at]": {monthStart.Add(-24*time.Hour).UTC().Format(time.RFC3339) + "," + now.Add(24*time.Hour).Format(time.RFC3339)}}
	r, err := c.getPaged(ctx, "locations_month", fmt.Sprintf("/v2/users/%d/locations", meID), q)
	if err != nil {
		return fmt.Errorf("locations_month: %w", err)
	}
	capt.Responses[r.Name] = r
	return nil
}

// ---------------------------------------------------------------- pure helpers

type session struct {
	begin, end time.Time
	open       bool // end_at null: still logged in
}

func parseSessions(items []any) []session {
	var out []session
	for _, it := range items {
		b, ok := parseTime(get(it, "begin_at"))
		if !ok {
			continue
		}
		s := session{begin: b}
		if e, ok := parseTime(get(it, "end_at")); ok {
			s.end = e
		} else {
			s.open = true
		}
		out = append(out, s)
	}
	return out
}

// perDay splits sessions at local midnight in loc and sums them per calendar
// day (YYYY-MM-DD in loc). An open session runs until `until` when
// includeOpen is set and is skipped otherwise; nothing after `until` counts.
func perDay(sessions []session, loc *time.Location, until time.Time, includeOpen bool) map[string]time.Duration {
	out := map[string]time.Duration{}
	for _, s := range sessions {
		e := s.end
		if s.open {
			if !includeOpen {
				continue
			}
			e = until
		}
		if e.After(until) {
			e = until
		}
		for cur := s.begin; cur.Before(e); {
			d := cur.In(loc)
			dayEnd := time.Date(d.Year(), d.Month(), d.Day()+1, 0, 0, 0, 0, loc)
			seg := e
			if dayEnd.Before(seg) {
				seg = dayEnd
			}
			out[d.Format("2006-01-02")] += seg.Sub(cur)
			cur = seg
		}
	}
	return out
}

// parseStatValue reads "03:08:36.213806" (hours may exceed 24).
func parseStatValue(s string) (time.Duration, bool) {
	m := statsValueRe.FindStringSubmatch(strings.TrimSpace(s))
	if m == nil {
		return 0, false
	}
	h, _ := strconv.Atoi(m[1])
	mi, _ := strconv.Atoi(m[2])
	sec, _ := strconv.Atoi(m[3])
	d := time.Duration(h)*time.Hour + time.Duration(mi)*time.Minute + time.Duration(sec)*time.Second
	if m[4] != "" {
		frac, _ := strconv.ParseFloat("0."+m[4], 64)
		d += time.Duration(frac * float64(time.Second))
	}
	return d, true
}

// parseStats converts a locations_stats object; bad lists the values that are not HH:MM:SS.
func parseStats(m map[string]any) (vals map[string]time.Duration, bad []string) {
	vals = map[string]time.Duration{}
	for _, k := range sortedKeys(m) {
		d, ok := parseStatValue(asString(m[k]))
		if !ok {
			bad = append(bad, fmt.Sprintf("%s=%s", k, truncate(fmt.Sprint(m[k]), 40)))
			continue
		}
		vals[k] = d
	}
	return vals, bad
}

func fmtHours(d time.Duration) string {
	d = d.Round(time.Minute)
	return fmt.Sprintf("%dh %02dm", int(d.Hours()), int(d.Minutes())%60)
}

func within(a, b, tol time.Duration) bool {
	diff := a - b
	return diff <= tol && diff >= -tol
}

// matchDays counts the stats days whose value equals the per-day sum
// (±statsTolerance), leaving out `exclude` — the day still in progress, whose
// value also depends on whether the open session is counted.
func matchDays(stats, sums map[string]time.Duration, exclude string) (match, n int) {
	for day, v := range stats {
		if day == exclude {
			continue
		}
		n++
		if within(v, sums[day], statsTolerance) {
			match++
		}
	}
	return match, n
}

// fetchedAt is the server time of a response (its Date header), or fallback.
func fetchedAt(r *Response, fallback time.Time) time.Time {
	if r != nil {
		if t, err := http.ParseTime(r.Headers.Get("Date")); err == nil {
			return t
		}
	}
	return fallback
}

func yesNo(b bool) string {
	if b {
		return "있음"
	}
	return "없음"
}

// ---------------------------------------------------------------- 16. logtime

func checkLogtime(c *Capture) Finding {
	f := Finding{ID: 16, Title: "로그타임 — /v2/users/:id/locations_stats 와 /v2/users/:id/locations 중 무엇을 미러할지"}
	loc := c.campusLocation()
	type statsResp struct {
		vals map[string]time.Duration
		keys []string
	}
	stats := map[string]statsResp{}
	called, refused := false, []string{}
	for _, ep := range []struct{ name, label string }{
		{"locations_stats_default", "/v2/users/:id/locations_stats (파라미터 없음)"},
		{"locations_stats_month", "/v2/users/:id/locations_stats?begin_at=<이달 1일>&end_at=<오늘> (YYYY-MM-DD)"},
		{"locations_stats_utc", "같은 범위 + time_zone=UTC"},
	} {
		if _, ok := c.Responses[ep.name]; ok {
			called = true
		}
		line, ok := statusLine(c, ep.name)
		if !ok {
			f.Details = append(f.Details, ep.label+": "+line)
			if _, exists := c.Responses[ep.name]; exists && ep.name == "locations_stats_month" {
				refused = append(refused, "locations_stats "+line)
			}
			continue
		}
		v := decodeAny(c.Responses[ep.name])
		m := asMap(v)
		if m == nil {
			f.Details = append(f.Details, ep.label+": 200 이지만 객체가 아님 ("+keyList(v)+")")
			continue
		}
		vals, bad := parseStats(m)
		keys := sortedKeys(m)
		var total time.Duration
		for _, d := range vals {
			total += d
		}
		span := "(빈 객체)"
		if len(keys) > 0 {
			span = keys[0] + " … " + keys[len(keys)-1]
		}
		f.Details = append(f.Details, fmt.Sprintf("%s: 200, 날짜 키 %d개 %s, 값 형식 HH:MM:SS.ffffff %d/%d, 합계 %s",
			ep.label, len(keys), span, len(vals), len(m), fmtHours(total)))
		if len(bad) > 0 {
			f.Details = append(f.Details, ep.label+" 형식이 다른 값: "+strings.Join(bad, "; "))
		}
		stats[ep.name] = statsResp{vals: vals, keys: keys}
	}
	todayKey := c.Now.In(loc).Format("2006-01-02")
	if m, ok := stats["locations_stats_month"]; ok {
		var total time.Duration
		for _, d := range m.vals {
			total += d
		}
		_, hasToday := m.vals[todayKey]
		f.Details = append(f.Details, fmt.Sprintf("이달 합계 (1일~오늘): %s — 인트라 프로필의 이달 로그타임과 맞춰 볼 것; 오늘(%s) 키 %s", fmtHours(total), todayKey, yesNo(hasToday)))
		if u, ok := stats["locations_stats_utc"]; ok {
			changed := 0
			for day, v := range m.vals {
				if u.vals[day] != v {
					changed++
				}
			}
			for day := range u.vals {
				if _, ok := m.vals[day]; !ok {
					changed++
				}
			}
			if changed == 0 {
				f.Details = append(f.Details, "time_zone=UTC 를 줘도 키·값이 같다 → 파라미터가 무시되거나 기본이 이미 UTC")
			} else {
				f.Details = append(f.Details, fmt.Sprintf("time_zone=UTC 로 값이 달라진 날 %d개 → 파라미터가 적용된다 (기본은 UTC 가 아님)", changed))
			}
		}
	}

	// sessions
	r, exists := c.Responses["locations_month"]
	called = called || exists
	label := "/v2/users/:id/locations?range[begin_at]=<이달 1일-1일>,<내일>&page[size]=100"
	line, ok := statusLine(c, "locations_month")
	var sessions []session
	switch {
	case !ok:
		f.Details = append(f.Details, label+": "+line)
		if exists {
			refused = append(refused, "locations "+line)
		}
	default:
		items := asSlice(decodeAny(r))
		f.Details = append(f.Details, fmt.Sprintf("%s: 200, %d개 (X-Total=%s, X-Per-Page=%s, %d페이지)",
			label, len(items), r.Headers.Get("X-Total"), r.Headers.Get("X-Per-Page"), r.Pages))
		if len(items) > 0 {
			open, host, campus, primary := 0, 0, 0, 0
			for _, it := range items {
				if has(it, "end_at") && get(it, "end_at") == nil {
					open++
				}
				if has(it, "host") {
					host++
				}
				if has(it, "campus_id") {
					campus++
				}
				if has(it, "primary") {
					primary++
				}
			}
			f.Details = append(f.Details, fmt.Sprintf("%s keys: %s", label, keyList(items)))
			f.Details = append(f.Details, fmt.Sprintf("세션 필드: end_at null(접속 중) %d개, host %d/%d, campus_id %d/%d, primary %d/%d",
				open, host, len(items), campus, len(items), primary, len(items)))
		}
		sessions = parseSessions(items)
	}

	// Which calendar day do the stats keys mean, and is the session in progress counted?
	if m, ok := stats["locations_stats_month"]; ok && len(sessions) > 0 {
		until := fetchedAt(r, c.Now)
		camp := perDay(sessions, loc, until, true)
		utc := perDay(sessions, time.UTC, until, true)
		mc, nc := matchDays(m.vals, camp, until.In(loc).Format("2006-01-02"))
		mu, nu := matchDays(m.vals, utc, until.UTC().Format("2006-01-02"))
		dayLoc := loc
		conclusion := "판정 불가 (두 가설의 일치 수가 같다: 자정을 넘긴 세션이 없거나 데이터 부족)"
		switch {
		case mc > mu:
			conclusion = "캠퍼스 시간대의 날"
		case mu > mc:
			conclusion = "UTC 의 날"
			dayLoc = time.UTC
		}
		f.Details = append(f.Details, fmt.Sprintf("날짜 키의 기준 (오늘 제외, ±2분): 세션을 캠퍼스 시간대(%s)의 날로 나눠 합한 값과 일치 %d/%d, UTC 의 날로 나누면 %d/%d → %s",
			loc, mc, nc, mu, nu, conclusion))
		open := 0
		for _, s := range sessions {
			if s.open {
				open++
			}
		}
		if open == 0 {
			f.Details = append(f.Details, "접속 중인 세션이 없어 '지금 세션이 오늘에 들어가는지'는 판정 불가 (클러스터에 로그인한 채로 다시 돌리면 판정)")
		} else {
			key := until.In(dayLoc).Format("2006-01-02")
			with := perDay(sessions, dayLoc, until, true)[key]
			without := perDay(sessions, dayLoc, until, false)[key]
			sv, has := m.vals[key]
			switch {
			case !has:
				f.Details = append(f.Details, fmt.Sprintf("접속 중 세션: 오늘(%s) 키가 stats 에 없다 → 접속 중 세션은 들어가지 않는다 (또는 오늘 자체가 빠진다)", key))
			case within(sv, with, statsTolerance) && !within(sv, without, statsTolerance):
				f.Details = append(f.Details, fmt.Sprintf("접속 중 세션 포함: 오늘 값 %s = 닫힌 세션 %s + 지금까지의 접속 중 세션", fmtHours(sv), fmtHours(without)))
			case within(sv, without, statsTolerance) && !within(sv, with, statsTolerance):
				f.Details = append(f.Details, fmt.Sprintf("접속 중 세션 미포함: 오늘 값 %s = 닫힌 세션만 (접속 중 세션을 넣으면 %s)", fmtHours(sv), fmtHours(with)))
			default:
				f.Details = append(f.Details, fmt.Sprintf("접속 중 세션: 판정 불가 — 오늘 값 %s, 닫힌 세션만 %s, 접속 중 포함 %s", fmtHours(sv), fmtHours(without), fmtHours(with)))
			}
		}
	}

	_, statsOK := stats["locations_stats_month"]
	switch {
	case !called:
		f.Verdict = VerdictUnknown
		f.Summary = "로그타임 엔드포인트를 호출하지 않았다"
	case statsOK && ok:
		f.Verdict = VerdictOK
		f.Summary = "둘 다 학생 토큰으로 읽을 수 있다 — 무엇을 미러할지는 상세의 날짜 기준·접속 중 세션·합계로 판단"
	case len(refused) > 0:
		f.Verdict = VerdictDiffers
		f.Summary = "거부됨: " + strings.Join(refused, "; ")
	default:
		f.Verdict = VerdictUnknown
		f.Summary = "응답을 해석할 수 없다 — 상세 참고"
	}
	return f
}
