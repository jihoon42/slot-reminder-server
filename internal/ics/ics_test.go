package ics

import (
	"bytes"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/jihoon42/slot-reminder-server/internal/schedule"
)

func TestEscape(t *testing.T) {
	cases := map[string]string{
		"plain":                    "plain",
		"a;b,c\\d":                 `a\;b\,c\\d`,
		"line1\nline2":             `line1\nline2`,
		"crlf\r\nhere":             `crlf\nhere`,
		"tab\tkept":                "tab\tkept",
		"bell\x07gone\x7fdel":      "bellgonedel",
		"한글, 그리고; 백슬래시\\":          `한글\, 그리고\; 백슬래시\\`,
		"emoji 🎉 survives folding": "emoji 🎉 survives folding",
	}
	for in, want := range cases {
		if got := Escape(in); got != want {
			t.Errorf("Escape(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestFold(t *testing.T) {
	short := "SUMMARY:short"
	if got := Fold(short); len(got) != 1 || got[0] != short {
		t.Errorf("short line folded: %q", got)
	}
	exactly := strings.Repeat("x", 75)
	if got := Fold(exactly); len(got) != 1 {
		t.Errorf("75-octet line folded: %d pieces", len(got))
	}
	long := "DESCRIPTION:" + strings.Repeat("abcdefghij", 20) // 212 octets
	got := Fold(long)
	if len(got) != 3 || len(got[0]) != 75 || len(got[1]) != 74 || len(got[2]) != 63 {
		t.Errorf("ascii fold lengths: %d %v", len(got), lengths(got))
	}
	if strings.Join(got, "") != long {
		t.Error("ascii fold does not join back")
	}
	korean := "DESCRIPTION:" + strings.Repeat("가나다라마바사아자차", 8) // 3-byte runes, 252 octets total
	got = Fold(korean)
	if strings.Join(got, "") != korean {
		t.Error("korean fold does not join back")
	}
	for i, p := range got {
		limit := 75
		if i > 0 {
			limit = 74
		}
		if len(p) > limit || !utf8.ValidString(p) {
			t.Errorf("piece %d: %d octets, valid utf8 %v", i, len(p), utf8.ValidString(p))
		}
	}
	if len(got[0]) != 75-(75-12)%3 { // 12 ascii octets then whole 3-byte runes
		t.Errorf("first piece should stop before a partial rune: %d octets", len(got[0]))
	}
}

func lengths(ss []string) []int {
	out := make([]int, len(ss))
	for i, s := range ss {
		out[i] = len(s)
	}
	return out
}

// A week of the same shape as the agenda tests: a Wednesday class, a
// dentist, one scheduled evaluation inside the class, a cancelled one, a
// completed one where the user was the corrector, an all-day event on the
// cancelled one's day and a two-hour open window overlapping the dentist.
func sample(t *testing.T) Calendar {
	t.Helper()
	seoul, err := time.LoadLocation("Asia/Seoul")
	if err != nil {
		t.Fatal(err)
	}
	at := func(day, hour, min int) time.Time { return time.Date(2026, 9, day, hour, min, 0, 0, seoul) }
	room, memo, philo, flag := "T동 301", "치과, 3층; 주차 불가", "Philosophers", "Outstanding project"
	team, corrector, mark := "user01's group", "user02", 100
	filled, cancelled := at(10, 11, 40), at(15, 9, 0)
	classes := []schedule.Class{{ItemID: 5, TimetableID: 1, Title: "운영체제", Location: &room, StartsAt: at(16, 14, 0), EndsAt: at(16, 15, 30)}}
	events := []schedule.Event{
		{ID: 21, Title: "치과", Location: &room, Memo: &memo, StartsAt: at(17, 18, 0), EndsAt: at(17, 19, 0)},
		{ID: 22, Title: "휴가", AllDay: true, StartsAt: at(18, 0, 0), EndsAt: at(19, 0, 0)},
	}
	evals := []schedule.Evaluation{
		{ID: 9000001, Role: "corrected", BeginAt: at(16, 14, 0), EndAt: at(16, 14, 30), DurationSeconds: 1800, TeamID: 8000001, TeamName: &team,
			CorrectorLogin: &corrector, CorrectedLogins: []string{"user01"}, ProjectName: &philo},
		{ID: 9000002, Role: "corrected", BeginAt: at(18, 10, 0), EndAt: at(18, 11, 0), DurationSeconds: 3600, TeamID: 8000002,
			CorrectedLogins: []string{"user01"}, ProjectName: &philo, CancelledAt: &cancelled},
		{ID: 9000003, Role: "corrector", BeginAt: at(10, 11, 0), EndAt: at(10, 11, 30), DurationSeconds: 1800, TeamID: 8000003,
			CorrectedLogins: []string{"user03", "user04"}, FilledAt: &filled, FinalMark: &mark, FlagName: &flag},
	}
	windows := []schedule.Window{{BeginAt: at(17, 17, 0), EndAt: at(17, 19, 0), ChunkCount: 8}}
	from, to := at(1, 0, 0), at(30, 0, 0)
	return Calendar{Host: "api.example.com", UserID: 100001, Locale: "ko", Location: seoul, Now: time.Date(2026, 9, 15, 1, 2, 3, 0, time.UTC),
		Items: schedule.Merge(from, to, classes, events, evals, windows)}
}

func TestRenderIsWellFormed(t *testing.T) {
	out := Render(sample(t))
	if !bytes.HasPrefix(out, []byte("BEGIN:VCALENDAR\r\nVERSION:2.0\r\nPRODID:")) || !bytes.HasSuffix(out, []byte("END:VCALENDAR\r\n")) {
		t.Fatalf("envelope:\n%s", out)
	}
	if bytes.Contains(bytes.ReplaceAll(out, []byte("\r\n"), nil), []byte("\n")) {
		t.Error("a bare LF made it into the output")
	}
	for _, line := range bytes.Split(bytes.TrimSuffix(out, []byte("\r\n")), []byte("\r\n")) {
		if len(line) > 75 {
			t.Errorf("line longer than 75 octets: %q", line)
		}
		if !utf8.Valid(line) {
			t.Errorf("line is not valid UTF-8: %q", line)
		}
	}
	if n := bytes.Count(out, []byte("BEGIN:VEVENT\r\n")); n != 7 || n != bytes.Count(out, []byte("END:VEVENT\r\n")) {
		t.Errorf("%d VEVENTs, want 7", n)
	}
	if !bytes.Equal(out, Render(sample(t))) {
		t.Error("rendering is not deterministic")
	}
}

// unfold reverses the folding so properties can be checked as single lines.
func unfold(out []byte) []string {
	s := strings.ReplaceAll(string(out), "\r\n ", "")
	return strings.Split(strings.TrimSuffix(s, "\r\n"), "\r\n")
}

func TestRenderProperties(t *testing.T) {
	lines := unfold(Render(sample(t)))
	want := []string{
		"X-WR-CALNAME:42 슬롯 리마인더",
		"X-WR-TIMEZONE:Asia/Seoul",
		"DTSTAMP:20260915T010203Z",
		// class occurrence: local date in the UID, UTC instants
		"UID:class-5-20260916@api.example.com",
		"DTSTART:20260916T050000Z",
		"DTEND:20260916T063000Z",
		"SUMMARY:운영체제",
		"LOCATION:T동 301",
		// scheduled evaluation, conflict with the class, confirmed
		"UID:eval-9000001@api.example.com",
		"SUMMARY:Philosophers · 피평가",
		`DESCRIPTION:평가자: user02\n팀: user01's group\n겹침: 운영체제`,
		"STATUS:CONFIRMED",
		// cancelled: prefixed and STATUS:CANCELLED, corrector hidden; the
		// all-day event that day is not an overlap
		"UID:eval-9000002@api.example.com",
		"SUMMARY:[취소됨] Philosophers · 피평가",
		`DESCRIPTION:평가자: 미공개`,
		"STATUS:CANCELLED",
		// completed, as corrector, project unknown, mark and flag
		"UID:eval-9000003@api.example.com",
		"SUMMARY:평가 · 평가자",
		`DESCRIPTION:user03\, user04 팀을 평가합니다\n결과: 100 (Outstanding project)`,
		// timed event with escaped memo
		"UID:event-21@api.example.com",
		`DESCRIPTION:치과\, 3층\; 주차 불가`,
		// all-day event: still in the feed, local dates, exclusive end
		"UID:event-22@api.example.com",
		"DTSTART;VALUE=DATE:20260918",
		"DTEND;VALUE=DATE:20260919",
		// open window: transparent, per-user UID from the begin instant, dentist conflict
		"UID:slot-100001-" + strconv.FormatInt(time.Date(2026, 9, 17, 8, 0, 0, 0, time.UTC).Unix(), 10) + "@api.example.com",
		"SUMMARY:열린 슬롯 (2시간)",
		"DESCRIPTION:겹침: 치과",
		"TRANSP:TRANSPARENT",
	}
	have := map[string]bool{}
	for _, l := range lines {
		have[l] = true
	}
	for _, w := range want {
		if !have[w] {
			t.Errorf("missing line %q", w)
		}
	}
	// Events keep Merge's order: class and evaluation at 14:00 Wednesday first.
	var uids []string
	for _, l := range lines {
		if strings.HasPrefix(l, "UID:") {
			uids = append(uids, strings.TrimPrefix(l, "UID:"))
		}
	}
	wantOrder := []string{"eval-9000003@api.example.com", "class-5-20260916@api.example.com", "eval-9000001@api.example.com",
		"slot-100001-1789632000@api.example.com", "event-21@api.example.com", "event-22@api.example.com", "eval-9000002@api.example.com"}
	if strings.Join(uids, " ") != strings.Join(wantOrder, " ") {
		t.Errorf("order: %v", uids)
	}
	if t.Failed() {
		t.Logf("output:\n%s", strings.Join(lines, "\n"))
	}
}

func TestRenderOtherLocalesAndDefaults(t *testing.T) {
	c := sample(t)
	c.Locale = "en"
	lines := unfold(Render(c))
	for _, w := range []string{"X-WR-CALNAME:42 Slot Reminder", "SUMMARY:Philosophers · evaluated", "SUMMARY:[cancelled] Philosophers · evaluated",
		"SUMMARY:evaluation · evaluator", `DESCRIPTION:You evaluate user03\, user04\nResult: 100 (Outstanding project)`, "SUMMARY:Open slot (2 h)",
		`DESCRIPTION:Evaluator: hidden`} {
		if !contains(lines, w) {
			t.Errorf("en: missing %q", w)
		}
	}
	// Unknown locale falls back to English; nil location to UTC; empty host to a fixed name.
	c.Locale, c.Location, c.Host = "ja", nil, ""
	lines = unfold(Render(c))
	for _, w := range []string{"X-WR-CALNAME:42 Slot Reminder", "X-WR-TIMEZONE:UTC", "UID:eval-9000001@slotreminder",
		"UID:class-5-20260916@slotreminder", "DTSTART;VALUE=DATE:20260917", "DTEND;VALUE=DATE:20260918"} {
		if !contains(lines, w) {
			t.Errorf("defaults: missing %q", w)
		}
	}
	if out := Render(Calendar{}); !bytes.Equal(out, []byte("BEGIN:VCALENDAR\r\nVERSION:2.0\r\nPRODID:"+prodID+"\r\nCALSCALE:GREGORIAN\r\nMETHOD:PUBLISH\r\n"+
		"X-WR-CALNAME:42 Slot Reminder\r\nX-WR-TIMEZONE:UTC\r\nX-PUBLISHED-TTL:PT15M\r\nREFRESH-INTERVAL;VALUE=DURATION:PT15M\r\nEND:VCALENDAR\r\n")) {
		t.Errorf("empty calendar:\n%s", out)
	}
}

func contains(lines []string, want string) bool {
	for _, l := range lines {
		if l == want {
			return true
		}
	}
	return false
}
