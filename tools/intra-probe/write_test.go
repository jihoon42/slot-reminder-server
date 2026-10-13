package main

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

var seoul = mustLoc("Asia/Seoul")

func mustLoc(name string) *time.Location {
	loc, err := time.LoadLocation(name)
	if err != nil {
		panic(err)
	}
	return loc
}

func TestParseLocalTime(t *testing.T) {
	cases := []struct {
		in   string
		want time.Time
		err  bool
	}{
		{"2026-10-26T04:00", time.Date(2026, 10, 26, 4, 0, 0, 0, seoul), false},
		{"2026-10-26 04:00", time.Date(2026, 10, 26, 4, 0, 0, 0, seoul), false},
		{"2026-10-26T04:00:00", time.Date(2026, 10, 26, 4, 0, 0, 0, seoul), false},
		{"2026-10-25T19:00:00Z", time.Date(2026, 10, 25, 19, 0, 0, 0, time.UTC), false},
		{"2026-10-26T04:00:00+09:00", time.Date(2026, 10, 25, 19, 0, 0, 0, time.UTC), false},
		{"tomorrow", time.Time{}, true},
		{"2026-10-26", time.Time{}, true},
	}
	for _, c := range cases {
		got, err := parseLocalTime(c.in, seoul)
		if (err != nil) != c.err {
			t.Errorf("%q: err=%v, want err=%v", c.in, err, c.err)
			continue
		}
		if !c.err && !got.Equal(c.want) {
			t.Errorf("%q: got %v, want %v", c.in, got, c.want)
		}
	}
}

func TestCreateBeginDefaultIsThirteenDaysAheadAtDawn(t *testing.T) {
	now := time.Date(2026, 10, 13, 1, 0, 0, 0, time.UTC) // 10:00 KST
	got, err := createBegin("", now, seoul)
	if err != nil {
		t.Fatal(err)
	}
	if want := time.Date(2026, 10, 26, 4, 0, 0, 0, seoul); !got.Equal(want) {
		t.Errorf("got %v, want %v", got, want)
	}
	// 23:30 KST still lands on the 13th day ahead, not the 14th
	now = time.Date(2026, 10, 13, 14, 30, 0, 0, time.UTC)
	got, _ = createBegin("", now, seoul)
	if want := time.Date(2026, 10, 26, 4, 0, 0, 0, seoul); !got.Equal(want) {
		t.Errorf("late evening: got %v, want %v", got, want)
	}
	if got, _ := createBegin("2026-10-20T05:00", now, seoul); !got.Equal(time.Date(2026, 10, 20, 5, 0, 0, 0, seoul)) {
		t.Errorf("flag value ignored: %v", got)
	}
}

func TestValidateWriteFlags(t *testing.T) {
	cases := []struct {
		name string
		o    options
		err  bool
	}{
		{"default", options{createMinutes: 30}, false},
		{"write default", options{write: true, createMinutes: 30}, false},
		{"delete-at without write", options{deleteAt: "2026-10-26T04:00", createMinutes: 30}, true},
		{"skip-create without write", options{skipCreate: true, createMinutes: 30}, true},
		{"bad create-at", options{write: true, createAt: "soon", createMinutes: 30}, true},
		{"bad delete-at", options{write: true, deleteAt: "2026-10-26", createMinutes: 30}, true},
		{"minutes not a chunk multiple", options{write: true, createMinutes: 20}, true},
		{"minutes zero", options{write: true, createMinutes: 0}, true},
		{"fifteen minutes", options{write: true, createMinutes: 15}, false},
	}
	for _, c := range cases {
		if err := validateWriteFlags(c.o); (err != nil) != c.err {
			t.Errorf("%s: err=%v, want err=%v", c.name, err, c.err)
		}
	}
}

func TestWriteGuard(t *testing.T) {
	far := now.Add(13 * 24 * time.Hour)
	cases := []struct {
		name  string
		chunk map[string]any
		want  string
	}{
		{"free and far", map[string]any{"id": 1, "begin_at": far.Format(time.RFC3339Nano), "scale_team": nil}, ""},
		{"booked", map[string]any{"id": 1, "begin_at": far.Format(time.RFC3339Nano), "scale_team": map[string]any{"id": 5}}, "예약된 청크 (scale_team=object)"},
		{"invisible", map[string]any{"id": 1, "begin_at": far.Format(time.RFC3339Nano), "scale_team": "invisible"}, "예약된 청크 (scale_team=invisible)"},
		{"no scale_team key", map[string]any{"id": 1, "begin_at": far.Format(time.RFC3339Nano)}, "scale_team 키가 없어 예약 여부를 알 수 없음"},
		{"within 24 h", map[string]any{"id": 1, "begin_at": now.Add(23 * time.Hour).Format(time.RFC3339Nano), "scale_team": nil}, "24시간 안에 시작"},
		{"exactly 24 h", map[string]any{"id": 1, "begin_at": now.Add(24 * time.Hour).Format(time.RFC3339Nano), "scale_team": nil}, ""},
		{"no begin", map[string]any{"id": 1, "scale_team": nil}, "begin_at 을 읽을 수 없음"},
	}
	for _, c := range cases {
		if got := writeGuard(c.chunk, now); got != c.want {
			t.Errorf("%s: got %q, want %q", c.name, got, c.want)
		}
	}
}

func TestDesignatedWindow(t *testing.T) {
	base := now.Add(5 * 24 * time.Hour)
	free := func(id int64, offset time.Duration) map[string]any { return slot(id, base.Add(offset), nil) }
	booked := func(id int64, offset time.Duration) map[string]any {
		return slot(id, base.Add(offset), map[string]any{"id": 77})
	}
	ids := func(win []map[string]any) []int64 {
		var out []int64
		for _, ch := range win {
			id, _ := idOf(ch)
			out = append(out, id)
		}
		return out
	}
	// out of order on purpose: 04:00 free, 04:15 free, 04:30 booked, 05:00 free (gap after 04:45)
	chunks := []any{free(3, 15*time.Minute), booked(5, 30*time.Minute), free(1, 0), free(9, 60*time.Minute)}

	win, reason := designatedWindow(chunks, base)
	if reason != "" || len(win) != 2 || ids(win)[0] != 1 || ids(win)[1] != 3 {
		t.Errorf("window at 04:00: ids %v, reason %q", ids(win), reason)
	}
	if _, reason := designatedWindow(chunks, base.Add(30*time.Minute)); !strings.Contains(reason, "예약") {
		t.Errorf("booked start should be refused, got %q", reason)
	}
	if _, reason := designatedWindow(chunks, base.Add(-time.Hour)); !strings.Contains(reason, "없음") {
		t.Errorf("missing start should be reported, got %q", reason)
	}
	win, reason = designatedWindow(chunks, base.Add(60*time.Minute))
	if reason != "" || len(win) != 1 || ids(win)[0] != 9 {
		t.Errorf("window at 05:00 should be the lone chunk, got %v %q", ids(win), reason)
	}
}

func TestNewChunksIn(t *testing.T) {
	target := WriteTarget{BeginAt: now.Add(13 * 24 * time.Hour), EndAt: now.Add(13*24*time.Hour + 30*time.Minute)}
	before := []any{slot(1, now.Add(48*time.Hour), nil), slot(2, now.Add(49*time.Hour), nil)}
	after := []any{
		slot(1, now.Add(48*time.Hour), nil), slot(2, now.Add(49*time.Hour), nil),
		slot(11, target.BeginAt.Add(15*time.Minute), nil), slot(10, target.BeginAt, nil),
		slot(12, target.EndAt, nil), // right after the window: not ours
	}
	got := newChunksIn(before, after, target)
	if len(got) != 2 {
		t.Fatalf("want 2 new chunks, got %d", len(got))
	}
	if id, _ := idOf(got[0]); id != 10 {
		t.Errorf("chunks should be sorted by begin: first is %d", id)
	}
	if id, _ := idOf(got[1]); id != 11 {
		t.Errorf("second chunk is %d", id)
	}
}

func TestFmtWindow(t *testing.T) {
	tgt := WriteTarget{BeginAt: time.Date(2026, 10, 25, 19, 0, 0, 0, time.UTC), EndAt: time.Date(2026, 10, 25, 19, 30, 0, 0, time.UTC)}
	if got := fmtWindow(tgt, seoul); got != "2026-10-26 04:00–04:30 KST (2026-10-25T19:00Z–19:30Z)" {
		t.Errorf("got %q", got)
	}
	if got := fmtWindow(WriteTarget{BeginAt: tgt.BeginAt}, seoul); got != "2026-10-26 04:00 KST (2026-10-25T19:00Z)" {
		t.Errorf("begin only: got %q", got)
	}
}

// writeCapture models a -write run that created a 30-minute slot (chunks 9001,
// 9002), deleted both one by one, and re-read the slots in between.
func writeCapture(t *testing.T) *Capture {
	c := happyCapture(t)
	c.WriteMode = true
	begin := time.Date(2026, 9, 26, 19, 0, 0, 0, time.UTC) // 04:00 KST on the 27th
	target := WriteTarget{BeginAt: begin, EndAt: begin.Add(30 * time.Minute), Chunks: 2, Source: "created"}
	ch1, ch2 := slot(9001, begin, nil), slot(9002, begin.Add(15*time.Minute), nil)
	var before []any
	for i := 0; i < 8; i++ {
		before = append(before, slot(int64(7000+i), now.Add(74*time.Hour).Add(time.Duration(i)*15*time.Minute), nil))
	}
	c.Responses["slots_before"] = resp(t, "slots_before", "", 200, before, nil)
	c.Responses["slot_create_a"] = resp(t, "slot_create_a", intraBase+"/v2/slots", 201, []any{ch1, ch2}, nil)
	c.Responses["slot_create_a"].Method, c.Responses["slot_create_a"].Form = "POST", "slot%5Bbegin_at%5D=x"
	c.Responses["slots_created"] = resp(t, "slots_created", "", 200, append(append([]any{}, before...), ch1, ch2), nil)
	c.Responses["slot_delete_9001"] = &Response{Name: "slot_delete_9001", Method: "DELETE", URL: intraBase + "/v2/slots/9001", Status: 204, Headers: http.Header{}, Pages: 1}
	c.Responses["slots_mid_created"] = resp(t, "slots_mid_created", "", 200, append(append([]any{}, before...), ch2), nil)
	c.Responses["slot_delete_9002"] = &Response{Name: "slot_delete_9002", Method: "DELETE", URL: intraBase + "/v2/slots/9002", Status: 204, Headers: http.Header{}, Pages: 1}
	c.Responses["slots_after"] = resp(t, "slots_after", "", 200, before, nil)
	c.Writes = []WriteRecord{
		{Op: "create", Variant: "A", Target: target, Confirmed: true, Response: "slot_create_a", Status: 201},
		{Op: "delete", Target: targetOf(ch1, "created", 2, 1), Confirmed: true, Response: "slot_delete_9001", Status: 204},
		{Op: "delete", Target: targetOf(ch2, "created", 2, 2), Confirmed: true, Response: "slot_delete_9002", Status: 204},
	}
	c.Windows = []WriteWindow{{Source: "created", Via: "재조회(/v2/me/slots)", IDs: []int64{9001, 9002}, BeginAt: begin, EndAt: begin.Add(30 * time.Minute)}}
	return c
}

func findingByLabel(fs []Finding, label string) Finding {
	for _, f := range fs {
		if f.label() == label {
			return f
		}
	}
	return Finding{}
}

func TestSlotWritesHappyPath(t *testing.T) {
	fs := runChecks(writeCapture(t))
	if len(fs) != 17 {
		t.Fatalf("want 17 findings, got %d", len(fs))
	}
	del, cre := findingByLabel(fs, "15a"), findingByLabel(fs, "15b")
	if del.Verdict != VerdictOK {
		t.Errorf("15a: want OK, got %s (%s)", del.Verdict, del.Summary)
	}
	for _, needle := range []string{"DELETE /v2/slots/9001 (청크 1/2, 2026-09-27 04:00–04:15 KST (2026-09-26T19:00Z–19:15Z), 이 실행이 만든 슬롯): 204 (본문 없음), 재조회에서 사라짐",
		"나머지 1개 중 1개가 남았다 → 삭제는 청크 단위 (창 전부를 닫으려면 2번)",
		"전후 차이 (/v2/me/slots, 앞 15일): 처음 8개 → 끝 8개; 사라진 청크 0개 []; 새로 생긴 청크 0개 []"} {
		if !containsAny(del.Details, needle) {
			t.Errorf("15a missing %q in %q", needle, del.Details)
		}
	}
	if cre.Verdict != VerdictOK || !contains(cre.Summary, "통한 조합: 시도 A (slot[begin_at], slot[end_at])") {
		t.Errorf("15b: want OK with variant A, got %s (%s)", cre.Verdict, cre.Summary)
	}
	for _, needle := range []string{"시도 A (slot[begin_at], slot[end_at]): 201, 응답 배열 2개 (id 9001, 9002; 길이 15분×2; 키: begin_at, end_at, id, scale_team, user)",
		"재조회(/v2/me/slots)에서 새 청크 2개: 2026-09-27 04:00–04:30 KST"} {
		if !containsAny(cre.Details, needle) {
			t.Errorf("15b missing %q in %q", needle, cre.Details)
		}
	}
}

func TestSlotWritesRefusedAndLeftOver(t *testing.T) {
	c := writeCapture(t)
	// A refused, B accepted
	c.Responses["slot_create_a"] = resp(t, "slot_create_a", "", 403, map[string]any{"error": "Access Denied"}, nil)
	c.Responses["slot_create_b"] = c.Responses["slots_created"] // any 2xx body will do
	c.Responses["slot_create_b"].Status = 201
	c.Writes[0] = WriteRecord{Op: "create", Variant: "A", Target: c.Writes[0].Target, Confirmed: true, Response: "slot_create_a", Status: 403}
	c.Writes = append(c.Writes[:1], append([]WriteRecord{{Op: "create", Variant: "B", Target: c.Writes[0].Target, Confirmed: true, Response: "slot_create_b", Status: 201}}, c.Writes[1:]...)...)
	cre := findingByLabel(runChecks(c), "15b")
	if cre.Verdict != VerdictOK || !contains(cre.Summary, "시도 B (slot[user_id], slot[begin_at], slot[end_at])") {
		t.Errorf("15b: want OK via B, got %s (%s)", cre.Verdict, cre.Summary)
	}
	if !containsAny(cre.Details, "시도 A (slot[begin_at], slot[end_at]): status 403 — {\"error\":\"Access Denied\"}") {
		t.Errorf("15b should show A's refusal: %q", cre.Details)
	}

	// the first DELETE refused: the two chunks are still there after the run
	c = writeCapture(t)
	c.Responses["slot_delete_9001"] = resp(t, "slot_delete_9001", "", 403, map[string]any{"error": "Access Denied"}, nil)
	delete(c.Responses, "slots_mid_created")
	delete(c.Responses, "slot_delete_9002")
	var after []any
	for i := 0; i < 8; i++ {
		after = append(after, slot(int64(7000+i), now.Add(74*time.Hour).Add(time.Duration(i)*15*time.Minute), nil))
	}
	begin := time.Date(2026, 9, 26, 19, 0, 0, 0, time.UTC)
	after = append(after, slot(9001, begin, nil), slot(9002, begin.Add(15*time.Minute), nil))
	c.Responses["slots_after"] = resp(t, "slots_after", "", 200, after, nil)
	c.Writes = c.Writes[:2]
	c.Writes[1].Status = 403
	c.LeftSlots = []WriteTarget{targetOf(asMap(after[8]), "created", 0, 0), targetOf(asMap(after[9]), "created", 0, 0)}
	fs := runChecks(c)
	del := findingByLabel(fs, "15a")
	if del.Verdict != VerdictDiffers || !contains(del.Summary, "삭제 1개 중 1개가 거부") || !contains(del.Summary, "!!!") {
		t.Errorf("15a: want DIFFERS with the banner, got %s (%s)", del.Verdict, del.Summary)
	}
	for _, needle := range []string{"status 403 — {\"error\":\"Access Denied\"}", "!!! 남은 슬롯 (프로브가 만들었으나 지우지 못함): 2026-09-27 04:00–04:15 KST (2026-09-26T19:00Z–19:15Z) id 9001",
		"새로 생긴 청크 2개 [id 9001 09-27 04:00 KST, id 9002 09-27 04:15 KST]"} {
		if !containsAny(del.Details, needle) {
			t.Errorf("15a missing %q in %q", needle, del.Details)
		}
	}
	if cre := findingByLabel(fs, "15b"); cre.Verdict != VerdictOK {
		t.Errorf("15b should still be OK (the POST worked): %s (%s)", cre.Verdict, cre.Summary)
	}

	// a 2xx DELETE whose chunk is still there afterwards is not a success
	c = writeCapture(t)
	c.Responses["slots_after"] = resp(t, "slots_after", "", 200, after, nil)
	if del := findingByLabel(runChecks(c), "15a"); del.Verdict != VerdictDiffers || !containsAny(del.Details, "204 인데 재조회에 아직 있다") {
		t.Errorf("15a: want DIFFERS when the chunk survives, got %s %q", del.Verdict, del.Details)
	}
}

func TestSlotWritesUnknownWhenNothingAttempted(t *testing.T) {
	// no -write
	fs := runChecks(happyCapture(t))
	for _, label := range []string{"15a", "15b"} {
		if f := findingByLabel(fs, label); f.Verdict != VerdictUnknown || !contains(f.Summary, "-write 없음") {
			t.Errorf("%s: want UNKNOWN without -write, got %s (%s)", label, f.Verdict, f.Summary)
		}
	}
	// -write but the user typed no at the POST prompt, and the designated window was not found
	c := happyCapture(t)
	c.WriteMode = true
	begin := time.Date(2026, 9, 26, 19, 0, 0, 0, time.UTC)
	c.Writes = []WriteRecord{
		{Op: "create", Variant: "A", Target: WriteTarget{BeginAt: begin, EndAt: begin.Add(30 * time.Minute), Chunks: 2, Source: "created"}, Note: "확인 입력이 yes 가 아니라 건너뜀"},
		{Op: "delete", Target: WriteTarget{BeginAt: begin, Source: "designated"}, Note: "대상 없음: 시작 시각이 2026-09-26T19:00:00Z 인 청크가 /v2/me/slots 에 없음"},
	}
	fs = runChecks(c)
	del, cre := findingByLabel(fs, "15a"), findingByLabel(fs, "15b")
	if del.Verdict != VerdictUnknown || !containsAny(del.Details, "지정 창 2026-09-27 04:00 KST (2026-09-26T19:00Z): 대상 없음") {
		t.Errorf("15a: got %s %q", del.Verdict, del.Details)
	}
	if cre.Verdict != VerdictUnknown || !containsAny(cre.Details, "보내지 않음 — 확인 입력이 yes 가 아니라 건너뜀") {
		t.Errorf("15b: got %s %q", cre.Verdict, cre.Details)
	}
	// every attempt refused
	c.Writes = []WriteRecord{
		{Op: "create", Variant: "A", Target: c.Writes[0].Target, Confirmed: true, Response: "slot_create_a", Status: 403},
		{Op: "create", Variant: "B", Target: c.Writes[0].Target, Confirmed: true, Response: "slot_create_b", Status: 422},
	}
	c.Responses["slot_create_a"] = resp(t, "slot_create_a", "", 403, map[string]any{"error": "Access Denied"}, nil)
	c.Responses["slot_create_b"] = resp(t, "slot_create_b", "", 422, map[string]any{"error": "user_id is not allowed"}, nil)
	if cre := findingByLabel(runChecks(c), "15b"); cre.Verdict != VerdictDiffers || cre.Summary != "거부됨: 시도 A 403, 시도 B 422" {
		t.Errorf("15b: want DIFFERS listing both, got %s (%s)", cre.Verdict, cre.Summary)
	}
}

func TestWriteRecordsSurviveSaveAndLoad(t *testing.T) {
	dir := t.TempDir()
	c := writeCapture(t)
	c.LeftSlots = []WriteTarget{{ID: 9002, BeginAt: c.Windows[0].BeginAt, EndAt: c.Windows[0].EndAt, Source: "created"}}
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
	if !loaded.WriteMode || len(loaded.Writes) != 3 || len(loaded.Windows) != 1 || len(loaded.LeftSlots) != 1 || loaded.LeftSlots[0].ID != 9002 {
		t.Fatalf("write metadata not preserved: %+v", loaded)
	}
	if r := loaded.Responses["slot_create_a"]; r == nil || r.Method != "POST" || r.Form == "" {
		t.Errorf("POST metadata not preserved: %+v", r)
	}
	a, b := runChecks(c), runChecks(loaded)
	for _, label := range []string{"15a", "15b", "16"} {
		if findingByLabel(a, label).Verdict != findingByLabel(b, label).Verdict {
			t.Errorf("%s differs after reload", label)
		}
	}
	if err := reportLeftSlots(loaded); err != errSlotsLeft {
		t.Errorf("reportLeftSlots: want errSlotsLeft, got %v", err)
	}
	if err := reportLeftSlots(happyCapture(t)); err != nil {
		t.Errorf("reportLeftSlots without leftovers: %v", err)
	}
}
