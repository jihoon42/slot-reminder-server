package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/jihoon42/slot-reminder-server/internal/apigen"
	"github.com/jihoon42/slot-reminder-server/internal/auth"
	"github.com/jihoon42/slot-reminder-server/internal/dbgen"
	"github.com/jihoon42/slot-reminder-server/internal/i18n"
	"github.com/jihoon42/slot-reminder-server/internal/ics"
	"github.com/jihoon42/slot-reminder-server/internal/schedule"
)

// ICS feeds (architecture.md §5.6): the app manages feed URLs, calendar
// apps fetch them. The URL's token is the credential — 32 random bytes,
// shown once, stored only as a SHA-256 — so GET /feeds/{token}.ics needs no
// session. The content is the agenda's own material for the last 30 and
// the next 90 days, rendered by internal/ics.

const (
	feedLookBehind  = 30 * 24 * time.Hour
	feedLookAhead   = 90 * 24 * time.Hour
	feedMaxAge      = 5 * time.Minute
	maxActiveFeeds  = 20 // per user: rotation is revoke + create, so more than this is a bug somewhere
	maxFeedTokenLen = 128
)

var (
	errFeedsOffline = &HTTPError{Status: http.StatusServiceUnavailable, Code: CodeInternal, Message: "feed URLs need PUBLIC_BASE_URL on this server"}
	feedTokenShape  = regexp.MustCompile(`^[A-Za-z0-9_-]+$`) // what auth.NewSecret produces
)

func (h *handlers) ListFeeds(ctx context.Context, _ apigen.ListFeedsRequestObject) (apigen.ListFeedsResponseObject, error) {
	p, _ := principalFrom(ctx)
	q, err := h.queries()
	if err != nil {
		return nil, err
	}
	rows, err := q.ListFeeds(ctx, p.UserID)
	if err != nil {
		return nil, fmt.Errorf("list feeds: %w", err)
	}
	out := make(apigen.ListFeeds200JSONResponse, 0, len(rows))
	for _, r := range rows {
		out = append(out, feedResponse(r))
	}
	return out, nil
}

func (h *handlers) CreateFeed(ctx context.Context, req apigen.CreateFeedRequestObject) (apigen.CreateFeedResponseObject, error) {
	p, _ := principalFrom(ctx)
	q, err := h.queries()
	if err != nil {
		return nil, err
	}
	if h.publicBaseURL == nil {
		return nil, errFeedsOffline
	}
	var in apigen.FeedInput
	if req.Body != nil {
		in = *req.Body
	}
	existing, err := q.ListFeeds(ctx, p.UserID)
	if err != nil {
		return nil, fmt.Errorf("list feeds: %w", err)
	}
	if len(existing) >= maxActiveFeeds {
		return nil, badRequest("too many feeds", map[string]any{"feeds": fmt.Sprintf("at most %d active feeds; revoke one first", maxActiveFeeds)})
	}
	token, err := auth.NewSecret()
	if err != nil {
		return nil, err
	}
	row, err := q.CreateFeed(ctx, dbgen.CreateFeedParams{
		UserID: p.UserID, TokenHash: auth.HashSecret(token),
		IncludeEvaluations: flag(in.IncludeEvaluations, true), IncludeSlots: flag(in.IncludeSlots, true),
		IncludeTimetable: flag(in.IncludeTimetable, false), IncludePersonal: flag(in.IncludePersonal, false),
	})
	if err != nil {
		return nil, fmt.Errorf("create feed: %w", err)
	}
	h.log.Info("feed created", "user_id", p.UserID, "feed_id", row.ID)
	return apigen.CreateFeed201JSONResponse(apigen.FeedCreated{
		Feed: feedResponse(row),
		Url:  h.publicBaseURL.JoinPath("v1", "feeds", token+".ics").String(),
	}), nil
}

func (h *handlers) RevokeFeed(ctx context.Context, req apigen.RevokeFeedRequestObject) (apigen.RevokeFeedResponseObject, error) {
	p, _ := principalFrom(ctx)
	q, err := h.queries()
	if err != nil {
		return nil, err
	}
	n, err := q.RevokeFeed(ctx, dbgen.RevokeFeedParams{ID: req.FeedId, UserID: p.UserID})
	if err != nil {
		return nil, fmt.Errorf("revoke feed: %w", err)
	}
	if n == 0 {
		return nil, errNotFound
	}
	h.log.Info("feed revoked", "user_id", p.UserID, "feed_id", req.FeedId)
	return apigen.RevokeFeed204Response{}, nil
}

// GetFeedCalendar is public: a wrong token is simply "not found", whatever
// is wrong with it.
func (h *handlers) GetFeedCalendar(ctx context.Context, req apigen.GetFeedCalendarRequestObject) (apigen.GetFeedCalendarResponseObject, error) {
	q, err := h.queries()
	if err != nil {
		return nil, err
	}
	if len(req.Token) > maxFeedTokenLen || !feedTokenShape.MatchString(req.Token) {
		return nil, errNotFound
	}
	feed, err := q.GetFeedByTokenHash(ctx, auth.HashSecret(req.Token))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, errNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("feed lookup: %w", err)
	}
	now := h.now()
	from, to := now.Add(-feedLookBehind), now.Add(feedLookAhead)
	loc := h.zone(feed.Timezone)
	classes, events, evals, windows, err := h.sources(ctx, q, feed.UserID, loc, from, to, sourceOpts{
		classes: feed.IncludeTimetable, events: feed.IncludePersonal, evals: feed.IncludeEvaluations, windows: feed.IncludeSlots,
		cancelled: true, // shown once more as STATUS:CANCELLED while inside the window
	})
	if err != nil {
		return nil, err
	}
	host := ""
	if h.publicBaseURL != nil {
		host = h.publicBaseURL.Hostname()
	}
	body := ics.Render(ics.Calendar{Host: host, UserID: feed.UserID, Locale: i18n.Match(feed.Locale), Location: loc, Now: now,
		Items: schedule.Merge(from, to, classes, events, evals, windows)})
	if err := q.TouchFeed(ctx, feed.ID); err != nil {
		h.log.Warn("feed: touch last_fetched_at", "feed_id", feed.ID, "err", err) // the calendar still goes out
	}
	return calendarResponse{body: body}, nil
}

// calendarResponse is the 200 of GET /feeds/{token}.ics: the generated
// response type cannot set the cache header or the charset, so this one
// implements the response interface itself.
type calendarResponse struct{ body []byte }

func (r calendarResponse) VisitGetFeedCalendarResponse(w http.ResponseWriter) error {
	w.Header().Set("Content-Type", "text/calendar; charset=utf-8")
	w.Header().Set("Cache-Control", "private, max-age="+strconv.Itoa(int(feedMaxAge/time.Second)))
	w.Header().Set("Content-Length", strconv.Itoa(len(r.body)))
	w.WriteHeader(http.StatusOK)
	_, err := w.Write(r.body)
	return err
}

func feedResponse(f dbgen.CalendarFeed) apigen.Feed {
	return apigen.Feed{Id: f.ID, CreatedAt: utc(f.CreatedAt), LastFetchedAt: utcPtr(f.LastFetchedAt),
		IncludeEvaluations: &f.IncludeEvaluations, IncludeSlots: &f.IncludeSlots,
		IncludeTimetable: &f.IncludeTimetable, IncludePersonal: &f.IncludePersonal}
}

// flag applies the spec's default for an omitted boolean.
func flag(v *bool, def bool) bool {
	if v == nil {
		return def
	}
	return *v
}
