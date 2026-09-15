package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/jihoon42/slot-reminder-server/internal/apigen"
	"github.com/jihoon42/slot-reminder-server/internal/dbgen"
)

// Devices, notification settings and the notification history: thin
// handlers over the sqlc queries (architecture.md §4: api → dbgen). Every
// query carries WHERE user_id = <principal>, so ownership never depends on
// handler logic.

const (
	maxLeadMinutes  = 10080 // one week, as the spec says
	maxLeads        = 10
	defaultPageSize = 30
	maxPageSize     = 100
)

var errNoDatabase = &HTTPError{Status: http.StatusServiceUnavailable, Code: CodeInternal, Message: "database is not configured on this server"}

func (h *handlers) queries() (*dbgen.Queries, error) {
	if h.q == nil {
		return nil, errNoDatabase
	}
	return h.q, nil
}

// ---------------------------------------------------------------- devices

func (h *handlers) RegisterDevice(ctx context.Context, req apigen.RegisterDeviceRequestObject) (apigen.RegisterDeviceResponseObject, error) {
	p, _ := principalFrom(ctx)
	q, err := h.queries()
	if err != nil {
		return nil, err
	}
	if req.Body == nil {
		return nil, badRequest("body is required", nil)
	}
	in := req.Body
	if !in.Platform.Valid() {
		return nil, badRequest("invalid platform", map[string]any{"platform": "must be ios or android"})
	}
	params := dbgen.UpsertDeviceParams{
		UserID: p.UserID, InstallID: req.InstallId.String(), Platform: string(in.Platform), PushEnabled: in.PushEnabled,
		AppVersion: trimmed(in.AppVersion), OsVersion: trimmed(in.OsVersion),
	}
	params.PushToken = trimmed(in.PushToken)
	if in.PushEnv != nil {
		if !in.PushEnv.Valid() {
			return nil, badRequest("invalid push_env", map[string]any{"push_env": "must be sandbox or production"})
		}
		env := string(*in.PushEnv)
		params.PushEnv = &env
	}
	switch in.Platform {
	case apigen.Ios:
		if params.PushToken != nil && params.PushEnv == nil {
			return nil, badRequest("push_env is required with an iOS push token", map[string]any{"push_env": "required"})
		}
	case apigen.Android:
		if params.PushEnv != nil {
			return nil, badRequest("push_env is iOS only", map[string]any{"push_env": "must be null for android"})
		}
	}
	if tz := trimmed(in.Timezone); tz != nil {
		if _, err := time.LoadLocation(*tz); err != nil || *tz == "Local" {
			return nil, badRequest("invalid timezone", map[string]any{"timezone": "must be an IANA zone name like Asia/Seoul"})
		}
		params.Timezone = tz
	}
	if params.PushToken != nil {
		// The token index is (platform, push_token): a reinstall that kept
		// its token under a new install id must not be refused.
		if err := q.ReleasePushToken(ctx, dbgen.ReleasePushTokenParams{Platform: params.Platform, PushToken: *params.PushToken, InstallID: params.InstallID}); err != nil {
			return nil, fmt.Errorf("release push token: %w", err)
		}
	}
	row, err := q.UpsertDevice(ctx, params)
	if err != nil {
		return nil, fmt.Errorf("upsert device: %w", err)
	}
	return apigen.RegisterDevice200JSONResponse(deviceResponse(row)), nil
}

func (h *handlers) UnregisterDevice(ctx context.Context, req apigen.UnregisterDeviceRequestObject) (apigen.UnregisterDeviceResponseObject, error) {
	p, _ := principalFrom(ctx)
	q, err := h.queries()
	if err != nil {
		return nil, err
	}
	// Idempotent: an install that is already gone is the state asked for.
	if _, err := q.DeleteDevice(ctx, dbgen.DeleteDeviceParams{UserID: p.UserID, InstallID: req.InstallId.String()}); err != nil {
		return nil, fmt.Errorf("delete device: %w", err)
	}
	return apigen.UnregisterDevice204Response{}, nil
}

func deviceResponse(d dbgen.Device) apigen.Device {
	out := apigen.Device{
		Id: d.ID, Platform: apigen.Platform(d.Platform), PushEnabled: d.PushEnabled, PushToken: d.PushToken,
		AppVersion: d.AppVersion, OsVersion: d.OsVersion, Timezone: d.Timezone,
		LastSeenAt: utc(d.LastSeenAt), InvalidatedAt: utcPtr(d.InvalidatedAt),
	}
	_ = out.InstallId.UnmarshalText([]byte(d.InstallID))
	if d.PushEnv != nil {
		env := apigen.DevicePushEnv(*d.PushEnv)
		out.PushEnv = &env
	}
	return out
}

// ---------------------------------------------------------------- settings

func (h *handlers) GetNotificationSettings(ctx context.Context, _ apigen.GetNotificationSettingsRequestObject) (apigen.GetNotificationSettingsResponseObject, error) {
	p, _ := principalFrom(ctx)
	q, err := h.queries()
	if err != nil {
		return nil, err
	}
	row, err := h.loadSettings(ctx, q, p.UserID)
	if err != nil {
		return nil, err
	}
	return apigen.GetNotificationSettings200JSONResponse(settingsResponse(row)), nil
}

func (h *handlers) UpdateNotificationSettings(ctx context.Context, req apigen.UpdateNotificationSettingsRequestObject) (apigen.UpdateNotificationSettingsResponseObject, error) {
	p, _ := principalFrom(ctx)
	q, err := h.queries()
	if err != nil {
		return nil, err
	}
	if req.Body == nil {
		return nil, badRequest("body is required", nil)
	}
	params, err := settingsParams(p.UserID, *req.Body)
	if err != nil {
		return nil, err
	}
	if err := q.EnsureNotificationSettings(ctx, p.UserID); err != nil {
		return nil, fmt.Errorf("ensure settings: %w", err)
	}
	row, err := q.UpdateNotificationSettings(ctx, params)
	if err != nil {
		return nil, fmt.Errorf("update settings: %w", err)
	}
	return apigen.UpdateNotificationSettings200JSONResponse(settingsResponse(row)), nil
}

func (h *handlers) loadSettings(ctx context.Context, q *dbgen.Queries, userID int64) (dbgen.NotificationSetting, error) {
	row, err := q.GetNotificationSettings(ctx, userID)
	if errors.Is(err, pgx.ErrNoRows) {
		// Created at login; a user from before that rule gets the defaults now.
		if err := q.EnsureNotificationSettings(ctx, userID); err != nil {
			return row, fmt.Errorf("ensure settings: %w", err)
		}
		row, err = q.GetNotificationSettings(ctx, userID)
	}
	if err != nil {
		return row, fmt.Errorf("get settings: %w", err)
	}
	return row, nil
}

// settingsParams validates a PUT body. PUT replaces the whole row: a field
// the client leaves out counts as off / empty (the generated decoder does
// not enforce the spec's required list). Leads are deduplicated and sorted
// descending so the stored form is canonical.
func settingsParams(userID int64, in apigen.NotificationSettings) (dbgen.UpdateNotificationSettingsParams, error) {
	var out dbgen.UpdateNotificationSettingsParams
	details := map[string]any{}
	leads := func(name string, values []int) []int32 {
		if len(values) > maxLeads {
			details[name] = fmt.Sprintf("at most %d entries", maxLeads)
			return nil
		}
		seen := map[int]bool{}
		var res []int32
		for _, v := range values {
			if v < 1 || v > maxLeadMinutes {
				details[name] = fmt.Sprintf("each entry must be between 1 and %d minutes", maxLeadMinutes)
				return nil
			}
			if !seen[v] {
				seen[v] = true
				res = append(res, int32(v))
			}
		}
		sort.Slice(res, func(i, j int) bool { return res[i] > res[j] })
		if res == nil {
			res = []int32{}
		}
		return res
	}
	out.EvalReminderLeads = leads("eval_reminder_leads", in.EvalReminderLeads)
	out.SlotReminderLeads = leads("slot_reminder_leads", in.SlotReminderLeads)
	out.NotifyEvalCreated, out.NotifyEvalCancelled, out.NotifyConflict = in.NotifyEvalCreated, in.NotifyEvalCancelled, in.NotifyConflict
	if in.DailyDigestMinute != nil {
		if m := *in.DailyDigestMinute; m < 0 || m > 1439 {
			details["daily_digest_minute"] = "must be between 0 and 1439"
		} else {
			v := int16(m)
			out.DailyDigestMinute = &v
		}
	}
	if in.QuietHours != nil {
		s, e := in.QuietHours.StartMinute, in.QuietHours.EndMinute
		switch {
		case s < 0 || s > 1439 || e < 0 || e > 1439:
			details["quiet_hours"] = "minutes must be between 0 and 1439"
		case s == e:
			details["quiet_hours"] = "start and end must differ (omit quiet_hours to turn it off)"
		default:
			sv, ev := int16(s), int16(e)
			out.QuietHoursStartMinute, out.QuietHoursEndMinute = &sv, &ev
		}
	}
	if len(details) > 0 {
		return out, badRequest("invalid settings", details)
	}
	out.UserID = userID
	return out, nil
}

func settingsResponse(s dbgen.NotificationSetting) apigen.NotificationSettings {
	out := apigen.NotificationSettings{
		EvalReminderLeads: ints(s.EvalReminderLeads), SlotReminderLeads: ints(s.SlotReminderLeads),
		NotifyEvalCreated: s.NotifyEvalCreated, NotifyEvalCancelled: s.NotifyEvalCancelled, NotifyConflict: s.NotifyConflict,
	}
	if s.DailyDigestMinute != nil {
		m := int(*s.DailyDigestMinute)
		out.DailyDigestMinute = &m
	}
	if s.QuietHoursStartMinute != nil && s.QuietHoursEndMinute != nil {
		out.QuietHours = &apigen.QuietHours{StartMinute: int(*s.QuietHoursStartMinute), EndMinute: int(*s.QuietHoursEndMinute)}
	}
	return out
}

// ---------------------------------------------------------------- history

func (h *handlers) ListNotifications(ctx context.Context, req apigen.ListNotificationsRequestObject) (apigen.ListNotificationsResponseObject, error) {
	p, _ := principalFrom(ctx)
	q, err := h.queries()
	if err != nil {
		return nil, err
	}
	limit, offset := defaultPageSize, 0
	if req.Params.Limit != nil {
		if *req.Params.Limit < 1 || *req.Params.Limit > maxPageSize {
			return nil, badRequest("invalid limit", map[string]any{"limit": fmt.Sprintf("must be between 1 and %d", maxPageSize)})
		}
		limit = *req.Params.Limit
	}
	if req.Params.Offset != nil {
		if *req.Params.Offset < 0 {
			return nil, badRequest("invalid offset", map[string]any{"offset": "must not be negative"})
		}
		offset = *req.Params.Offset
	}
	// One extra row tells whether there is a next page.
	rows, err := q.ListNotificationHistory(ctx, dbgen.ListNotificationHistoryParams{UserID: p.UserID, Skip: int32(offset), MaxRows: int32(limit + 1)})
	if err != nil {
		return nil, fmt.Errorf("list notifications: %w", err)
	}
	page := apigen.NotificationPage{Items: []apigen.Notification{}}
	if len(rows) > limit {
		next := offset + limit
		page.NextOffset = &next
		rows = rows[:limit]
	}
	for _, r := range rows {
		page.Items = append(page.Items, notificationResponse(r))
	}
	return apigen.ListNotifications200JSONResponse(page), nil
}

func notificationResponse(r dbgen.ListNotificationHistoryRow) apigen.Notification {
	out := apigen.Notification{
		Id: r.ID, Kind: apigen.NotificationKind(r.Kind), Title: r.Title, Body: r.Body, Status: apigen.NotificationStatus(r.Status),
		ScheduledFor: utc(r.ScheduledFor), SentAt: utcPtr(r.SentAt), CreatedAt: utc(r.CreatedAt),
	}
	if len(r.Data) > 0 {
		var data map[string]any
		if err := json.Unmarshal(r.Data, &data); err == nil && len(data) > 0 {
			out.Data = &data
		}
	}
	return out
}

// ---------------------------------------------------------------- helpers

// trimmed returns nil for a missing or blank string.
func trimmed(s *string) *string {
	if s == nil {
		return nil
	}
	v := strings.TrimSpace(*s)
	if v == "" {
		return nil
	}
	return &v
}

func ints(v []int32) []int {
	out := make([]int, 0, len(v))
	for _, x := range v {
		out = append(out, int(x))
	}
	return out
}

func utcPtr(t *time.Time) *time.Time {
	if t == nil {
		return nil
	}
	u := utc(*t)
	return &u
}
