// intra-probe checks the assumptions the slot-reminder data model makes about
// the 42 intra API against real responses for one user.
//
// It runs the OAuth authorization-code flow locally (browser + localhost
// callback), calls a handful of endpoints, saves every raw response under
// <out>/raw/, and writes <out>/report.md with one verdict per assumption
// (see docs/data-model.md, section 9). Items 12–14 (explore.go) are
// exploration rather than assumptions: scale → project, events, exams.
// Item 16 (logtime.go) reads the logtime endpoints. Item 15 (write.go) is the
// only thing that ever writes to the intra — a disposable slot created and
// deleted in the same run — and it is off unless -write is given; every
// write waits for a typed "yes".
//
// Standard library only, so it builds without network access:
//
//	go run ./tools/intra-probe -client-id ... -client-secret ...
//	go run ./tools/intra-probe -from probe-out        # re-run the checks offline
package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

const (
	pageSize = 100
	maxPages = 5
)

// callSpacing keeps the probe under the 2 req/s application limit; the tests
// set it to zero against the fake intra.
var callSpacing = 600 * time.Millisecond

// intraBase is a variable so tests can point the probe at a fake intra.
var intraBase = "https://api.intra.42.fr"

type options struct {
	clientID     string
	clientSecret string
	redirect     string
	scope        string
	out          string
	fromDir      string
	days         int
	historyDays  int
	noBrowser    bool
	skipRefresh  bool
	open         func(authURL string) error // nil = open the system browser

	// item 15 (slot writes); see write.go
	write         bool
	createAt      string
	createMinutes int
	skipCreate    bool
	deleteAt      string
	confirm       func(prompt string) bool // nil = ask on stdin
}

func main() {
	var o options
	flag.StringVar(&o.clientID, "client-id", os.Getenv("INTRA_CLIENT_ID"), "42 API client id (env INTRA_CLIENT_ID)")
	flag.StringVar(&o.clientSecret, "client-secret", os.Getenv("INTRA_CLIENT_SECRET"), "42 API client secret (env INTRA_CLIENT_SECRET)")
	flag.StringVar(&o.redirect, "redirect", "http://localhost:8484/callback", "redirect URI registered on the 42 application")
	flag.StringVar(&o.scope, "scope", "public projects", "OAuth scopes to request, space-separated (/v2/me/slots needs \"projects\"; the 42 app must have that scope enabled)")
	flag.StringVar(&o.out, "out", "probe-out", "output directory (raw responses + report)")
	flag.StringVar(&o.fromDir, "from", "", "offline mode: re-run the checks on a previous output directory")
	flag.IntVar(&o.days, "days", 30, "how many days ahead to request slots for")
	flag.IntVar(&o.historyDays, "history-days", 365, "how many days back to request past evaluations for (they answer the duration/field checks when nothing is upcoming)")
	flag.BoolVar(&o.noBrowser, "no-browser", false, "print the authorize URL instead of opening a browser")
	flag.BoolVar(&o.skipRefresh, "skip-refresh", false, "do not exercise the refresh_token grant")
	flag.BoolVar(&o.write, "write", false, "item 15: allow the slot writes (POST /v2/slots, DELETE /v2/slots/:id); each write still waits for a typed yes")
	flag.StringVar(&o.createAt, "create-at", "", "item 15: begin of the disposable slot, 2026-10-26T04:00 (campus time) or RFC3339; default 13 days ahead at 04:00 campus time")
	flag.IntVar(&o.createMinutes, "create-minutes", 30, "item 15: length of the disposable slot in minutes (the intra minimum is 30; multiples of 15)")
	flag.BoolVar(&o.skipCreate, "skip-create", false, "item 15: do not POST a slot (for a DELETE-only run with -delete-at after POST was refused)")
	flag.StringVar(&o.deleteAt, "delete-at", "", "item 15: begin of a window you opened on the intra, to delete chunk by chunk; same formats as -create-at")
	flag.Parse()

	if err := run(o); err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		if errors.Is(err, errSlotsLeft) {
			os.Exit(2)
		}
		os.Exit(1)
	}
}

func run(o options) error {
	if o.fromDir != "" {
		capt, err := loadCapture(o.fromDir)
		if err != nil {
			return err
		}
		return writeReport(o.fromDir, runChecks(capt))
	}
	if o.clientID == "" || o.clientSecret == "" {
		return errors.New("client id and secret are required (flags or INTRA_CLIENT_ID / INTRA_CLIENT_SECRET)")
	}
	if err := validateWriteFlags(o); err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()

	tok, err := authorize(ctx, o)
	if err != nil {
		return fmt.Errorf("oauth: %w", err)
	}
	capt := newCapture()
	capt.Token = tok.summary()
	if err := os.MkdirAll(filepath.Join(o.out, "raw"), 0o755); err != nil {
		return err
	}
	if err := collect(ctx, o, tok, capt); err != nil {
		return err
	}
	if err := saveCapture(o.out, capt); err != nil {
		return err
	}
	if err := writeReport(o.out, runChecks(capt)); err != nil {
		return err
	}
	return reportLeftSlots(capt)
}

// ---------------------------------------------------------------- OAuth

type tokenResponse struct {
	AccessToken      string `json:"access_token"`
	TokenType        string `json:"token_type"`
	ExpiresIn        int    `json:"expires_in"`
	RefreshToken     string `json:"refresh_token"`
	Scope            string `json:"scope"`
	CreatedAt        int64  `json:"created_at"`
	SecretValidUntil int64  `json:"secret_valid_until"`
}

// TokenSummary is what gets persisted: never the tokens themselves.
type TokenSummary struct {
	ExpiresIn        int    `json:"expires_in"`
	Scope            string `json:"scope"`
	HasRefreshToken  bool   `json:"has_refresh_token"`
	CreatedAt        int64  `json:"created_at"`
	SecretValidUntil int64  `json:"secret_valid_until,omitempty"`
}

func (t tokenResponse) summary() TokenSummary {
	return TokenSummary{ExpiresIn: t.ExpiresIn, Scope: t.Scope, HasRefreshToken: t.RefreshToken != "",
		CreatedAt: t.CreatedAt, SecretValidUntil: t.SecretValidUntil}
}

func authorize(ctx context.Context, o options) (tokenResponse, error) {
	var zero tokenResponse
	ru, err := url.Parse(o.redirect)
	if err != nil {
		return zero, err
	}
	state := randHex(16)
	ln, err := net.Listen("tcp", ru.Host)
	if err != nil {
		return zero, fmt.Errorf("listen on %s: %w", ru.Host, err)
	}
	codeCh := make(chan string, 1)
	errCh := make(chan error, 1)
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != ru.Path {
			http.NotFound(w, r)
			return
		}
		q := r.URL.Query()
		switch {
		case q.Get("state") != state:
			http.Error(w, "state mismatch", http.StatusBadRequest)
			errCh <- errors.New("state mismatch on callback")
		case q.Get("error") != "":
			http.Error(w, q.Get("error"), http.StatusBadRequest)
			errCh <- fmt.Errorf("authorization refused: %s (%s)", q.Get("error"), q.Get("error_description"))
		case q.Get("code") == "":
			http.Error(w, "missing code", http.StatusBadRequest)
			errCh <- errors.New("callback without code")
		default:
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			fmt.Fprint(w, "<!doctype html><meta charset=utf-8><p>로그인 완료. 터미널로 돌아가세요.</p>")
			codeCh <- q.Get("code")
		}
	})}
	go func() { _ = srv.Serve(ln) }()
	defer func() {
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutdownCtx)
	}()

	authURL := intraBase + "/oauth/authorize?" + url.Values{
		"client_id":     {o.clientID},
		"redirect_uri":  {o.redirect},
		"response_type": {"code"},
		"scope":         {o.scope},
		"state":         {state},
	}.Encode()
	fmt.Println("Open this URL in a browser and log in to the intra:")
	fmt.Println("  " + authURL)
	switch {
	case o.open != nil:
		if err := o.open(authURL); err != nil {
			return zero, err
		}
	case !o.noBrowser:
		_ = openBrowser(authURL)
	}

	var code string
	select {
	case code = <-codeCh:
	case err := <-errCh:
		return zero, err
	case <-ctx.Done():
		return zero, ctx.Err()
	}
	return exchangeToken(ctx, url.Values{
		"grant_type":    {"authorization_code"},
		"client_id":     {o.clientID},
		"client_secret": {o.clientSecret},
		"code":          {code},
		"redirect_uri":  {o.redirect},
	})
}

func exchangeToken(ctx context.Context, form url.Values) (tokenResponse, error) {
	var tok tokenResponse
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, intraBase+"/oauth/token", strings.NewReader(form.Encode()))
	if err != nil {
		return tok, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return tok, err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != http.StatusOK {
		return tok, fmt.Errorf("token endpoint returned %d: %s", resp.StatusCode, truncate(string(body), 300))
	}
	if err := json.Unmarshal(body, &tok); err != nil {
		return tok, fmt.Errorf("decode token response: %w", err)
	}
	if tok.AccessToken == "" {
		return tok, errors.New("token response without access_token")
	}
	return tok, nil
}

func openBrowser(u string) error {
	switch runtime.GOOS {
	case "darwin":
		return exec.Command("open", u).Start()
	case "windows":
		return exec.Command("rundll32", "url.dll,FileProtocolHandler", u).Start()
	default:
		return exec.Command("xdg-open", u).Start()
	}
}

func randHex(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b)
}

// ---------------------------------------------------------------- collection

// Response is one saved API call. For paginated endpoints Body holds the
// concatenation of all pages and Headers those of the first page.
type Response struct {
	Name    string      `json:"name"`
	Method  string      `json:"method,omitempty"` // empty = GET
	URL     string      `json:"url"`
	Form    string      `json:"form,omitempty"` // request body of a POST (never contains secrets)
	Status  int         `json:"status"`
	Headers http.Header `json:"headers"`
	Pages   int         `json:"pages"`
	Elapsed string      `json:"elapsed"`
	Body    []byte      `json:"-"`
}

// RefreshSummary records what the refresh_token grant did.
type RefreshSummary struct {
	Attempted       bool   `json:"attempted"`
	Status          int    `json:"status"`
	Error           string `json:"error,omitempty"`
	ExpiresIn       int    `json:"expires_in,omitempty"`
	HasRefreshToken bool   `json:"has_refresh_token"`
	NewTokenStatus  int    `json:"new_token_info_status,omitempty"` // /oauth/token/info with the new token
	OldTokenStatus  int    `json:"old_token_info_status,omitempty"` // same call with the old token afterwards
}

type Capture struct {
	Token     TokenSummary         `json:"token"`
	Refresh   *RefreshSummary      `json:"refresh,omitempty"`
	Responses map[string]*Response `json:"-"`
	Now       time.Time            `json:"captured_at"`

	// item 15 (write.go): what the probe wrote, which windows it worked on,
	// and the chunks it created but could not delete (the banner).
	WriteMode bool          `json:"write_mode,omitempty"`
	Writes    []WriteRecord `json:"writes,omitempty"`
	Windows   []WriteWindow `json:"windows,omitempty"`
	LeftSlots []WriteTarget `json:"left_slots,omitempty"`
}

func newCapture() *Capture {
	return &Capture{Responses: map[string]*Response{}, Now: time.Now().UTC()}
}

type client struct {
	token string
	last  time.Time
}

func (c *client) get(ctx context.Context, name, path string, q url.Values) (*Response, error) {
	u := path
	if len(q) > 0 {
		u += "?" + q.Encode()
	}
	return c.do(ctx, name, http.MethodGet, u, nil)
}

// do sends one request, 600 ms after the previous one. A non-nil form is sent
// as the body (application/x-www-form-urlencoded) and recorded on the response.
func (c *client) do(ctx context.Context, name, method, pathAndQuery string, form url.Values) (*Response, error) {
	if wait := callSpacing - time.Since(c.last); wait > 0 {
		time.Sleep(wait)
	}
	u := intraBase + pathAndQuery
	var body io.Reader
	if form != nil {
		body = strings.NewReader(form.Encode())
	}
	req, err := http.NewRequestWithContext(ctx, method, u, body)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	if form != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	start := time.Now()
	resp, err := http.DefaultClient.Do(req)
	c.last = time.Now()
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if err != nil {
		return nil, err
	}
	if method == http.MethodGet {
		fmt.Printf("  %-28s %s -> %d (%d bytes)\n", name, pathAndQuery, resp.StatusCode, len(b))
	} else {
		fmt.Printf("  %-28s %s %s -> %d (%d bytes)\n", name, method, pathAndQuery, resp.StatusCode, len(b))
	}
	r := &Response{Name: name, URL: u, Status: resp.StatusCode, Headers: resp.Header.Clone(), Pages: 1,
		Elapsed: time.Since(start).String(), Body: b}
	if method != http.MethodGet {
		r.Method = method
	}
	if form != nil {
		r.Form = form.Encode()
	}
	return r, nil
}

// getPaged follows page[number] until a short page, merging JSON arrays.
func (c *client) getPaged(ctx context.Context, name, path string, q url.Values) (*Response, error) {
	if q == nil {
		q = url.Values{}
	}
	q.Set("page[size]", fmt.Sprint(pageSize))
	var merged []json.RawMessage
	var first *Response
	for page := 1; page <= maxPages; page++ {
		q.Set("page[number]", fmt.Sprint(page))
		r, err := c.get(ctx, fmt.Sprintf("%s[p%d]", name, page), path, q)
		if err != nil {
			return nil, err
		}
		if first == nil {
			first = r
		}
		if r.Status != http.StatusOK {
			first.Status = r.Status
			first.Body = r.Body
			break
		}
		var items []json.RawMessage
		if err := json.Unmarshal(r.Body, &items); err != nil {
			first.Body = r.Body // not an array: keep it for the report
			break
		}
		merged = append(merged, items...)
		first.Pages = page
		if len(items) < pageSize {
			break
		}
	}
	if first == nil {
		return nil, errors.New("no page fetched")
	}
	if first.Status == http.StatusOK {
		if merged == nil {
			merged = []json.RawMessage{}
		}
		body, err := json.Marshal(merged)
		if err != nil {
			return nil, err
		}
		first.Body = body
	}
	first.Name = name
	return first, nil
}

func collect(ctx context.Context, o options, tok tokenResponse, capt *Capture) error {
	c := &client{token: tok.AccessToken}
	now := time.Now().UTC()
	rangeEnd := now.Add(time.Duration(o.days) * 24 * time.Hour)
	rangeVal := now.Format(time.RFC3339) + "," + rangeEnd.Format(time.RFC3339)
	historyVal := now.Add(-time.Duration(o.historyDays)*24*time.Hour).Format(time.RFC3339) + "," + now.Format(time.RFC3339)
	// The users/:id endpoints get the window the sync will actually use: past history up to the slot horizon.
	windowVal := now.Add(-time.Duration(o.historyDays)*24*time.Hour).Format(time.RFC3339) + "," + rangeEnd.Format(time.RFC3339)

	fmt.Println("Collecting responses (one call every 600 ms):")
	meResp, err := c.get(ctx, "me", "/v2/me", nil)
	if err != nil {
		return fmt.Errorf("me: %w", err)
	}
	capt.Responses["me"] = meResp
	meID, _ := capt.myID()

	steps := []struct {
		name  string
		path  string
		query url.Values
		paged bool
	}{
		{"token_info", "/oauth/token/info", nil, false},
		{"slots_plain", "/v2/me/slots", nil, true},
		{"slots_range", "/v2/me/slots", url.Values{"range[begin_at]": {rangeVal}}, true},
		{"slots_future", "/v2/me/slots", url.Values{"filter[future]": {"true"}}, true},
		{"scale_teams_future", "/v2/me/scale_teams", url.Values{"filter[future]": {"true"}}, true},
		{"scale_teams_as_corrector", "/v2/me/scale_teams/as_corrector", url.Values{"filter[future]": {"true"}}, true},
		{"scale_teams_as_corrected", "/v2/me/scale_teams/as_corrected", url.Values{"filter[future]": {"true"}}, true},
		{"scale_teams_range", "/v2/me/scale_teams", url.Values{"range[begin_at]": {historyVal}}, true},
		{"scale_teams_as_corrector_range", "/v2/me/scale_teams/as_corrector", url.Values{"range[begin_at]": {historyVal}}, true},
		{"scale_teams_as_corrected_range", "/v2/me/scale_teams/as_corrected", url.Values{"range[begin_at]": {historyVal}}, true},
		// Exploration: which endpoint, if any, returns *past* evaluations?
		{"scale_teams_all", "/v2/me/scale_teams", nil, true},
	}
	if meID != 0 {
		steps = append(steps,
			struct {
				name  string
				path  string
				query url.Values
				paged bool
			}{"users_scale_teams", fmt.Sprintf("/v2/users/%d/scale_teams", meID), url.Values{"range[begin_at]": {windowVal}}, true},
			struct {
				name  string
				path  string
				query url.Values
				paged bool
			}{"users_scale_teams_as_corrector", fmt.Sprintf("/v2/users/%d/scale_teams/as_corrector", meID), url.Values{"range[begin_at]": {windowVal}}, true},
			struct {
				name  string
				path  string
				query url.Values
				paged bool
			}{"users_scale_teams_as_corrected", fmt.Sprintf("/v2/users/%d/scale_teams/as_corrected", meID), url.Values{"range[begin_at]": {windowVal}}, true},
		)
	}
	for _, s := range steps {
		var r *Response
		var err error
		if s.paged {
			r, err = c.getPaged(ctx, s.name, s.path, s.query)
		} else {
			r, err = c.get(ctx, s.name, s.path, s.query)
		}
		if err != nil {
			return fmt.Errorf("%s: %w", s.name, err)
		}
		capt.Responses[s.name] = r
	}

	// Fetch one past evaluation by id (taken from a booked slot chunk) to see the full object.
	if id := latestEmbeddedScaleTeamID(capt); id != 0 {
		r, err := c.get(ctx, "scale_team_by_id", fmt.Sprintf("/v2/scale_teams/%d", id), nil)
		if err != nil {
			return fmt.Errorf("scale_team_by_id: %w", err)
		}
		capt.Responses["scale_team_by_id"] = r
	}

	if err := collectExploration(ctx, c, capt, now); err != nil {
		return err
	}
	if err := collectLogtime(ctx, c, capt, now); err != nil {
		return err
	}
	// Writes come last (after every read, before the refresh that may revoke the token).
	if err := collectWrites(ctx, c, capt, o, now); err != nil {
		return err
	}

	if o.skipRefresh || tok.RefreshToken == "" {
		capt.Refresh = &RefreshSummary{Attempted: false, HasRefreshToken: tok.RefreshToken != ""}
		return nil
	}
	fmt.Println("Exercising the refresh_token grant:")
	rs := &RefreshSummary{Attempted: true}
	newTok, err := exchangeToken(ctx, url.Values{
		"grant_type":    {"refresh_token"},
		"refresh_token": {tok.RefreshToken},
		"client_id":     {o.clientID},
		"client_secret": {o.clientSecret},
	})
	if err != nil {
		rs.Error = err.Error()
	} else {
		rs.Status = http.StatusOK
		rs.ExpiresIn = newTok.ExpiresIn
		rs.HasRefreshToken = newTok.RefreshToken != ""
		nc := &client{token: newTok.AccessToken}
		if r, err := nc.get(ctx, "token_info_new", "/oauth/token/info", nil); err == nil {
			rs.NewTokenStatus = r.Status
		}
		if r, err := c.get(ctx, "token_info_old", "/oauth/token/info", nil); err == nil {
			rs.OldTokenStatus = r.Status
		}
	}
	capt.Refresh = rs
	return nil
}

// latestEmbeddedScaleTeamID returns the id of the most recent scale_team object
// embedded in the user's slot chunks, or 0.
func latestEmbeddedScaleTeamID(capt *Capture) int64 {
	slots, ok := capt.array("slots_plain")
	if !ok {
		return 0
	}
	var best int64
	var bestBegin time.Time
	for _, s := range slots {
		st := get(s, "scale_team")
		if kindOf(st) != "object" {
			continue
		}
		id, ok := idOf(st)
		if !ok {
			continue
		}
		b, _ := parseTime(get(s, "begin_at"))
		if best == 0 || b.After(bestBegin) {
			best, bestBegin = id, b
		}
	}
	return best
}

// ---------------------------------------------------------------- persistence

func saveCapture(dir string, capt *Capture) error {
	raw := filepath.Join(dir, "raw")
	for name, r := range capt.Responses {
		if err := os.WriteFile(filepath.Join(raw, name+".json"), r.Body, 0o644); err != nil {
			return err
		}
		meta, _ := json.MarshalIndent(r, "", "  ")
		if err := os.WriteFile(filepath.Join(raw, name+".meta.json"), meta, 0o644); err != nil {
			return err
		}
	}
	meta, _ := json.MarshalIndent(capt, "", "  ")
	return os.WriteFile(filepath.Join(dir, "capture.json"), meta, 0o644)
}

func loadCapture(dir string) (*Capture, error) {
	capt := newCapture()
	b, err := os.ReadFile(filepath.Join(dir, "capture.json"))
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(b, capt); err != nil {
		return nil, err
	}
	if capt.Responses == nil {
		capt.Responses = map[string]*Response{}
	}
	metas, _ := filepath.Glob(filepath.Join(dir, "raw", "*.meta.json"))
	for _, m := range metas {
		var r Response
		mb, err := os.ReadFile(m)
		if err != nil {
			return nil, err
		}
		if err := json.Unmarshal(mb, &r); err != nil {
			return nil, fmt.Errorf("%s: %w", m, err)
		}
		body, err := os.ReadFile(strings.TrimSuffix(m, ".meta.json") + ".json")
		if err != nil {
			return nil, err
		}
		r.Body = body
		capt.Responses[r.Name] = &r
	}
	if len(capt.Responses) == 0 {
		return nil, fmt.Errorf("no raw responses found under %s", filepath.Join(dir, "raw"))
	}
	return capt, nil
}

func writeFile(dir, name string, data []byte) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, name), data, 0o644)
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}
