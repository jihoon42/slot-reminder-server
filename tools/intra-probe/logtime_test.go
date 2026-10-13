package main

import (
	"net/http"
	"testing"
	"time"
)

func TestParseStatValue(t *testing.T) {
	cases := []struct {
		in   string
		want time.Duration
		ok   bool
	}{
		{"03:08:36.213806", 3*time.Hour + 8*time.Minute + 36*time.Second + 213806*time.Microsecond, true},
		{"00:00:00", 0, true},
		{"25:00:00.0", 25 * time.Hour, true},
		{"3h", 0, false},
		{"", 0, false},
	}
	for _, c := range cases {
		got, ok := parseStatValue(c.in)
		if ok != c.ok || got != c.want {
			t.Errorf("%q: got %v %v, want %v %v", c.in, got, ok, c.want, c.ok)
		}
	}
	if got := fmtHours(37*time.Hour + 12*time.Minute + 40*time.Second); got != "37h 13m" {
		t.Errorf("fmtHours: %q", got)
	}
}

func TestPerDaySplitsAtLocalMidnight(t *testing.T) {
	// 07:00–10:00 KST on the 13th = 22:00 (12th) – 01:00 (13th) UTC
	closed := session{begin: time.Date(2026, 9, 12, 22, 0, 0, 0, time.UTC), end: time.Date(2026, 9, 13, 1, 0, 0, 0, time.UTC)}
	open := session{begin: time.Date(2026, 9, 14, 1, 0, 0, 0, time.UTC), open: true} // 10:00 KST on the 14th
	until := time.Date(2026, 9, 14, 3, 0, 0, 0, time.UTC)                            // 12:00 KST
	ss := []session{closed, open}

	camp := perDay(ss, seoul, until, true)
	if camp["2026-09-13"] != 3*time.Hour || camp["2026-09-14"] != 2*time.Hour || len(camp) != 2 {
		t.Errorf("campus days: %v", camp)
	}
	utc := perDay(ss, time.UTC, until, true)
	if utc["2026-09-12"] != 2*time.Hour || utc["2026-09-13"] != time.Hour || utc["2026-09-14"] != 2*time.Hour {
		t.Errorf("utc days: %v", utc)
	}
	if got := perDay(ss, seoul, until, false); got["2026-09-14"] != 0 || got["2026-09-13"] != 3*time.Hour {
		t.Errorf("without the open session: %v", got)
	}
	// nothing after `until` counts, even for a closed session
	late := []session{{begin: until.Add(-time.Hour), end: until.Add(time.Hour)}}
	if got := perDay(late, time.UTC, until, true); got["2026-09-14"] != time.Hour {
		t.Errorf("clipped at until: %v", got)
	}
}

// logtimeCapture adds item-16 responses to the happy capture (now = 12:00 KST
// on 2026-09-14): one closed session on the 13th 07:00–10:00 KST (which
// crosses UTC midnight) and a session open since 10:00 KST today. The stats
// are keyed by campus day and count the open session.
func logtimeCapture(t *testing.T) *Capture {
	c := happyCapture(t)
	stats := map[string]any{"2026-09-13": "03:00:00.000000", "2026-09-14": "02:00:00.000000"}
	c.Responses["locations_stats_default"] = resp(t, "locations_stats_default", intraBase+"/v2/users/100001/locations_stats", 200,
		map[string]any{"2026-08-20": "01:00:00.000000", "2026-09-13": "03:00:00.000000", "2026-09-14": "02:00:00.000000"}, nil)
	c.Responses["locations_stats_month"] = resp(t, "locations_stats_month", "", 200, stats, nil)
	c.Responses["locations_stats_utc"] = resp(t, "locations_stats_utc", "", 200, stats, nil)
	sessions := []any{
		map[string]any{"id": 1, "begin_at": "2026-09-14T01:00:00.000Z", "end_at": nil, "primary": true, "host": "c1r2s3", "campus_id": 69, "user": user(100001, "jihoon")},
		map[string]any{"id": 2, "begin_at": "2026-09-12T22:00:00.000Z", "end_at": "2026-09-13T01:00:00.000Z", "primary": true, "host": "c1r2s3", "campus_id": 69, "user": user(100001, "jihoon")},
	}
	c.Responses["locations_month"] = resp(t, "locations_month", "", 200, sessions, http.Header{"X-Total": {"2"}, "X-Per-Page": {"100"}})
	return c
}

func TestLogtimeCampusDaysAndOpenSession(t *testing.T) {
	f := findingByLabel(runChecks(logtimeCapture(t)), "16")
	if f.Verdict != VerdictOK {
		t.Fatalf("16: want OK, got %s (%s)", f.Verdict, f.Summary)
	}
	for _, needle := range []string{
		"/v2/users/:id/locations_stats (파라미터 없음): 200, 날짜 키 3개 2026-08-20 … 2026-09-14, 값 형식 HH:MM:SS.ffffff 3/3, 합계 6h 00m",
		"이달 합계 (1일~오늘): 5h 00m", "오늘(2026-09-14) 키 있음",
		"time_zone=UTC 를 줘도 키·값이 같다",
		"page[size]=100: 200, 2개 (X-Total=2, X-Per-Page=100, 1페이지)",
		"keys: begin_at, campus_id, end_at, host, id, primary, user",
		"세션 필드: end_at null(접속 중) 1개, host 2/2, campus_id 2/2, primary 2/2",
		"날짜 키의 기준 (오늘 제외, ±2분): 세션을 캠퍼스 시간대(Asia/Seoul)의 날로 나눠 합한 값과 일치 1/1, UTC 의 날로 나누면 0/1 → 캠퍼스 시간대의 날",
		"접속 중 세션 포함: 오늘 값 2h 00m = 닫힌 세션 0h 00m + 지금까지의 접속 중 세션",
	} {
		if !containsAny(f.Details, needle) {
			t.Errorf("16 missing %q in %q", needle, f.Details)
		}
	}
}

func TestLogtimeUtcDaysAndClosedOnly(t *testing.T) {
	c := logtimeCapture(t)
	// stats keyed by UTC day, and the open session not counted
	c.Responses["locations_stats_month"] = resp(t, "locations_stats_month", "", 200,
		map[string]any{"2026-09-12": "02:00:00.000000", "2026-09-13": "01:00:00.000000", "2026-09-14": "00:00:00.000000"}, nil)
	c.Responses["locations_stats_utc"] = resp(t, "locations_stats_utc", "", 200,
		map[string]any{"2026-09-12": "02:00:00.000000", "2026-09-13": "01:00:00.000000", "2026-09-14": "00:30:00.000000"}, nil)
	f := findingByLabel(runChecks(c), "16")
	for _, needle := range []string{"일치 0/2, UTC 의 날로 나누면 2/2 → UTC 의 날", "접속 중 세션 미포함: 오늘 값 0h 00m = 닫힌 세션만 (접속 중 세션을 넣으면 2h 00m)",
		"time_zone=UTC 로 값이 달라진 날 1개 → 파라미터가 적용된다"} {
		if !containsAny(f.Details, needle) {
			t.Errorf("16 missing %q in %q", needle, f.Details)
		}
	}
	// no session open → the open-session question stays open
	var items []any
	items = append(items, asSlice(decodeAny(c.Responses["locations_month"]))[1])
	c.Responses["locations_month"] = resp(t, "locations_month", "", 200, items, nil)
	if f := findingByLabel(runChecks(c), "16"); !containsAny(f.Details, "접속 중인 세션이 없어") {
		t.Errorf("16 should say the open-session question is undecided: %q", f.Details)
	}
}

func TestLogtimeRefusedOrNotCalled(t *testing.T) {
	c := logtimeCapture(t)
	c.Responses["locations_stats_month"].Status = 403
	c.Responses["locations_stats_month"].Body = []byte(`{"error":"Access Denied"}`)
	if f := findingByLabel(runChecks(c), "16"); f.Verdict != VerdictDiffers || !contains(f.Summary, "locations_stats status 403") {
		t.Errorf("16: want DIFFERS, got %s (%s)", f.Verdict, f.Summary)
	}
	c = logtimeCapture(t)
	c.Responses["locations_month"].Status = 403
	if f := findingByLabel(runChecks(c), "16"); f.Verdict != VerdictDiffers || !contains(f.Summary, "locations status 403") {
		t.Errorf("16: want DIFFERS for locations, got %s (%s)", f.Verdict, f.Summary)
	}
	if f := findingByLabel(runChecks(happyCapture(t)), "16"); f.Verdict != VerdictUnknown {
		t.Errorf("16: want UNKNOWN when not called, got %s", f.Verdict)
	}
}

func TestCampusLocation(t *testing.T) {
	c := happyCapture(t)
	if loc := c.campusLocation(); loc.String() != "Asia/Seoul" {
		t.Errorf("got %s", loc)
	}
	if loc := newCapture().campusLocation(); loc != time.UTC {
		t.Errorf("no /v2/me: got %s", loc)
	}
}
