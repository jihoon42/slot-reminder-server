package api

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/jihoon42/slot-reminder-server/internal/apigen"
	"github.com/jihoon42/slot-reminder-server/internal/dbgen"
	"github.com/jihoon42/slot-reminder-server/internal/schedule"
)

// One-off personal events. PATCH takes the same body as POST (every
// required field present), so it replaces the event as a whole.

func (h *handlers) ListEvents(ctx context.Context, req apigen.ListEventsRequestObject) (apigen.ListEventsResponseObject, error) {
	p, _ := principalFrom(ctx)
	q, err := h.queries()
	if err != nil {
		return nil, err
	}
	from, to, err := timeRange(req.Params.From, req.Params.To)
	if err != nil {
		return nil, err
	}
	rows, err := q.ListPersonalEvents(ctx, dbgen.ListPersonalEventsParams{UserID: p.UserID, FromTs: from, ToTs: to})
	if err != nil {
		return nil, fmt.Errorf("list events: %w", err)
	}
	out := make(apigen.ListEvents200JSONResponse, 0, len(rows))
	for _, r := range rows {
		out = append(out, eventResponse(schedule.Event{ID: r.ID, Title: r.Title, StartsAt: r.StartsAt, EndsAt: r.EndsAt, AllDay: r.AllDay,
			Location: r.Location, Memo: r.Memo, Color: r.Color}))
	}
	return out, nil
}

func (h *handlers) CreateEvent(ctx context.Context, req apigen.CreateEventRequestObject) (apigen.CreateEventResponseObject, error) {
	p, _ := principalFrom(ctx)
	q, err := h.queries()
	if err != nil {
		return nil, err
	}
	if req.Body == nil {
		return nil, badRequest("body is required", nil)
	}
	in, err := eventInput(*req.Body, h.zone(p.Timezone))
	if err != nil {
		return nil, err
	}
	row, err := q.CreatePersonalEvent(ctx, dbgen.CreatePersonalEventParams{UserID: p.UserID, Title: in.title, StartsAt: in.startsAt, EndsAt: in.endsAt,
		AllDay: in.allDay, Location: in.location, Memo: in.memo, Color: in.color})
	if err != nil {
		return nil, fmt.Errorf("create event: %w", err)
	}
	return apigen.CreateEvent201JSONResponse(eventResponse(eventFromRow(row))), nil
}

func (h *handlers) UpdateEvent(ctx context.Context, req apigen.UpdateEventRequestObject) (apigen.UpdateEventResponseObject, error) {
	p, _ := principalFrom(ctx)
	q, err := h.queries()
	if err != nil {
		return nil, err
	}
	if req.Body == nil {
		return nil, badRequest("body is required", nil)
	}
	in, err := eventInput(*req.Body, h.zone(p.Timezone))
	if err != nil {
		return nil, err
	}
	row, err := q.UpdatePersonalEvent(ctx, dbgen.UpdatePersonalEventParams{ID: req.EventId, UserID: p.UserID, Title: in.title, StartsAt: in.startsAt,
		EndsAt: in.endsAt, AllDay: in.allDay, Location: in.location, Memo: in.memo, Color: in.color})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, errNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("update event: %w", err)
	}
	return apigen.UpdateEvent200JSONResponse(eventResponse(eventFromRow(row))), nil
}

func (h *handlers) DeleteEvent(ctx context.Context, req apigen.DeleteEventRequestObject) (apigen.DeleteEventResponseObject, error) {
	p, _ := principalFrom(ctx)
	q, err := h.queries()
	if err != nil {
		return nil, err
	}
	n, err := q.DeletePersonalEvent(ctx, dbgen.DeletePersonalEventParams{ID: req.EventId, UserID: p.UserID})
	if err != nil {
		return nil, fmt.Errorf("delete event: %w", err)
	}
	if n == 0 {
		return nil, errNotFound
	}
	return apigen.DeleteEvent204Response{}, nil
}

type eventFields struct {
	title                 string
	startsAt, endsAt      time.Time
	allDay                bool
	location, memo, color *string
}

// eventInput validates a PersonalEventInput. An all-day event must start
// and end on local midnights in the user's zone (data-model.md §3.3): the
// app computes the bounds, the server only checks them.
func eventInput(in apigen.PersonalEventInput, loc *time.Location) (eventFields, error) {
	var f eventFields
	details := map[string]any{}
	f.title = strings.TrimSpace(in.Title)
	if f.title == "" || runeLen(f.title) > maxTitleLen {
		details["title"] = fmt.Sprintf("must be 1 to %d characters", maxTitleLen)
	}
	f.startsAt, f.endsAt = in.StartsAt, in.EndsAt
	switch {
	case f.startsAt.IsZero() || f.endsAt.IsZero():
		details["starts_at"] = "starts_at and ends_at are required"
	case !f.endsAt.After(f.startsAt):
		details["ends_at"] = "must be after starts_at"
	}
	f.allDay = in.AllDay != nil && *in.AllDay
	if f.allDay && len(details) == 0 && (!localMidnight(f.startsAt, loc) || !localMidnight(f.endsAt, loc)) {
		details["all_day"] = "an all-day event must start and end at local midnight (" + loc.String() + ")"
	}
	f.location = boundedField(in.Location, maxLocationLen, details, "location")
	f.memo = boundedField(in.Memo, maxMemoLen, details, "memo")
	f.color = colorField(in.Color, details, "color")
	if len(details) > 0 {
		return f, badRequest("invalid event", details)
	}
	return f, nil
}

func localMidnight(t time.Time, loc *time.Location) bool {
	lt := t.In(loc)
	return lt.Hour() == 0 && lt.Minute() == 0 && lt.Second() == 0 && lt.Nanosecond() == 0
}

func eventFromRow(r dbgen.PersonalEvent) schedule.Event {
	return schedule.Event{ID: r.ID, Title: r.Title, StartsAt: r.StartsAt, EndsAt: r.EndsAt, AllDay: r.AllDay, Location: r.Location, Memo: r.Memo, Color: r.Color}
}
