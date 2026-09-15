package i18n

import (
	"fmt"
	"strconv"
	"time"
)

// Formatting for notification text. Everything takes the user's locale and
// renders in the given zone; nothing here consults the process time zone.

type calendarWords struct {
	today, tomorrow string
	weekdays        [7]string // Monday first
	weekdaysShort   [7]string
	monthsShort     [12]string
	clock           string // Go layout
	date            func(t time.Time, w calendarWords, withYear bool) string
}

var calendars = map[string]calendarWords{
	"ko": {
		today: "오늘", tomorrow: "내일",
		weekdays:      [7]string{"월요일", "화요일", "수요일", "목요일", "금요일", "토요일", "일요일"},
		weekdaysShort: [7]string{"월", "화", "수", "목", "금", "토", "일"},
		clock:         "15:04",
		date: func(t time.Time, w calendarWords, withYear bool) string {
			s := fmt.Sprintf("%d월 %d일 (%s)", t.Month(), t.Day(), w.weekdaysShort[isoWeekday(t)])
			if withYear {
				s = fmt.Sprintf("%d년 ", t.Year()) + s
			}
			return s
		},
	},
	"en": {
		today: "today", tomorrow: "tomorrow",
		weekdays:      [7]string{"Monday", "Tuesday", "Wednesday", "Thursday", "Friday", "Saturday", "Sunday"},
		weekdaysShort: [7]string{"Mon", "Tue", "Wed", "Thu", "Fri", "Sat", "Sun"},
		monthsShort:   [12]string{"Jan", "Feb", "Mar", "Apr", "May", "Jun", "Jul", "Aug", "Sep", "Oct", "Nov", "Dec"},
		clock:         "3:04 PM",
		date: func(t time.Time, w calendarWords, withYear bool) string {
			s := fmt.Sprintf("%s %d", w.monthsShort[t.Month()-1], t.Day())
			if withYear {
				s += fmt.Sprintf(", %d", t.Year())
			}
			return s + " (" + w.weekdaysShort[isoWeekday(t)] + ")"
		},
	},
	"fr": {
		today: "aujourd'hui", tomorrow: "demain",
		weekdays:      [7]string{"lundi", "mardi", "mercredi", "jeudi", "vendredi", "samedi", "dimanche"},
		weekdaysShort: [7]string{"lun.", "mar.", "mer.", "jeu.", "ven.", "sam.", "dim."},
		monthsShort:   [12]string{"janv.", "févr.", "mars", "avr.", "mai", "juin", "juil.", "août", "sept.", "oct.", "nov.", "déc."},
		clock:         "15:04",
		date:          dayMonthDate,
	},
	"pt": {
		today: "hoje", tomorrow: "amanhã",
		weekdays:      [7]string{"segunda-feira", "terça-feira", "quarta-feira", "quinta-feira", "sexta-feira", "sábado", "domingo"},
		weekdaysShort: [7]string{"seg.", "ter.", "qua.", "qui.", "sex.", "sáb.", "dom."},
		monthsShort:   [12]string{"jan.", "fev.", "mar.", "abr.", "mai.", "jun.", "jul.", "ago.", "set.", "out.", "nov.", "dez."},
		clock:         "15:04",
		date:          dayMonthDate,
	},
}

// dayMonthDate: "18 sept. (jeu.)", "18 sept. 2027 (jeu.)".
func dayMonthDate(t time.Time, w calendarWords, withYear bool) string {
	s := fmt.Sprintf("%d %s", t.Day(), w.monthsShort[t.Month()-1])
	if withYear {
		s += " " + strconv.Itoa(t.Year())
	}
	return s + " (" + w.weekdaysShort[isoWeekday(t)] + ")"
}

func words(locale string) calendarWords {
	if w, ok := calendars[locale]; ok {
		return w
	}
	return calendars[Default]
}

// isoWeekday maps time.Weekday (Sunday = 0) to a Monday-first index.
func isoWeekday(t time.Time) int { return (int(t.Weekday()) + 6) % 7 }

// Clock renders the time of day: "14:00", or "2:00 PM" in English.
func Clock(locale string, t time.Time, loc *time.Location) string {
	return t.In(loc).Format(words(locale).clock)
}

// Date renders a calendar date with its weekday; the year is added only when
// it differs from now's.
func Date(locale string, t, now time.Time, loc *time.Location) string {
	lt := t.In(loc)
	return words(locale).date(lt, words(locale), lt.Year() != now.In(loc).Year())
}

// When renders an instant relative to now: "오늘 14:00", "tomorrow 2:00 PM",
// "jeudi 14:00" (within the week), "18 sept. (jeu.) 14:00" beyond it.
func When(locale string, t, now time.Time, loc *time.Location) string {
	w := words(locale)
	lt, ln := t.In(loc), now.In(loc)
	days := daysBetween(ln, lt)
	clock := lt.Format(w.clock)
	switch {
	case days == 0:
		return w.today + " " + clock
	case days == 1:
		return w.tomorrow + " " + clock
	case days > 1 && days < 7:
		return w.weekdays[isoWeekday(lt)] + " " + clock
	default:
		return w.date(lt, w, lt.Year() != ln.Year()) + " " + clock
	}
}

// daysBetween counts calendar days from a to b in their (shared) location.
func daysBetween(a, b time.Time) int {
	ad := time.Date(a.Year(), a.Month(), a.Day(), 0, 0, 0, 0, time.UTC)
	bd := time.Date(b.Year(), b.Month(), b.Day(), 0, 0, 0, 0, time.UTC)
	return int(bd.Sub(ad).Hours() / 24)
}

// Duration renders a lead time or a window length in whole minutes:
// "15분" / "15 min", "1시간" / "1 h", "1시간 30분" / "1 h 30 min", "하루" /
// "1 day", "2일" / "2 days". Sub-minute parts are dropped.
func Duration(locale string, d time.Duration) string {
	m := int(d / time.Minute)
	if m < 0 {
		m = -m
	}
	switch locale {
	case "ko":
		switch {
		case m > 0 && m%1440 == 0:
			if m == 1440 {
				return "하루"
			}
			return fmt.Sprintf("%d일", m/1440)
		case m >= 60 && m%60 == 0:
			return fmt.Sprintf("%d시간", m/60)
		case m > 60:
			return fmt.Sprintf("%d시간 %d분", m/60, m%60)
		default:
			return fmt.Sprintf("%d분", m)
		}
	default:
		day, days := "day", "days"
		switch locale {
		case "fr":
			day, days = "jour", "jours"
		case "pt":
			day, days = "dia", "dias"
		}
		switch {
		case m > 0 && m%1440 == 0:
			if m == 1440 {
				return "1 " + day
			}
			return fmt.Sprintf("%d %s", m/1440, days)
		case m >= 60 && m%60 == 0:
			return fmt.Sprintf("%d h", m/60)
		case m > 60:
			return fmt.Sprintf("%d h %d min", m/60, m%60)
		default:
			return fmt.Sprintf("%d min", m)
		}
	}
}
