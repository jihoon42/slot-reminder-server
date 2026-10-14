package notify

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/jihoon42/slot-reminder-server/internal/i18n"
	"github.com/jihoon42/slot-reminder-server/internal/schedule"
)

// renderer makes a notification's title and body in one user's language
// and time zone, relative to one instant: the sync's time when Plan writes
// the row, the send time when the Dispatcher refreshes it just before the
// push (architecture.md §5.3, §5.4). Both go through these methods, so a row
// reads the same whichever of the two rendered it last; only "now" and the
// subject's current state differ.
type renderer struct {
	now    time.Time
	locale string
	loc    *time.Location
}

func newRenderer(now time.Time, locale string, loc *time.Location) renderer {
	if loc == nil {
		loc = time.UTC
	}
	return renderer{now: now, locale: locale, loc: loc}
}

// text is a rendered title and body.
type text struct {
	Title, Body string
}

func (r renderer) evalCreated(e Evaluation) text {
	args := r.evalArgs(e, e.BeginAt)
	return text{
		Title: r.t(byRole(e, i18n.MsgEvalCreatedCorrectorTitle, i18n.MsgEvalCreatedCorrectedTitle), args),
		Body:  r.t(byRole(e, i18n.MsgEvalCreatedCorrectorBody, i18n.MsgEvalCreatedCorrectedBody), args),
	}
}

// evalCancelled names the time the evaluation was going to happen (the
// event's, which may differ from the row's when it moved first).
func (r renderer) evalCancelled(e Evaluation, begin time.Time) text {
	return text{
		Title: r.t(i18n.MsgEvalCancelledTitle, nil),
		Body:  r.t(i18n.MsgEvalCancelledBody, i18n.Args{"when": r.when(begin), "project": r.project(e)}),
	}
}

func (r renderer) evalRescheduled(e Evaluation, prev, begin time.Time) text {
	return text{
		Title: r.t(i18n.MsgEvalRescheduledTitle, nil),
		Body:  r.t(i18n.MsgEvalRescheduledBody, i18n.Args{"project": r.project(e), "prev": r.when(prev), "when": r.when(begin)}),
	}
}

func (r renderer) evalReminder(e Evaluation, lead time.Duration) text {
	args := r.evalArgs(e, e.BeginAt)
	args["lead"] = i18n.Duration(r.locale, lead)
	return text{
		Title: r.t(i18n.MsgEvalReminderTitle, args),
		Body:  r.t(byRole(e, i18n.MsgEvalReminderCorrectorBody, i18n.MsgEvalReminderCorrectedBody), args),
	}
}

func (r renderer) slotReminder(w Window, lead time.Duration) text {
	return text{
		Title: r.t(i18n.MsgSlotReminderTitle, i18n.Args{"lead": i18n.Duration(r.locale, lead)}),
		Body: r.t(i18n.MsgSlotReminderBody, i18n.Args{"when": r.when(w.BeginAt),
			"span": i18n.Duration(r.locale, w.EndAt.Sub(w.BeginAt))}),
	}
}

func (r renderer) conflictEval(e Evaluation, titles []string) text {
	return text{
		Title: r.t(i18n.MsgConflictTitle, nil),
		Body: r.t(i18n.MsgConflictEvalBody, i18n.Args{"when": r.when(e.BeginAt), "project": r.project(e),
			"titles": strings.Join(titles, ", ")}),
	}
}

func (r renderer) conflictWindow(w Window, titles []string) text {
	return text{
		Title: r.t(i18n.MsgConflictTitle, nil),
		Body:  r.t(i18n.MsgConflictWindowBody, i18n.Args{"when": r.when(w.BeginAt), "titles": strings.Join(titles, ", ")}),
	}
}

func (r renderer) examReminder(x Exam, lead time.Duration) text {
	return text{
		Title: r.t(i18n.MsgExamReminderTitle, i18n.Args{"lead": i18n.Duration(r.locale, lead)}),
		Body:  r.t(i18n.MsgExamReminderBody, i18n.Args{"when": r.when(x.BeginAt), "name": x.Name, "where": r.where(x)}),
	}
}

func (r renderer) examConflict(x Exam, titles []string) text {
	return text{
		Title: r.t(i18n.MsgConflictTitle, nil),
		Body:  r.t(i18n.MsgExamConflictBody, i18n.Args{"when": r.when(x.BeginAt), "name": x.Name, "titles": strings.Join(titles, ", ")}),
	}
}

// examSlotOpen names the exam and the whole window the user left open
// over it, whether or not the window began before the exam.
func (r renderer) examSlotOpen(x Exam, w Window) text {
	return text{
		Title: r.t(i18n.MsgExamSlotOpenTitle, nil),
		Body: r.t(i18n.MsgExamSlotOpenBody, i18n.Args{"when": r.when(x.BeginAt), "name": x.Name,
			"wstart": i18n.Clock(r.locale, w.BeginAt, r.loc), "span": i18n.Duration(r.locale, w.EndAt.Sub(w.BeginAt))}),
	}
}

// digest lists the evaluations, open windows and exams beginning on the
// local day that starts at day, in time order. ok is false when there is
// nothing to list: no digest is better than an empty one.
func (r renderer) digest(day time.Time, evals []Evaluation, windows []Window, exams []Exam) (txt text, ok bool) {
	dayEnd := day.AddDate(0, 0, 1)
	type line struct {
		at   time.Time
		text string
	}
	var lines []line
	nEvals := 0
	for _, e := range evals {
		if e.Cancelled || e.BeginAt.Before(day) || !e.BeginAt.Before(dayEnd) {
			continue
		}
		nEvals++
		role := i18n.MsgRoleCorrected
		if e.Role == RoleCorrector {
			role = i18n.MsgRoleCorrector
		}
		lines = append(lines, line{e.BeginAt, r.t(i18n.MsgDailyDigestEvalLine, i18n.Args{
			"clock": i18n.Clock(r.locale, e.BeginAt, r.loc), "project": r.project(e), "role": r.t(role, nil)})})
	}
	nWindows := 0
	for _, w := range windows {
		if w.BeginAt.Before(day) || !w.BeginAt.Before(dayEnd) {
			continue
		}
		nWindows++
		lines = append(lines, line{w.BeginAt, r.t(i18n.MsgDailyDigestWindowLine, i18n.Args{
			"clock": i18n.Clock(r.locale, w.BeginAt, r.loc),
			"span":  i18n.Duration(r.locale, w.EndAt.Sub(w.BeginAt))})})
	}
	for _, x := range exams {
		if x.BeginAt.Before(day) || !x.BeginAt.Before(dayEnd) {
			continue
		}
		lines = append(lines, line{x.BeginAt, r.t(i18n.MsgDailyDigestExamLine, i18n.Args{
			"clock": i18n.Clock(r.locale, x.BeginAt, r.loc), "name": x.Name})})
	}
	if len(lines) == 0 {
		return text{}, false
	}
	sort.SliceStable(lines, func(i, j int) bool { return lines[i].at.Before(lines[j].at) })
	body := []string{r.t(i18n.MsgDailyDigestSummary, i18n.Args{"evals": fmt.Sprint(nEvals), "windows": fmt.Sprint(nWindows)})}
	for _, l := range lines {
		body = append(body, l.text)
	}
	return text{Title: r.t(i18n.MsgDailyDigestTitle, nil), Body: strings.Join(body, "\n")}, true
}

func (r renderer) tokenInvalid() text {
	return text{Title: r.t(i18n.MsgIntraTokenInvalidTitle, nil), Body: r.t(i18n.MsgIntraTokenInvalidBody, nil)}
}

// ---------------------------------------------------------------- pieces

func (r renderer) t(key string, args i18n.Args) string { return i18n.T(r.locale, key, args) }

func (r renderer) when(t time.Time) string { return i18n.When(r.locale, t, r.now, r.loc) }

func (r renderer) project(e Evaluation) string {
	if e.Project == "" {
		return r.t(i18n.MsgProjectUnknown, nil)
	}
	return e.Project
}

// where names an exam's place, or says it is not announced.
func (r renderer) where(x Exam) string {
	if x.Location == "" {
		return r.t(i18n.MsgWhereUnknown, nil)
	}
	return x.Location
}

// who names the other side of an evaluation from the user's point of view.
func (r renderer) who(e Evaluation) string {
	if e.Role == RoleCorrector {
		if len(e.Correcteds) == 0 {
			return r.t(i18n.MsgWhoHidden, nil)
		}
		return strings.Join(e.Correcteds, ", ")
	}
	if e.Corrector == "" {
		return r.t(i18n.MsgWhoHidden, nil)
	}
	return e.Corrector
}

// evalArgs is the placeholder set every evaluation message uses.
func (r renderer) evalArgs(e Evaluation, begin time.Time) i18n.Args {
	return i18n.Args{"when": r.when(begin), "project": r.project(e), "who": r.who(e)}
}

// byRole picks the message key for the user's side of the evaluation.
func byRole(e Evaluation, corrector, corrected string) string {
	if e.Role == RoleCorrector {
		return corrector
	}
	return corrected
}

// overlappingTitles returns the titles of busy items colliding with
// [from, to), by the agenda's rule (schedule.Collides): half-open ranges,
// all-day events left out; a title is listed once.
func overlappingTitles(busy []Busy, from, to time.Time) []string {
	var titles []string
	seen := map[string]bool{}
	for _, b := range busy {
		if schedule.Collides(b.StartsAt, b.EndsAt, b.AllDay, from, to) && !seen[b.Title] {
			seen[b.Title] = true
			titles = append(titles, b.Title)
		}
	}
	return titles
}
