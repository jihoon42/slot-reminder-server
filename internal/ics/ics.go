// Package ics renders a user's agenda as an iCalendar feed (RFC 5545) for
// external calendar apps (docs/architecture.md §5.6). Pure: values in, bytes
// out; no database, no clock. Written by hand rather than with a library:
// the feed is one VCALENDAR of VEVENTs with a dozen properties, plus the
// three wire rules — CRLF line ends, folding at 75 octets, TEXT escaping.
package ics

import (
	"bytes"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jihoon42/slot-reminder-server/internal/i18n"
	"github.com/jihoon42/slot-reminder-server/internal/schedule"
)

// Calendar is one feed's worth of input.
type Calendar struct {
	Host     string          // domain part of every UID: eval-<id>@<host>
	UserID   int64           // slot windows have no id of their own: slot-<user>-<begin unix>@<host>
	Locale   string          // users.locale; the rendered text's language
	Location *time.Location  // users.timezone: all-day dates, class UIDs, X-WR-TIMEZONE
	Now      time.Time       // DTSTAMP
	Items    []schedule.Item // schedule.Merge output, rendered in that order
}

const (
	prodID = "-//slotreminder//42 Slot Reminder//EN"
	// maxLineOctets is RFC 5545 §3.1's limit for a content line, line
	// break excluded. Continuation lines start with a space that counts.
	maxLineOctets = 75

	stampLayout = "20060102T150405Z"
	dateLayout  = "20060102"
)

// Render writes the calendar. Every line ends in CRLF and is folded at 75
// octets on UTF-8 boundaries; the same input always gives the same bytes.
func Render(c Calendar) []byte {
	if c.Location == nil {
		c.Location = time.UTC
	}
	if c.Host == "" {
		c.Host = "slotreminder"
	}
	r := renderer{c: c, locale: i18n.Match(c.Locale)}
	r.line("BEGIN:VCALENDAR")
	r.line("VERSION:2.0")
	r.line("PRODID:" + prodID)
	r.line("CALSCALE:GREGORIAN")
	r.line("METHOD:PUBLISH")
	r.prop("X-WR-CALNAME", r.t(i18n.MsgICSCalendarName, nil))
	r.prop("X-WR-TIMEZONE", c.Location.String())
	// Hints for clients that honour them; the HTTP Cache-Control header is
	// what the server actually enforces.
	r.line("X-PUBLISHED-TTL:PT15M")
	r.line("REFRESH-INTERVAL;VALUE=DURATION:PT15M")
	for _, it := range c.Items {
		r.event(it)
	}
	r.line("END:VCALENDAR")
	return r.buf.Bytes()
}

type renderer struct {
	c      Calendar
	locale string
	buf    bytes.Buffer
}

func (r *renderer) event(it schedule.Item) {
	r.line("BEGIN:VEVENT")
	switch it.Kind {
	case schedule.KindClass:
		r.class(it.Class)
	case schedule.KindEvent:
		r.personal(it.Event)
	case schedule.KindEvaluation:
		r.evaluation(it.Evaluation)
	case schedule.KindWindow:
		r.window(it.Window)
	}
	r.line("END:VEVENT")
}

// class: one occurrence of a weekly cell, identified by its item and local
// date (the cell has no id of its own that survives a PUT).
func (r *renderer) class(c *schedule.Class) {
	r.uid("class-" + strconv.FormatInt(c.ItemID, 10) + "-" + c.StartsAt.In(r.c.Location).Format(dateLayout))
	r.times(c.StartsAt, c.EndsAt)
	r.prop("SUMMARY", c.Title)
	if c.Location != nil {
		r.prop("LOCATION", *c.Location)
	}
}

func (r *renderer) personal(e *schedule.Event) {
	r.uid("event-" + strconv.FormatInt(e.ID, 10))
	if e.AllDay {
		// Local dates, end exclusive — the same convention as the stored
		// midnight bounds (data-model.md §3.3).
		start := e.StartsAt.In(r.c.Location)
		end := e.EndsAt.In(r.c.Location)
		if !end.After(start.Add(24*time.Hour-time.Nanosecond)) && end.Format(dateLayout) == start.Format(dateLayout) {
			end = start.AddDate(0, 0, 1)
		}
		r.line("DTSTAMP:" + stamp(r.c.Now))
		r.line("DTSTART;VALUE=DATE:" + start.Format(dateLayout))
		r.line("DTEND;VALUE=DATE:" + end.Format(dateLayout))
	} else {
		r.times(e.StartsAt, e.EndsAt)
	}
	r.prop("SUMMARY", e.Title)
	if e.Location != nil {
		r.prop("LOCATION", *e.Location)
	}
	if e.Memo != nil {
		r.prop("DESCRIPTION", *e.Memo)
	}
}

func (r *renderer) evaluation(e *schedule.Evaluation) {
	r.uid("eval-" + strconv.FormatInt(e.ID, 10))
	r.times(e.BeginAt, e.EndAt)

	project := r.t(i18n.MsgProjectUnknown, nil)
	if e.ProjectName != nil {
		project = *e.ProjectName
	}
	role := i18n.MsgRoleCorrected
	if e.Role == "corrector" {
		role = i18n.MsgRoleCorrector
	}
	summary := r.t(i18n.MsgICSEvalSummary, i18n.Args{"project": project, "role": r.t(role, nil)})
	if e.CancelledAt != nil {
		// STATUS:CANCELLED is the machine-readable signal; the prefix is
		// for clients that show cancelled events like any other.
		summary = "[" + r.t(i18n.MsgICSCancelled, nil) + "] " + summary
	}
	r.prop("SUMMARY", summary)

	var lines []string
	if e.Role == "corrector" {
		who := r.t(i18n.MsgWhoHidden, nil)
		if len(e.CorrectedLogins) > 0 {
			who = strings.Join(e.CorrectedLogins, ", ")
		}
		lines = append(lines, r.t(i18n.MsgICSEvalCorrector, i18n.Args{"who": who}))
	} else {
		who := r.t(i18n.MsgWhoHidden, nil)
		if e.CorrectorLogin != nil && *e.CorrectorLogin != "" {
			who = *e.CorrectorLogin
		}
		lines = append(lines, r.t(i18n.MsgICSEvalCorrected, i18n.Args{"who": who}))
	}
	if e.TeamName != nil && *e.TeamName != "" {
		lines = append(lines, r.t(i18n.MsgICSEvalTeam, i18n.Args{"team": *e.TeamName}))
	}
	if e.FilledAt != nil && e.FinalMark != nil {
		mark := strconv.Itoa(*e.FinalMark)
		if e.FlagName != nil && *e.FlagName != "" {
			mark += " (" + *e.FlagName + ")"
		}
		lines = append(lines, r.t(i18n.MsgICSEvalMark, i18n.Args{"mark": mark}))
	}
	if t := conflictTitles(e.Conflicts); t != "" {
		lines = append(lines, r.t(i18n.MsgICSConflicts, i18n.Args{"titles": t}))
	}
	r.prop("DESCRIPTION", strings.Join(lines, "\n"))
	if e.CancelledAt != nil {
		r.line("STATUS:CANCELLED")
	} else {
		r.line("STATUS:CONFIRMED")
	}
}

// window: an open slot run is availability, not an appointment, so it is
// transparent to free/busy lookups.
func (r *renderer) window(w *schedule.Window) {
	r.uid("slot-" + strconv.FormatInt(r.c.UserID, 10) + "-" + strconv.FormatInt(w.BeginAt.Unix(), 10))
	r.times(w.BeginAt, w.EndAt)
	r.prop("SUMMARY", r.t(i18n.MsgICSWindowSummary, i18n.Args{"span": i18n.Duration(r.locale, w.EndAt.Sub(w.BeginAt))}))
	if t := conflictTitles(w.Conflicts); t != "" {
		r.prop("DESCRIPTION", r.t(i18n.MsgICSConflicts, i18n.Args{"titles": t}))
	}
	r.line("TRANSP:TRANSPARENT")
}

func conflictTitles(cs []schedule.Conflict) string {
	titles := make([]string, 0, len(cs))
	for _, c := range cs {
		titles = append(titles, c.Title)
	}
	return strings.Join(titles, ", ")
}

// ---------------------------------------------------------------- wire format

func (r *renderer) uid(local string) { r.line("UID:" + local + "@" + r.c.Host) }

// times writes the stamp and a timed [start, end) in UTC, which needs no
// VTIMEZONE and is what the API serves too.
func (r *renderer) times(start, end time.Time) {
	r.line("DTSTAMP:" + stamp(r.c.Now))
	r.line("DTSTART:" + stamp(start))
	r.line("DTEND:" + stamp(end))
}

func (r *renderer) t(key string, args i18n.Args) string { return i18n.T(r.locale, key, args) }

// prop writes NAME:value with the value escaped as a TEXT value.
func (r *renderer) prop(name, value string) { r.line(name + ":" + Escape(value)) }

// line writes one content line, folded and CRLF-terminated. Property names
// and non-text values are the caller's; text values go through prop.
func (r *renderer) line(s string) {
	for i, part := range Fold(s) {
		if i > 0 {
			r.buf.WriteByte(' ')
		}
		r.buf.WriteString(part)
		r.buf.WriteString("\r\n")
	}
}

func stamp(t time.Time) string { return t.UTC().Format(stampLayout) }

// Escape makes s a TEXT value (RFC 5545 §3.3.11): backslash, semicolon and
// comma are escaped, line breaks become \n, other control characters are
// dropped (tab stays).
func Escape(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		switch r {
		case '\\':
			b.WriteString(`\\`)
		case ';':
			b.WriteString(`\;`)
		case ',':
			b.WriteString(`\,`)
		case '\n':
			b.WriteString(`\n`)
		case '\r', 0x7f:
			// dropped: CRLF turns into \n through the '\n' case
		default:
			if r < 0x20 && r != '\t' {
				continue
			}
			b.WriteRune(r)
		}
	}
	return b.String()
}

// Fold splits a content line into pieces of at most 75 octets — 74 for the
// continuation pieces, whose leading space counts — never inside a UTF-8
// sequence (RFC 5545 §3.1). Joining the pieces gives the line back.
func Fold(s string) []string {
	var parts []string
	limit := maxLineOctets
	for len(s) > limit {
		cut := limit
		for cut > 0 && !utf8.RuneStart(s[cut]) {
			cut--
		}
		if cut == 0 { // not valid UTF-8; cut anyway rather than loop
			cut = limit
		}
		parts = append(parts, s[:cut])
		s = s[cut:]
		limit = maxLineOctets - 1
	}
	return append(parts, s)
}
