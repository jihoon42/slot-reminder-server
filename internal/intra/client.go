package intra

import (
	"context"
	"encoding/json"
	"errors"
	"expvar"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const (
	// DefaultBaseURL is the intra API origin. Tests point the client at an
	// httptest server instead.
	DefaultBaseURL = "https://api.intra.42.fr"

	// PageSize is the largest page the intra serves (page[size] caps at 100).
	PageSize = 100

	// DefaultMaxPages caps a paginated call. 500 slot chunks are 125 hours of
	// availability inside the sync horizon, far more than anyone opens; a
	// user who still exceeds it gets a Truncated list, never silent loss.
	DefaultMaxPages = 5

	maxBodyBytes = 16 << 20
	userAgent    = "slotreminder (+https://github.com/jihoon42/slot-reminder-server)"
)

var (
	callsTotal      = expvar.NewInt("intra_calls_total")
	rateLimitTotal  = expvar.NewInt("intra_429_total")
	budgetRemaining = expvar.NewInt("intra_budget_remaining")
)

// Source is the read-only view of the intra for one user. The sync engine and
// the login flow depend on this interface only; Client.WithToken and Fixture
// implement it.
type Source interface {
	// Me is GET /v2/me.
	Me(ctx context.Context) (Me, error)
	// UpcomingScaleTeams is GET /v2/me/scale_teams?filter[future]=true: the
	// user's booked, not yet completed evaluations in both roles, with no
	// horizon. Probe-verified (2026-10-08): this is the only list that has
	// them — the users/{id} list below leaves them out even when its range
	// covers them. Seen from the corrector the object has no team at all and
	// the correcteds are "invisible" until the evaluation starts.
	UpcomingScaleTeams(ctx context.Context) (List[ScaleTeam], error)
	// ScaleTeams is GET /v2/users/{userID}/scale_teams?range[begin_at]=from,to:
	// the user's completed (filled) evaluations in both roles. Probe-verified
	// (2026-10-08): only filled ones come back, so the sync uses it to watch
	// an evaluation it already knows turn into a result (team, mark, flag).
	ScaleTeams(ctx context.Context, userID int64, from, to time.Time) (List[ScaleTeam], error)
	// ScaleTeamHistory is GET /v2/users/{userID}/scale_teams with no range:
	// the user's whole completed history, oldest page first, up to the page
	// cap (Truncated beyond it), reduced to its (scale.id, team.project_id)
	// pairs by a lenient decoder that leaves out (Skipped) every object
	// without a usable pair instead of failing. The sync reads it once per
	// user for the scale → project harvest (data-model.md §5 step D);
	// nothing in it is mirrored.
	ScaleTeamHistory(ctx context.Context, userID int64) (List[ScalePair], error)
	// Slots is GET /v2/me/slots?range[begin_at]=from,to. Always ranged: without
	// parameters the intra returns the user's whole history (860 chunks in the
	// probe).
	Slots(ctx context.Context, from, to time.Time) (List[Slot], error)
	// Locations is GET /v2/users/{userID}/locations?range[begin_at]=from,to:
	// the user's sessions at campus computers that began inside the range,
	// through a lenient decoder (Skipped). The sync reads the current
	// campus month of them for the logtime mirror (data-model.md §5 step E).
	// /v2/users/{id}/locations_stats would give the totals directly but is
	// 403 for a student token (probe 2026-10-13).
	Locations(ctx context.Context, userID int64, from, to time.Time) (List[Location], error)
	// Project is GET /v2/projects/{id}.
	Project(ctx context.Context, id int64) (Project, error)
}

// AppSource is the intra as the application itself sees it, with its own
// token (the client_credentials grant, oauth.go) rather than a user's. It
// exists for the one list a student token cannot read, the user's exam
// registrations. The application token can read anyone's exams, so the
// sync only ever asks about the user it is syncing, by that user's own 42
// id, and nothing else is read with it (architecture.md §6). Client.App
// and Fixture implement it.
type AppSource interface {
	// UserExams is GET /v2/users/{userID}/exams?range[begin_at]=from,to: the
	// exam sessions the user is registered for that begin inside the
	// range (probe 2026-10-14: the user's list is the registrations, the
	// campus list every session), through a lenient decoder (Skipped).
	UserExams(ctx context.Context, userID int64, from, to time.Time) (List[Exam], error)
}

// Client talks to the intra on behalf of one registered application. Create
// one per process and share it: the Limiter inside is the application's rate
// budget, and the application token (App) is cached in it.
type Client struct {
	baseURL      string
	http         *http.Client
	clientID     string
	clientSecret string
	limiter      *Limiter
	maxPages     int
	log          *slog.Logger
	app          appToken
}

// Option configures a Client.
type Option func(*Client)

// WithBaseURL replaces the intra origin (tests).
func WithBaseURL(u string) Option { return func(c *Client) { c.baseURL = strings.TrimRight(u, "/") } }

// WithHTTPClient replaces the HTTP client (default: 20 s timeout).
func WithHTTPClient(h *http.Client) Option { return func(c *Client) { c.http = h } }

// WithLimiter shares an existing limiter.
func WithLimiter(l *Limiter) Option { return func(c *Client) { c.limiter = l } }

// WithMaxPages sets the page cap for paginated calls.
func WithMaxPages(n int) Option { return func(c *Client) { c.maxPages = n } }

// WithLogger sets the logger (default slog.Default()).
func WithLogger(l *slog.Logger) Option { return func(c *Client) { c.log = l } }

// New returns a client for the application identified by clientID/secret.
func New(clientID, clientSecret string, opts ...Option) *Client {
	c := &Client{
		baseURL:      DefaultBaseURL,
		http:         &http.Client{Timeout: 20 * time.Second},
		clientID:     clientID,
		clientSecret: clientSecret,
		limiter:      NewLimiter(),
		maxPages:     DefaultMaxPages,
		log:          slog.Default(),
	}
	for _, o := range opts {
		o(c)
	}
	if c.maxPages < 1 {
		c.maxPages = 1
	}
	return c
}

// Limiter exposes the shared rate limiter (the scheduler reads Budget).
func (c *Client) Limiter() *Limiter { return c.limiter }

// WithToken binds a user's access token. The returned Source is cheap and
// safe to discard; bind again after a refresh.
func (c *Client) WithToken(accessToken string) Source {
	return &userSource{c: c, token: accessToken}
}

// App is the intra as the application: the reads made with the
// application token, through the same limiter as every other call.
func (c *Client) App() AppSource {
	return &appSource{c: c}
}

type userSource struct {
	c     *Client
	token string
}

type appSource struct {
	c *Client
}

func (a *appSource) UserExams(ctx context.Context, userID int64, from, to time.Time) (List[Exam], error) {
	path := "/v2/users/" + strconv.FormatInt(userID, 10) + "/exams"
	items, total, truncated, err := a.c.appGetPages(ctx, path, url.Values{"range[begin_at]": {rangeParam(from, to)}})
	if err != nil {
		return List[Exam]{}, err
	}
	exams, skipped := decodeExams(items)
	return List[Exam]{Items: exams, Total: total, Truncated: truncated, Skipped: skipped}, nil
}

// appGetPages is getPages with the application token: fetched when there
// is none, and fetched once more when the intra answers 401 to it (the
// token was revoked before its expiry), after which the call is made again.
func (c *Client) appGetPages(ctx context.Context, path string, query url.Values) (items []json.RawMessage, total int, truncated bool, err error) {
	tok, err := c.appAccessToken(ctx, "")
	if err != nil {
		return nil, 0, false, err
	}
	items, total, truncated, err = c.getPages(ctx, tok, path, query)
	if errors.Is(err, ErrUnauthorized) {
		if tok, err = c.appAccessToken(ctx, tok); err != nil {
			return nil, 0, false, err
		}
		items, total, truncated, err = c.getPages(ctx, tok, path, query)
	}
	return items, total, truncated, err
}

func (u *userSource) Me(ctx context.Context) (Me, error) {
	r, err := u.c.get(ctx, u.token, "/v2/me", nil)
	if err != nil {
		return Me{}, err
	}
	m, err := decodeMe(r.body)
	if err != nil {
		return Me{}, &Error{Kind: KindPermanent, Op: "GET /v2/me", Status: r.status, Err: err}
	}
	return m, nil
}

func (u *userSource) UpcomingScaleTeams(ctx context.Context) (List[ScaleTeam], error) {
	const path = "/v2/me/scale_teams"
	items, total, truncated, err := u.c.getPages(ctx, u.token, path, url.Values{"filter[future]": {"true"}})
	if err != nil {
		return List[ScaleTeam]{}, err
	}
	teams, err := decodeScaleTeams(items)
	if err != nil {
		return List[ScaleTeam]{}, &Error{Kind: KindPermanent, Op: "GET " + path, Err: err}
	}
	return List[ScaleTeam]{Items: teams, Total: total, Truncated: truncated}, nil
}

func (u *userSource) ScaleTeams(ctx context.Context, userID int64, from, to time.Time) (List[ScaleTeam], error) {
	path := "/v2/users/" + strconv.FormatInt(userID, 10) + "/scale_teams"
	items, total, truncated, err := u.c.getPages(ctx, u.token, path, url.Values{"range[begin_at]": {rangeParam(from, to)}})
	if err != nil {
		return List[ScaleTeam]{}, err
	}
	teams, err := decodeScaleTeams(items)
	if err != nil {
		return List[ScaleTeam]{}, &Error{Kind: KindPermanent, Op: "GET " + path, Err: err}
	}
	return List[ScaleTeam]{Items: teams, Total: total, Truncated: truncated}, nil
}

func (u *userSource) ScaleTeamHistory(ctx context.Context, userID int64) (List[ScalePair], error) {
	path := "/v2/users/" + strconv.FormatInt(userID, 10) + "/scale_teams"
	items, total, truncated, err := u.c.getPages(ctx, u.token, path, nil)
	if err != nil {
		return List[ScalePair]{}, err
	}
	pairs, skipped := decodeScalePairs(items)
	return List[ScalePair]{Items: pairs, Total: total, Truncated: truncated, Skipped: skipped}, nil
}

func (u *userSource) Slots(ctx context.Context, from, to time.Time) (List[Slot], error) {
	const path = "/v2/me/slots"
	items, total, truncated, err := u.c.getPages(ctx, u.token, path, url.Values{"range[begin_at]": {rangeParam(from, to)}})
	if err != nil {
		return List[Slot]{}, err
	}
	slots, err := decodeSlots(items)
	if err != nil {
		return List[Slot]{}, &Error{Kind: KindPermanent, Op: "GET " + path, Err: err}
	}
	return List[Slot]{Items: slots, Total: total, Truncated: truncated}, nil
}

func (u *userSource) Locations(ctx context.Context, userID int64, from, to time.Time) (List[Location], error) {
	path := "/v2/users/" + strconv.FormatInt(userID, 10) + "/locations"
	items, total, truncated, err := u.c.getPages(ctx, u.token, path, url.Values{"range[begin_at]": {rangeParam(from, to)}})
	if err != nil {
		return List[Location]{}, err
	}
	locations, skipped := decodeLocations(items)
	return List[Location]{Items: locations, Total: total, Truncated: truncated, Skipped: skipped}, nil
}

func (u *userSource) Project(ctx context.Context, id int64) (Project, error) {
	path := "/v2/projects/" + strconv.FormatInt(id, 10)
	r, err := u.c.get(ctx, u.token, path, nil)
	if err != nil {
		return Project{}, err
	}
	p, err := decodeProject(r.body)
	if err != nil {
		return Project{}, &Error{Kind: KindPermanent, Op: "GET " + path, Status: r.status, Err: err}
	}
	return p, nil
}

// rangeParam formats a range[...] filter the way the intra expects
// (probe-verified): two RFC 3339 instants separated by a comma.
func rangeParam(from, to time.Time) string {
	return from.UTC().Format(time.RFC3339) + "," + to.UTC().Format(time.RFC3339)
}

// ---------------------------------------------------------------- transport

type response struct {
	status int
	header http.Header
	body   []byte
}

// get performs one authenticated GET through the limiter and classifies the
// outcome. It returns the response only for 2xx.
func (c *Client) get(ctx context.Context, token, path string, query url.Values) (*response, error) {
	u := c.baseURL + path
	if len(query) > 0 {
		u += "?" + query.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, &Error{Kind: KindPermanent, Op: "GET " + path, Err: err}
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/json")
	return c.do(req, "GET "+path)
}

// do sends any request through the limiter. op names the call in errors and
// logs without its query string (which may carry ranges but never tokens).
// On an HTTP error the response is returned alongside the *Error so callers
// that need the full body (the token endpoint) can inspect it.
func (c *Client) do(req *http.Request, op string) (*response, error) {
	ctx := req.Context()
	if err := c.limiter.Acquire(ctx); err != nil {
		if ctx.Err() != nil {
			return nil, &Error{Kind: KindTransient, Op: op, Err: ctx.Err()}
		}
		var e *Error
		if errors.As(err, &e) {
			e.Op = op
			return nil, e
		}
		return nil, &Error{Kind: KindRateLimited, Op: op, Err: err}
	}
	req.Header.Set("User-Agent", userAgent)
	start := time.Now()
	callsTotal.Add(1)
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, &Error{Kind: KindTransient, Op: op, Err: err}
	}
	defer resp.Body.Close()
	body, readErr := io.ReadAll(io.LimitReader(resp.Body, maxBodyBytes))
	c.limiter.Observe(resp.StatusCode, resp.Header)
	budgetRemaining.Set(int64(c.limiter.Budget()))
	c.log.Debug("intra call", "op", op, "status", resp.StatusCode, "bytes", len(body),
		"duration_ms", time.Since(start).Milliseconds(),
		"hourly_remaining", resp.Header.Get("X-Hourly-Ratelimit-Remaining"))
	if readErr != nil {
		return nil, &Error{Kind: KindTransient, Op: op, Status: resp.StatusCode, Err: readErr}
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		e := &Error{Kind: kindForStatus(resp.StatusCode), Op: op, Status: resp.StatusCode, Body: snippet(body)}
		if e.Kind == KindRateLimited {
			rateLimitTotal.Add(1)
			e.RetryAfter, _ = retryAfter(resp.Header, time.Now())
			if e.RetryAfter == 0 {
				e.RetryAfter = DefaultCooldown
			}
		}
		return &response{status: resp.StatusCode, header: resp.Header, body: body}, e
	}
	return &response{status: resp.StatusCode, header: resp.Header, body: body}, nil
}

// getPages follows page[number] until the last page, the page cap, or an
// error. total is X-Total from the first page (0 when absent); truncated
// reports that the cap cut the list short.
func (c *Client) getPages(ctx context.Context, token, path string, query url.Values) (items []json.RawMessage, total int, truncated bool, err error) {
	q := url.Values{}
	for k, v := range query {
		q[k] = v
	}
	q.Set("page[size]", strconv.Itoa(PageSize))
	for page := 1; page <= c.maxPages; page++ {
		q.Set("page[number]", strconv.Itoa(page))
		r, err := c.get(ctx, token, path, q)
		if err != nil {
			return nil, 0, false, err
		}
		var chunk []json.RawMessage
		if err := json.Unmarshal(r.body, &chunk); err != nil {
			return nil, 0, false, &Error{Kind: KindPermanent, Op: "GET " + path, Status: r.status,
				Err: fmt.Errorf("page %d is not a JSON array: %w", page, err), Body: snippet(r.body)}
		}
		if page == 1 {
			total, _ = headerInt(r.header, "X-Total")
		}
		items = append(items, chunk...)
		if len(chunk) < PageSize || (total > 0 && len(items) >= total) {
			return items, max(total, len(items)), false, nil
		}
	}
	c.log.Warn("intra list truncated by the page cap", "op", "GET "+path,
		"pages", c.maxPages, "fetched", len(items), "x_total", total)
	return items, max(total, len(items)), true, nil
}

func snippet(body []byte) string {
	const n = 400
	s := strings.TrimSpace(string(body))
	if len(s) > n {
		return s[:n] + "…"
	}
	return s
}
