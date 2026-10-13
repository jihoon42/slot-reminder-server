package syncer

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/jihoon42/slot-reminder-server/internal/dbgen"
	"github.com/jihoon42/slot-reminder-server/internal/intra"
)

// Step E of a sync (data-model.md §5): the logtime mirror behind the home
// tab's "study time this month". The intra's per-day totals
// (/v2/users/:id/locations_stats) are 403 for a student token, so the
// sessions of /v2/users/:id/locations are read instead, split at midnight
// of the campus time zone — the days of the intra's own logtime calendar —
// and summed per day. Only those totals are stored (logtime_days): not the
// host, not when a session began or ended. The read is gated by
// ClaimLogtimeRead to about once an hour, or once a quarter hour after the
// app asked for a sync, and like the harvest (D) its failure is not the
// sync's: a warning, and the next try when the gate opens again.

const (
	DefaultLogtimeRefresh          = time.Hour        // between two reads, in the background
	DefaultLogtimeRefreshRequested = 15 * time.Minute // between two reads once the app asked for a sync (POST /me/sync)

	// A read covers the sessions that began from this many days before the
	// campus month began — a session that crossed midnight into the month's
	// first day, or the previous month's last, is then counted on the right
	// side — until a day past now (nothing begins in the future; the margin
	// is for clock skew).
	logtimeLookBehindDays = 2
	logtimeLookAhead      = 24 * time.Hour

	civilDate = "2006-01-02"
)

// logtimeRead is one read of the locations reduced to what the mirror
// keeps: the days from first to last, rewritten wholesale, of which days
// and seconds (parallel, ascending) are the ones with a total. Days are
// UTC midnights, the way the date columns are written.
type logtimeRead struct {
	first, last time.Time
	days        []time.Time
	seconds     []int32
	asOf        time.Time // the instant the totals count up to (sync_states.logtime_synced_at)
}

// readLogtime is step E up to the mirror write: who it is for, the gate,
// the zone, the read, the reduction. It returns nil, nil when there is
// nothing to write — the mirror is not on for this account, the gate was
// shut, or the read failed and was postponed with a warning. The one
// failure that is the sync's is a token that died meanwhile.
func (e *Engine) readLogtime(ctx context.Context, userID int64, c *creds, r *Result, requested bool, now time.Time) (*logtimeRead, error) {
	zone, err := e.q.GetUserCampusZone(ctx, userID)
	if err != nil {
		return nil, fmt.Errorf("campus zone: %w", err)
	}
	if !e.o.Logtime && !e.o.LogtimePilotLogins[strings.ToLower(zone.Login)] {
		return nil, nil // on for the pilots only, and this account is not one
	}
	refresh := e.o.LogtimeRefresh
	if requested {
		refresh = e.o.LogtimeRefreshRequested
	}
	claimed, err := e.q.ClaimLogtimeRead(ctx, dbgen.ClaimLogtimeReadParams{UserID: userID, RefreshSeconds: int32(refresh / time.Second)})
	if err != nil {
		return nil, fmt.Errorf("claim logtime read: %w", err)
	}
	if claimed == 0 {
		return nil, nil // read within refresh; not again yet
	}
	r.LogtimeCall = true
	loc, err := e.campusZone(ctx, userID, zone, c, r)
	if errors.Is(err, ErrTokenInvalid) {
		return nil, err
	}
	if err != nil {
		e.log.Warn("sync: campus zone unknown, logtime postponed", "user_id", userID, "err", err, "retry_in", refresh)
		return nil, nil
	}
	from, to, first := logtimeRange(now, loc)
	list, err := withRetry(ctx, e, userID, c, r, func(src intra.Source) (intra.List[intra.Location], error) {
		return src.Locations(ctx, userID, from, to)
	})
	if errors.Is(err, ErrTokenInvalid) {
		return nil, err
	}
	if err != nil {
		e.log.Warn("sync: locations failed, logtime postponed", "user_id", userID, "err", err, "retry_in", refresh)
		return nil, nil
	}
	if list.Skipped > 0 {
		e.log.Warn("sync: location objects without a usable session skipped", "user_id", userID,
			"skipped", list.Skipped, "read", len(list.Items)+list.Skipped)
	}
	if list.Truncated {
		// A month of more than 500 sessions: whatever the cap cut off would
		// make every total wrong, so none is written.
		e.log.Warn("sync: locations truncated, logtime not written", "user_id", userID,
			"read", len(list.Items), "total", list.Total, "retry_in", refresh)
		return nil, nil
	}
	return reduceLogtime(list.Items, loc, first, now), nil
}

// campusZone is the zone the user's days are cut in: the campus's
// (campuses.time_zone through intra_users.campus_id, row). An account that
// predates the campuses table has no row there: /v2/me is asked once and
// the campuses written, as the login writes them. A campus the intra gave
// no usable zone for falls back to the user's own timezone (the campus
// zone at signup, unless the user changed it).
func (e *Engine) campusZone(ctx context.Context, userID int64, row dbgen.GetUserCampusZoneRow, c *creds, r *Result) (*time.Location, error) {
	if !row.CampusKnown {
		me, err := withRetry(ctx, e, userID, c, r, func(src intra.Source) (intra.Me, error) { return src.Me(ctx) })
		if err != nil {
			return nil, err
		}
		if me.ID != userID {
			return nil, fmt.Errorf("/v2/me answered for user %d", me.ID)
		}
		for _, campus := range me.Campuses {
			if err := e.q.UpsertCampus(ctx, dbgen.UpsertCampusParams{ID: int32(campus.ID), Name: campus.Name,
				TimeZone: nonEmpty(campus.TimeZone), Language: nonEmpty(campus.Language)}); err != nil {
				return nil, fmt.Errorf("campus %d: %w", campus.ID, err)
			}
		}
		row.CampusTimeZone = nil
		if campus, ok := me.PrimaryCampus(); ok {
			id := int32(campus.ID)
			if err := e.q.UpsertIntraUser(ctx, dbgen.UpsertIntraUserParams{ID: me.ID, Login: me.Login,
				DisplayName: nonEmpty(me.DisplayName), ImageUrl: nonEmpty(me.ImageURL), CampusID: &id}); err != nil {
				return nil, fmt.Errorf("intra user: %w", err)
			}
			row.CampusTimeZone = nonEmpty(campus.TimeZone)
			e.log.Info("sync: campus learned from /v2/me", "user_id", userID, "campus_id", campus.ID, "time_zone", campus.TimeZone)
		} else {
			e.log.Warn("sync: user has no campus on /v2/me, cutting days in the user's time zone", "user_id", userID)
		}
	}
	if row.CampusTimeZone != nil {
		if loc, err := time.LoadLocation(*row.CampusTimeZone); err == nil {
			return loc, nil
		}
		e.log.Warn("sync: campus time zone unusable, cutting days in the user's", "user_id", userID,
			"campus_time_zone", *row.CampusTimeZone, "timezone", row.UserTimezone)
	}
	loc, err := time.LoadLocation(row.UserTimezone)
	if err != nil {
		return nil, fmt.Errorf("user time zone %q: %w", row.UserTimezone, err)
	}
	return loc, nil
}

// logtimeRange is what one read covers (see the constants) and first the
// first day the read rewrites: the day after the range begins, which is
// the first day every session that overlaps it was fetched — one that
// began before the range would have had to last more than a day.
func logtimeRange(now time.Time, loc *time.Location) (from, to, first time.Time) {
	n := now.In(loc)
	monthStart := time.Date(n.Year(), n.Month(), 1, 0, 0, 0, 0, loc)
	from = monthStart.AddDate(0, 0, -logtimeLookBehindDays)
	to = now.Add(logtimeLookAhead)
	first = dateOf(from.AddDate(0, 0, 1), loc)
	return from, to, first
}

// reduceLogtime turns the sessions into the rows of [first, the day of
// until]: the per-day sums, cut at until, of the days inside that span.
// Sums on the day before first (fetched, but possibly short of a session
// that began before the range) and in the future are left out.
func reduceLogtime(sessions []intra.Location, loc *time.Location, first, until time.Time) *logtimeRead {
	out := &logtimeRead{first: first, last: dateOf(until, loc), asOf: until}
	sums := perDay(sessions, loc, until)
	keys := make([]string, 0, len(sums))
	for k := range sums {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		day, err := time.Parse(civilDate, k)
		if err != nil || day.Before(out.first) || day.After(out.last) || sums[k] <= 0 {
			continue
		}
		out.days = append(out.days, day)
		out.seconds = append(out.seconds, int32(sums[k]/time.Second))
	}
	return out
}

// perDay splits sessions at local midnight in loc and sums them per
// calendar day (YYYY-MM-DD in loc). A session still open (EndAt nil) runs
// until `until`, and nothing after `until` counts for any session. Ported
// from tools/intra-probe (item 16), where it told the campus-day
// hypothesis from the UTC-day one.
func perDay(sessions []intra.Location, loc *time.Location, until time.Time) map[string]time.Duration {
	out := map[string]time.Duration{}
	for _, s := range sessions {
		end := until
		if s.EndAt != nil && s.EndAt.Before(until) {
			end = *s.EndAt
		}
		for cur := s.BeginAt; cur.Before(end); {
			d := cur.In(loc)
			dayEnd := time.Date(d.Year(), d.Month(), d.Day()+1, 0, 0, 0, 0, loc)
			seg := end
			if dayEnd.Before(seg) {
				seg = dayEnd
			}
			out[d.Format(civilDate)] += seg.Sub(cur)
			cur = seg
		}
	}
	return out
}

// dateOf is the calendar day of t in loc as a UTC midnight, the way the
// date columns are written and read (pgx takes the civil date of the
// value).
func dateOf(t time.Time, loc *time.Location) time.Time {
	d := t.In(loc)
	return time.Date(d.Year(), d.Month(), d.Day(), 0, 0, 0, 0, time.UTC)
}

// writeLogtime rewrites the days one read covers inside the sync's
// transaction and stamps the read as the mirror's as_of.
func (e *Engine) writeLogtime(ctx context.Context, q *dbgen.Queries, userID int64, r *Result, lr *logtimeRead) error {
	if _, err := q.DeleteLogtimeDays(ctx, dbgen.DeleteLogtimeDaysParams{UserID: userID, FromDay: lr.first, ToDay: lr.last}); err != nil {
		return fmt.Errorf("clear logtime days: %w", err)
	}
	if len(lr.days) > 0 {
		if err := q.InsertLogtimeDays(ctx, dbgen.InsertLogtimeDaysParams{UserID: userID, Days: lr.days, Seconds: lr.seconds}); err != nil {
			return fmt.Errorf("logtime days: %w", err)
		}
	}
	if err := q.MarkLogtimeSynced(ctx, dbgen.MarkLogtimeSyncedParams{UserID: userID, AsOf: lr.asOf}); err != nil {
		return fmt.Errorf("mark logtime synced: %w", err)
	}
	r.LogtimeDays = len(lr.days)
	return nil
}
