// Package demo seeds the App Store review account (docs/architecture.md
// §5.7): a synthetic 42 user with a school timetable, personal events,
// evaluations in both roles, open and booked slots, a month of logtime, an
// exam tomorrow afternoon, and the notifications those produce through the
// same planner a real sync uses. Every id it
// writes is negative and every instant is relative to the run, so
// "tomorrow 14:00" is tomorrow whenever a reviewer looks.
package demo

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/jihoon42/slot-reminder-server/internal/dbgen"
	"github.com/jihoon42/slot-reminder-server/internal/i18n"
	"github.com/jihoon42/slot-reminder-server/internal/intra"
	"github.com/jihoon42/slot-reminder-server/internal/notify"
	"github.com/jihoon42/slot-reminder-server/internal/store"
	"github.com/jihoon42/slot-reminder-server/internal/syncer"
)

const (
	// UserID is the demo account: users.id < 0 ⇔ is_demo (auth.DemoUserID).
	UserID int64 = -1
	// Login of the demo account's intra_users row.
	Login = "demo"
	// CampusID is the review account's campus: a synthetic campuses row in
	// Options.Timezone, so the logtime month is cut like a real campus's and
	// LOGTIME_BASELINES ("-1:40/80") and LOGTIME_DAILY_CAP_HOURS ("-1:12")
	// can give it marks and a cap without naming a real campus in the code.
	CampusID int32 = -1

	DefaultTimezone = "Asia/Seoul"
	DefaultLocale   = "en"

	// longDayHours is the seed's one day over a 12-hour daily cap
	// (LOGTIME_DAILY_CAP_HOURS "-1:12"): a crunch before a deadline, so the
	// home tab shows the cap at work (13.5 h logged, 12 h counted).
	longDayHours = 13.5
)

// Options tune the seed. Zero values take the defaults.
type Options struct {
	Now      time.Time // anchor for every relative instant; zero = time.Now()
	Timezone string    // users.timezone
	Locale   string    // users.locale (ko/en/fr/pt)
	Logger   *slog.Logger
	// ExamNotices plans the exam notification kinds for the demo account
	// too, under the device rule (DEMO_EXAM_NOTICES; the hook's
	// WithDemoExamNotices). Off, the seeded exam is mirrored and listed
	// but gets no rows.
	ExamNotices bool
}

// Summary is what one run wrote.
type Summary struct {
	Timetables, Items, Events, Evaluations, Slots, Exams, Notifications, LogtimeDays int
}

// Seed writes the demo account and its data in one transaction. Running it
// again re-anchors the data to the new run (the previous demo rows are
// replaced); sessions, devices and feeds of the account are kept, so a
// reviewer who is logged in stays logged in.
func Seed(ctx context.Context, pool *store.Pool, o Options) (Summary, error) {
	if o.Now.IsZero() {
		o.Now = time.Now()
	}
	if o.Timezone == "" {
		o.Timezone = DefaultTimezone
	}
	if o.Locale == "" {
		o.Locale = DefaultLocale
	}
	if !i18n.IsSupported(o.Locale) {
		return Summary{}, fmt.Errorf("demo: locale %q is not one of %v", o.Locale, i18n.Supported)
	}
	if o.Logger == nil {
		o.Logger = slog.Default()
	}
	loc, err := time.LoadLocation(o.Timezone)
	if err != nil {
		return Summary{}, fmt.Errorf("demo: timezone: %w", err)
	}
	var s Summary
	err = pool.Tx(ctx, func(tx pgx.Tx) error {
		var err error
		s, err = seed(ctx, dbgen.New(pool).WithTx(tx), o, loc)
		return err
	})
	if err != nil {
		return Summary{}, err
	}
	return s, nil
}

// people are the synthetic intra users: the account itself and the peers
// that appear as evaluators and evaluated teammates. Their logins carry an
// underscore, which a real 42 login never does, so a later sync cannot
// collide with them on intra_users.login.
var people = []dbgen.UpsertIntraUserParams{
	{ID: UserID, Login: Login, DisplayName: ptr("Demo Student"), CampusID: ptr(CampusID)},
	{ID: -2, Login: "demo_jane", DisplayName: ptr("Jane Doe")},
	{ID: -3, Login: "demo_minsu", DisplayName: ptr("Minsu Kim")},
	{ID: -4, Login: "demo_lea", DisplayName: ptr("Léa Martin")},
}

var projects = []dbgen.UpsertProjectParams{
	{ID: -1, Name: "Libft", Slug: "libft"},
	{ID: -2, Name: "Philosophers", Slug: "philosophers"},
	{ID: -3, Name: "minishell", Slug: "minishell"},
	{ID: -4, Name: "cub3d", Slug: "cub3d"},
}

func seed(ctx context.Context, q *dbgen.Queries, o Options, loc *time.Location) (Summary, error) {
	var s Summary
	// day(n, h, m) is n days from today at h:m, local time.
	today := o.Now.In(loc)
	day := func(n, h, m int) time.Time {
		return time.Date(today.Year(), today.Month(), today.Day()+n, h, m, 0, 0, loc)
	}
	weekday := func(n int) int16 { return int16((int(day(n, 0, 0).Weekday())+6)%7 + 1) } // ISO: Monday = 1
	date := func(n int) time.Time {
		d := day(n, 0, 0)
		return time.Date(d.Year(), d.Month(), d.Day(), 0, 0, 0, 0, time.UTC)
	}

	// -- the account and its campus
	if err := q.UpsertCampus(ctx, dbgen.UpsertCampusParams{ID: CampusID, Name: "Demo campus", TimeZone: ptr(o.Timezone), Language: ptr(o.Locale)}); err != nil {
		return s, fmt.Errorf("demo: campus: %w", err)
	}
	for _, p := range people {
		if err := q.UpsertIntraUser(ctx, p); err != nil {
			return s, fmt.Errorf("demo: intra user %d: %w", p.ID, err)
		}
	}
	if err := q.EnsureDemoUser(ctx, dbgen.EnsureDemoUserParams{ID: UserID, Timezone: o.Timezone, Locale: o.Locale}); err != nil {
		return s, fmt.Errorf("demo: user: %w", err)
	}
	if err := q.EnsureNotificationSettings(ctx, UserID); err != nil {
		return s, fmt.Errorf("demo: settings: %w", err)
	}
	for _, p := range projects {
		if err := q.UpsertProject(ctx, p); err != nil {
			return s, fmt.Errorf("demo: project %d: %w", p.ID, err)
		}
	}

	// -- out with the previous run (slots before the evaluations they point at)
	for name, del := range map[string]func(context.Context, int64) error{
		"timetables": q.DeleteDemoTimetables, "events": q.DeleteDemoPersonalEvents,
		"slots": q.DeleteDemoSlots, "notifications": q.DeleteDemoNotifications, "logtime": q.DeleteDemoLogtimeDays,
	} {
		if err := del(ctx, UserID); err != nil {
			return s, fmt.Errorf("demo: clear %s: %w", name, err)
		}
	}
	if err := q.DeleteDemoEvaluations(ctx); err != nil {
		return s, fmt.Errorf("demo: clear evaluations: %w", err)
	}
	if err := q.DeleteDemoExams(ctx); err != nil {
		return s, fmt.Errorf("demo: clear exams: %w", err)
	}

	// -- timetable: three courses on the weekdays of the coming days, so the
	// minishell evaluation on day 2 always lands inside Operating Systems.
	tt, err := q.CreateTimetable(ctx, dbgen.CreateTimetableParams{UserID: UserID, Name: "Semester", ValidFrom: date(-30), ValidTo: date(120)})
	if err != nil {
		return s, fmt.Errorf("demo: timetable: %w", err)
	}
	s.Timetables++
	type cell struct{ day, start, end int }
	for _, c := range []struct {
		title, color, location string
		cells                  []cell
	}{
		{"Operating Systems", "#3366FF", "Bldg T 301", []cell{{2, 10 * 60, 11*60 + 30}, {5, 10 * 60, 11*60 + 30}}},
		{"Data Structures", "#FF6633", "Bldg T 205", []cell{{1, 9 * 60, 10*60 + 30}, {4, 9 * 60, 10*60 + 30}}},
		{"Part-time job", "#33AA55", "Café", []cell{{3, 18 * 60, 22 * 60}, {6, 18 * 60, 22 * 60}}},
	} {
		item, err := q.CreateTimetableItem(ctx, dbgen.CreateTimetableItemParams{TimetableID: tt.ID, Title: c.title, Color: ptr(c.color), Location: ptr(c.location)})
		if err != nil {
			return s, fmt.Errorf("demo: item %s: %w", c.title, err)
		}
		s.Items++
		for _, cl := range c.cells {
			if _, err := q.InsertItemCell(ctx, dbgen.InsertItemCellParams{ItemID: item.ID, TimetableID: tt.ID, Weekday: weekday(cl.day),
				StartMinute: int16(cl.start), EndMinute: int16(cl.end)}); err != nil {
				return s, fmt.Errorf("demo: cell %s: %w", c.title, err)
			}
		}
	}

	// -- personal events: one overlapping tomorrow's open slots, one timed, one all-day
	for _, e := range []dbgen.CreatePersonalEventParams{
		{UserID: UserID, Title: "Dentist", StartsAt: day(1, 16, 0), EndsAt: day(1, 17, 0), Location: ptr("Downtown clinic")},
		{UserID: UserID, Title: "Study group", StartsAt: day(4, 19, 0), EndsAt: day(4, 21, 0), Memo: ptr("Bring the minishell notes")},
		{UserID: UserID, Title: "Piscine reunion", StartsAt: day(6, 0, 0), EndsAt: day(7, 0, 0), AllDay: true},
	} {
		if _, err := q.CreatePersonalEvent(ctx, e); err != nil {
			return s, fmt.Errorf("demo: event %s: %w", e.Title, err)
		}
		s.Events++
	}

	// -- evaluations: upcoming as evaluated (tomorrow), as evaluator (day 2,
	// inside a class), with a hidden evaluator (day 4), one completed three
	// days ago, and one that was cancelled.
	type eval struct {
		p         dbgen.UpsertEvaluationParams
		corrector int64 // 0 = hidden
		corrected []int64
		cancelled bool
	}
	minutes := func(m int) int32 { return int32(m * 60) }
	evals := []eval{
		{p: dbgen.UpsertEvaluationParams{ID: -1, TeamID: ptr(int64(-1)), TeamName: ptr("demo's group"), ProjectID: ptr(int64(-2)),
			BeginAt: day(1, 14, 0), DurationSeconds: minutes(30), EndAt: day(1, 14, 30)}, corrector: -2, corrected: []int64{UserID}},
		{p: dbgen.UpsertEvaluationParams{ID: -2, TeamID: ptr(int64(-2)), TeamName: ptr("demo_minsu's group"), ProjectID: ptr(int64(-3)),
			BeginAt: day(2, 10, 45), DurationSeconds: minutes(45), EndAt: day(2, 11, 30)}, corrector: UserID, corrected: []int64{-3, -4}},
		{p: dbgen.UpsertEvaluationParams{ID: -3, TeamID: ptr(int64(-3)), TeamName: ptr("demo's group"), ProjectID: ptr(int64(-4)),
			BeginAt: day(4, 15, 0), DurationSeconds: minutes(30), EndAt: day(4, 15, 30)}, corrected: []int64{UserID}},
		{p: dbgen.UpsertEvaluationParams{ID: -4, TeamID: ptr(int64(-4)), TeamName: ptr("demo's group"), ProjectID: ptr(int64(-1)),
			BeginAt: day(-3, 11, 0), DurationSeconds: minutes(30), EndAt: day(-3, 11, 30),
			FilledAt: ptr(day(-3, 11, 35)), FinalMark: ptr(int32(100)), FlagName: ptr("Outstanding project")}, corrector: -3, corrected: []int64{UserID}},
		{p: dbgen.UpsertEvaluationParams{ID: -5, TeamID: ptr(int64(-5)), TeamName: ptr("demo's group"), ProjectID: ptr(int64(-2)),
			BeginAt: day(5, 9, 0), DurationSeconds: minutes(30), EndAt: day(5, 9, 30)}, corrector: -4, corrected: []int64{UserID}, cancelled: true},
	}
	var events []syncer.Event
	for _, e := range evals {
		if err := q.UpsertEvaluation(ctx, e.p); err != nil {
			return s, fmt.Errorf("demo: evaluation %d: %w", e.p.ID, err)
		}
		ids, roles := e.corrected, make([]string, 0, len(e.corrected)+1)
		for range e.corrected {
			roles = append(roles, string(intra.RoleCorrected))
		}
		if e.corrector != 0 {
			ids, roles = append(ids, e.corrector), append(roles, string(intra.RoleCorrector))
		}
		if err := q.InsertEvaluationParticipants(ctx, dbgen.InsertEvaluationParticipantsParams{EvaluationID: e.p.ID, UserIds: ids, Roles: roles}); err != nil {
			return s, fmt.Errorf("demo: participants %d: %w", e.p.ID, err)
		}
		s.Evaluations++
		role := intra.RoleCorrected
		if e.corrector == UserID {
			role = intra.RoleCorrector
		}
		switch {
		case e.cancelled:
			if err := q.CancelDemoEvaluation(ctx, e.p.ID); err != nil {
				return s, fmt.Errorf("demo: cancel %d: %w", e.p.ID, err)
			}
			events = append(events, syncer.Event{Kind: syncer.EvaluationCancelled, EvaluationID: e.p.ID, Role: role, BeginAt: e.p.BeginAt})
		case e.p.BeginAt.After(o.Now):
			events = append(events, syncer.Event{Kind: syncer.EvaluationCreated, EvaluationID: e.p.ID, Role: role, BeginAt: e.p.BeginAt})
		}
	}

	// -- slots: 15-minute chunks as the intra returns them. Tomorrow 16–18
	// (overlapping the dentist), day 2 10–12 with the minishell evaluation
	// booked in the middle, day 3 10–12.
	id := int64(0)
	chunks := func(d, fromMinute, toMinute int, booked func(minute int) *int64) error {
		for m := fromMinute; m < toMinute; m += 15 {
			id--
			p := dbgen.UpsertSlotParams{ID: id, UserID: UserID, BeginAt: day(d, 0, m), EndAt: day(d, 0, m+15), Booking: "free"}
			if booked != nil {
				if ev := booked(m); ev != nil {
					p.Booking, p.EvaluationID = "booked", ev
				}
			}
			if err := q.UpsertSlot(ctx, p); err != nil {
				return fmt.Errorf("demo: slot %d: %w", id, err)
			}
			s.Slots++
		}
		return nil
	}
	minishell := int64(-2)
	if err := errors.Join(
		chunks(1, 16*60, 18*60, nil),
		chunks(2, 10*60, 12*60, func(m int) *int64 {
			if m >= 10*60+45 && m < 11*60+30 {
				return &minishell
			}
			return nil
		}),
		chunks(3, 10*60, 12*60, nil),
	); err != nil {
		return s, err
	}

	// -- exam: tomorrow 15:00–18:00, over the dentist and the open slots of
	// that afternoon, so the review account shows the exam conflict and the
	// slot left open during an exam (when its app knows the exam kinds).
	if err := q.UpsertExam(ctx, dbgen.UpsertExamParams{ID: -1, Name: "Exam Rank 02", BeginAt: day(1, 15, 0), EndAt: day(1, 18, 0),
		Location: ptr("Cluster 3"), CampusID: ptr(CampusID)}); err != nil {
		return s, fmt.Errorf("demo: exam: %w", err)
	}
	if err := q.UpsertExamRegistration(ctx, dbgen.UpsertExamRegistrationParams{UserID: UserID, ExamID: -1}); err != nil {
		return s, fmt.Errorf("demo: exam registration: %w", err)
	}
	s.Exams++

	// -- logtime: the month so far, as the mirror would hold it (a real
	// account's comes from the intra, data-model.md §5 step E): weekdays
	// five to seven hours, Saturdays three, Sundays none, today's a
	// morning's worth, and the nearest day before today that is not a
	// Sunday a long one over the daily cap (none on the 1st, or on the 2nd
	// after a Sunday). The API shows it with the campus baseline and cap.
	longDay, hasLongDay := 0, false
	for d := -1; d >= 1-today.Day() && !hasLongDay; d-- {
		if day(d, 0, 0).Weekday() != time.Sunday {
			longDay, hasLongDay = d, true
		}
	}
	var days []time.Time
	var seconds []int32
	for d := 1 - today.Day(); d <= 0; d++ {
		var h float64
		switch wd := day(d, 0, 0).Weekday(); {
		case wd == time.Sunday:
			continue
		case wd == time.Saturday:
			h = 3
		default:
			h = 5 + float64(int(wd)%3) // 5, 6, 7
		}
		switch {
		case d == 0:
			h = 2.5
		case hasLongDay && d == longDay:
			h = longDayHours
		}
		days = append(days, date(d))
		seconds = append(seconds, int32(h*3600))
	}
	if err := q.InsertLogtimeDays(ctx, dbgen.InsertLogtimeDaysParams{UserID: UserID, Days: days, Seconds: seconds}); err != nil {
		return s, fmt.Errorf("demo: logtime: %w", err)
	}
	s.LogtimeDays = len(days)

	// -- notifications, through the planner a real sync would run: the
	// "evaluation scheduled" and "cancelled" notices go out at once, the
	// reminders and conflict notices wait for their time.
	hook := notify.NewHook(o.Logger, notify.WithDemoExamNotices(o.ExamNotices))
	if err := hook.AfterSync(ctx, q, &syncer.Result{UserID: UserID, Events: events}); err != nil {
		return s, err
	}
	rows, err := q.ListNotificationHistory(ctx, dbgen.ListNotificationHistoryParams{UserID: UserID, MaxRows: 100, Skip: 0})
	if err != nil {
		return s, fmt.Errorf("demo: count notifications: %w", err)
	}
	s.Notifications = len(rows)
	return s, nil
}

func ptr[T any](v T) *T { return &v }
