package i18n

import (
	"regexp"
	"sort"
	"testing"
	"time"
)

func TestMatch(t *testing.T) {
	cases := map[string]string{"ko": "ko", "pt-BR": "pt", "fr_CA": "fr", "EN": "en", "": "en", "ja": "en", " ko ": "ko"}
	for in, want := range cases {
		if got := Match(in); got != want {
			t.Errorf("Match(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestCatalogComplete(t *testing.T) {
	keys := Keys()
	sort.Strings(keys)
	placeholder := regexp.MustCompile(`\{[a-z_]+\}`)
	for _, loc := range Supported {
		msgs, ok := catalog[loc]
		if !ok {
			t.Fatalf("no catalog for %s", loc)
		}
		if len(msgs) != len(keys) {
			t.Errorf("%s: %d messages, want %d", loc, len(msgs), len(keys))
		}
		for _, k := range keys {
			msg, ok := msgs[k]
			if !ok || msg == "" {
				t.Errorf("%s: missing %s", loc, k)
				continue
			}
			// Every locale must use the same placeholders as English, so a
			// caller cannot forget an argument in one language only.
			want := placeholder.FindAllString(catalog["en"][k], -1)
			got := placeholder.FindAllString(msg, -1)
			sort.Strings(want)
			sort.Strings(got)
			if len(want) != len(got) {
				t.Errorf("%s %s: placeholders %v, en has %v", loc, k, got, want)
				continue
			}
			for i := range want {
				if want[i] != got[i] {
					t.Errorf("%s %s: placeholders %v, en has %v", loc, k, got, want)
					break
				}
			}
		}
	}
}

func TestT(t *testing.T) {
	got := T("ko", MsgEvalReminderTitle, Args{"lead": "15분"})
	if got != "15분 뒤 평가" {
		t.Errorf("got %q", got)
	}
	if got := T("xx", MsgEvalCancelledTitle, nil); got != "Evaluation cancelled" {
		t.Errorf("fallback: got %q", got)
	}
	if got := T("en", "nope.key", nil); got != "nope.key" {
		t.Errorf("unknown key: got %q", got)
	}
}

func TestWhen(t *testing.T) {
	seoul, _ := time.LoadLocation("Asia/Seoul")
	// Tuesday 2026-09-15 10:30 KST
	now := time.Date(2026, 9, 15, 10, 30, 0, 0, seoul)
	cases := []struct {
		locale string
		at     time.Time
		want   string
	}{
		{"ko", time.Date(2026, 9, 15, 14, 0, 0, 0, seoul), "오늘 14:00"},
		{"ko", time.Date(2026, 9, 16, 9, 0, 0, 0, seoul), "내일 09:00"},
		{"ko", time.Date(2026, 9, 18, 17, 0, 0, 0, seoul), "금요일 17:00"},
		{"ko", time.Date(2026, 9, 22, 17, 0, 0, 0, seoul), "9월 22일 (화) 17:00"},
		{"ko", time.Date(2027, 1, 3, 17, 0, 0, 0, seoul), "2027년 1월 3일 (일) 17:00"},
		{"en", time.Date(2026, 9, 15, 14, 0, 0, 0, seoul), "today 2:00 PM"},
		{"en", time.Date(2026, 9, 16, 9, 5, 0, 0, seoul), "tomorrow 9:05 AM"},
		{"en", time.Date(2026, 9, 18, 17, 0, 0, 0, seoul), "Friday 5:00 PM"},
		{"en", time.Date(2026, 9, 22, 17, 0, 0, 0, seoul), "Sep 22 (Tue) 5:00 PM"},
		{"en", time.Date(2027, 1, 3, 17, 0, 0, 0, seoul), "Jan 3, 2027 (Sun) 5:00 PM"},
		{"fr", time.Date(2026, 9, 16, 9, 0, 0, 0, seoul), "demain 09:00"},
		{"fr", time.Date(2026, 9, 18, 17, 0, 0, 0, seoul), "vendredi 17:00"},
		{"fr", time.Date(2026, 9, 22, 17, 0, 0, 0, seoul), "22 sept. (mar.) 17:00"},
		{"pt", time.Date(2026, 9, 15, 23, 59, 0, 0, seoul), "hoje 23:59"},
		{"pt", time.Date(2026, 9, 18, 17, 0, 0, 0, seoul), "sexta-feira 17:00"},
		{"pt", time.Date(2026, 9, 22, 17, 0, 0, 0, seoul), "22 set. (ter.) 17:00"},
		// An instant given in UTC is still rendered in the user's zone.
		{"ko", time.Date(2026, 9, 15, 5, 0, 0, 0, time.UTC), "오늘 14:00"},
		// Yesterday falls through to the date form.
		{"ko", time.Date(2026, 9, 14, 14, 0, 0, 0, seoul), "9월 14일 (월) 14:00"},
	}
	for _, c := range cases {
		if got := When(c.locale, c.at, now, seoul); got != c.want {
			t.Errorf("When(%s, %v) = %q, want %q", c.locale, c.at, got, c.want)
		}
	}
	// Day boundaries follow the user's zone, not UTC: 23:30 UTC on the 15th
	// is 08:30 on the 16th in Seoul, i.e. "tomorrow".
	if got := When("en", time.Date(2026, 9, 15, 23, 30, 0, 0, time.UTC), now, seoul); got != "tomorrow 8:30 AM" {
		t.Errorf("zone boundary: got %q", got)
	}
}

func TestDuration(t *testing.T) {
	cases := []struct {
		locale string
		d      time.Duration
		want   string
	}{
		{"ko", 15 * time.Minute, "15분"},
		{"ko", time.Hour, "1시간"},
		{"ko", 90 * time.Minute, "1시간 30분"},
		{"ko", 24 * time.Hour, "하루"},
		{"ko", 48 * time.Hour, "2일"},
		{"en", 15 * time.Minute, "15 min"},
		{"en", time.Hour, "1 h"},
		{"en", 90 * time.Minute, "1 h 30 min"},
		{"en", 24 * time.Hour, "1 day"},
		{"en", 72 * time.Hour, "3 days"},
		{"fr", 24 * time.Hour, "1 jour"},
		{"fr", 48 * time.Hour, "2 jours"},
		{"pt", 24 * time.Hour, "1 dia"},
		{"pt", 2 * time.Hour, "2 h"},
		{"ko", 0, "0분"},
	}
	for _, c := range cases {
		if got := Duration(c.locale, c.d); got != c.want {
			t.Errorf("Duration(%s, %v) = %q, want %q", c.locale, c.d, got, c.want)
		}
	}
}

func TestClockAndDate(t *testing.T) {
	seoul, _ := time.LoadLocation("Asia/Seoul")
	at := time.Date(2026, 9, 18, 17, 0, 0, 0, seoul)
	now := time.Date(2026, 9, 15, 0, 0, 0, 0, seoul)
	if got := Clock("en", at, seoul); got != "5:00 PM" {
		t.Errorf("Clock en: %q", got)
	}
	if got := Clock("ko", at.UTC(), seoul); got != "17:00" {
		t.Errorf("Clock ko: %q", got)
	}
	if got := Date("ko", at, now, seoul); got != "9월 18일 (금)" {
		t.Errorf("Date ko: %q", got)
	}
	if got := Date("fr", at, now, seoul); got != "18 sept. (ven.)" {
		t.Errorf("Date fr: %q", got)
	}
}
