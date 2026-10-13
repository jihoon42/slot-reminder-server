package api

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	openapi_types "github.com/oapi-codegen/runtime/types"

	"github.com/jihoon42/slot-reminder-server/internal/apigen"
	"github.com/jihoon42/slot-reminder-server/internal/dbgen"
)

// LogtimeConfig is the server side of GET /me/logtime (architecture.md §8):
// for whom the worker fills the logtime mirror, the reference marks shown
// next to a month's total, in hours and ascending, per 42 campus id
// (LOGTIME_BASELINES), and the most of one day a campus counts, per campus
// id (LOGTIME_DAILY_CAP_HOURS). Nothing about a campus is in the code.
type LogtimeConfig struct {
	Enabled       bool            // everyone (LOGTIME_ENABLED)
	PilotLogins   map[string]bool // these 42 logins whatever the switch (LOGTIME_PILOT_LOGINS, lower case)
	Baselines     map[int32][]int
	DailyCapHours map[int32]int // a campus not listed has no cap
}

// enabledFor says whether the account gets the mirror: the review account
// always (its month is seeded, not fetched from the intra, so the privacy
// policy's effective date does not bear on it), pilot logins and, once the
// switch is on, everyone. The sync makes the same choice for the two
// kinds it serves (syncer.Options.Logtime, LogtimePilotLogins).
func (c LogtimeConfig) enabledFor(isDemo bool, login string) bool {
	return isDemo || c.Enabled || c.PilotLogins[strings.ToLower(login)]
}

// baselineFor is the marks of a campus; never nil (the wire shape is an
// array), empty for a campus without marks. There is no default: the marks
// are one campus's monthly rules and would be wrong on another.
func (c LogtimeConfig) baselineFor(campusID *int32) []int {
	if campusID != nil {
		if hours, ok := c.Baselines[*campusID]; ok {
			return append([]int{}, hours...)
		}
	}
	return []int{}
}

// dailyCapFor is the campus's daily cap in hours, nil for a campus without
// one (the wire shape is nullable). Like the marks it has no default: it
// is one campus's rule (Gyeongsan's support grant counts a day up to 12
// hours), wrong for another.
func (c LogtimeConfig) dailyCapFor(campusID *int32) *int {
	if campusID != nil {
		if hours, ok := c.DailyCapHours[*campusID]; ok {
			return &hours
		}
	}
	return nil
}

// countedSeconds is what the campus counts of one day's total: the total,
// cut at the cap when there is one. The cap is a reading rule: the stored
// total is never cut (data-model.md §3.2), and the API serves both.
func countedSeconds(seconds int, capHours *int) int {
	if capHours != nil && seconds > *capHours*3600 {
		return *capHours * 3600
	}
	return seconds
}

// GetLogtime serves one month of the logtime mirror (data-model.md §5 step
// E): the daily totals the worker wrote, cut in the campus time zone, the
// same totals cut at the campus's daily cap, and the instant they count up
// to. For an account the mirror is not on for the month is empty and says
// so (enabled: false) rather than 404, so the app can tell "not for this
// account" from "not read yet" (as_of null).
func (h *handlers) GetLogtime(ctx context.Context, req apigen.GetLogtimeRequestObject) (apigen.GetLogtimeResponseObject, error) {
	p, _ := principalFrom(ctx)
	q, err := h.queries()
	if err != nil {
		return nil, err
	}
	zone, err := q.GetUserCampusZone(ctx, p.UserID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, unauthorized("invalid or expired session")
	}
	if err != nil {
		return nil, fmt.Errorf("campus zone: %w", err)
	}
	loc := h.logtimeZone(zone)
	now := h.now().In(loc)
	first := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.UTC)
	if req.Params.Month != nil {
		m, err := time.Parse("2006-01", *req.Params.Month)
		if err != nil {
			return nil, badRequest("invalid month", map[string]any{"month": "must be YYYY-MM"})
		}
		first = m
	}
	next := first.AddDate(0, 1, 0)

	capHours := h.logtime.dailyCapFor(zone.CampusID)
	out := apigen.LogtimeMonth{Month: first.Format("2006-01"), TimeZone: loc.String(), Enabled: h.logtime.enabledFor(p.IsDemo, zone.Login),
		Days: []apigen.LogtimeDay{}, BaselineHours: h.logtime.baselineFor(zone.CampusID), DailyCapHours: capHours}
	if !out.Enabled {
		return apigen.GetLogtime200JSONResponse(out), nil
	}
	rows, err := q.ListLogtimeDays(ctx, dbgen.ListLogtimeDaysParams{UserID: p.UserID, FromDay: first, ToDay: next})
	if err != nil {
		return nil, fmt.Errorf("logtime days: %w", err)
	}
	for _, r := range rows {
		seconds, counted := int(r.Seconds), countedSeconds(int(r.Seconds), capHours)
		out.Days = append(out.Days, apigen.LogtimeDay{Date: openapi_types.Date{Time: r.Day}, Seconds: seconds, CountedSeconds: counted})
		out.TotalSeconds += seconds
		out.CountedSeconds += counted
	}
	if p.IsDemo {
		// The review account has no sync; its seed is relative to the run,
		// so its totals are as fresh as the request.
		asOf := utc(h.now())
		out.AsOf = &asOf
		return apigen.GetLogtime200JSONResponse(out), nil
	}
	state, err := q.GetSyncState(ctx, p.UserID)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return nil, fmt.Errorf("sync state: %w", err)
	}
	if err == nil && state.LogtimeSyncedAt != nil {
		asOf := utc(*state.LogtimeSyncedAt)
		out.AsOf = &asOf
	}
	return apigen.GetLogtime200JSONResponse(out), nil
}

// logtimeZone is the zone the user's days are cut in, the same choice the
// sync makes (syncer.campusZone): the campus's when it loads, else the
// user's own.
func (h *handlers) logtimeZone(zone dbgen.GetUserCampusZoneRow) *time.Location {
	if zone.CampusTimeZone != nil {
		if loc, err := time.LoadLocation(*zone.CampusTimeZone); err == nil {
			return loc
		}
		h.log.Warn("unknown campus time zone; using the user's", "campus_id", zone.CampusID, "campus_time_zone", *zone.CampusTimeZone)
	}
	return h.zone(zone.UserTimezone)
}
