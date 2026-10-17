// fake-intra is a stand-in for api.intra.42.fr for local development: it
// serves the anonymised probe capture (internal/intra/testdata) with the
// intra's URL shapes, pagination and rate-limit headers, and an OAuth flow
// that approves every login without a browser session.
//
//	go run ./tools/fake-intra                       # listens on :8484
//	INTRA_BASE_URL=http://localhost:8484 ./bin/slotreminder serve
//
// Timestamps are shifted so the capture's newest evaluation lands two days
// from now (and the newest slot chunk one day from now), which makes the
// mirror, the reminders and the agenda look alive. Evaluations are served
// the way the intra splits them (probe 2026-10-08): /v2/me/scale_teams has
// the unfilled ones (those shifted into the future, plus the captured
// upcoming objects of scale_teams_future.json, which have no team),
// /v2/users/{id}/scale_teams the completed ones — with range[begin_at] the
// ones inside it, without a range the whole history, paged, which is what
// the sync's one-time scale → project harvest reads. /v2/users/{id}/locations
// serves made-up sessions of the last 45 days for the logtime mirror
// (LOGTIME_ENABLED=true on the server). /v2/users/{id}/exams serves
// exams.json (shifted so its newest begins three days from now) to the
// application token only, which the token endpoint hands out for the
// client_credentials grant, as the intra does (EXAMS_ENABLED=true on the
// server; a student token gets 403 there, as on the intra). Every response
// also carries X-Hourly-Ratelimit-Remaining so the server's limiter sees
// what it would see in production.
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
	_ "time/tzdata" // the campus zone (me.json) in a scratch container as well
)

const pageSize = 100

type fake struct {
	dir             string
	tokens          atomic.Int64
	locationsStatus int // when not 0, /v2/users/{id}/locations answers with this status and no sessions
	examsStatus     int // when not 0, /v2/users/{id}/exams answers with this status (403: the intra took the permission away)
}

func main() {
	addr := flag.String("addr", ":8484", "listen address")
	dir := flag.String("fixtures", "internal/intra/testdata", "fixture directory (me.json, scale_teams.json, slots.json, projects.json)")
	locationsStatus := flag.Int("locations-status", 0, "answer /v2/users/{id}/locations with this HTTP status instead of sessions (502: watch the sync go through without the logtime)")
	examsStatus := flag.Int("exams-status", 0, "answer /v2/users/{id}/exams with this HTTP status instead of exams (403: watch the sync go through without the exams)")
	flag.Parse()
	f := &fake{dir: *dir, locationsStatus: *locationsStatus, examsStatus: *examsStatus}
	for _, name := range []string{"me.json", "scale_teams.json", "slots.json", "projects.json"} {
		if _, err := os.Stat(filepath.Join(*dir, name)); err != nil {
			log.Fatalf("fixture %s: %v", name, err)
		}
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /oauth/authorize", f.authorize)
	mux.HandleFunc("POST /oauth/token", f.token)
	mux.HandleFunc("GET /v2/me", f.auth(f.me))
	mux.HandleFunc("GET /v2/me/scale_teams", f.auth(f.upcomingScaleTeams))
	mux.HandleFunc("GET /v2/users/{id}/scale_teams", f.auth(f.scaleTeams))
	mux.HandleFunc("GET /v2/me/slots", f.auth(f.slots))
	mux.HandleFunc("GET /v2/users/{id}/locations", f.auth(f.locations))
	mux.HandleFunc("GET /v2/users/{id}/exams", f.auth(f.exams))
	mux.HandleFunc("GET /v2/projects/{id}", f.auth(f.project))
	log.Printf("fake intra listening on %s, fixtures from %s", *addr, *dir)
	log.Fatal(http.ListenAndServe(*addr, logRequests(mux)))
}

func logRequests(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		log.Printf("%s %s", r.Method, r.URL.RequestURI())
		next.ServeHTTP(w, r)
	})
}

// ---------------------------------------------------------------- oauth

func (f *fake) authorize(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	redirect, err := url.Parse(q.Get("redirect_uri"))
	if err != nil || redirect.Scheme == "" {
		http.Error(w, "bad redirect_uri", 400)
		return
	}
	rq := redirect.Query()
	rq.Set("code", "fake-code-"+strconv.FormatInt(time.Now().UnixNano(), 36))
	rq.Set("state", q.Get("state"))
	redirect.RawQuery = rq.Encode()
	http.Redirect(w, r, redirect.String(), http.StatusFound)
}

func (f *fake) token(w http.ResponseWriter, r *http.Request) {
	_ = r.ParseForm()
	w.Header().Set("Content-Type", "application/json")
	grant := r.PostForm.Get("grant_type")
	n := f.tokens.Add(1)
	switch {
	case grant == "authorization_code" && strings.HasPrefix(r.PostForm.Get("code"), "fake-code-"):
	case grant == "refresh_token" && strings.HasPrefix(r.PostForm.Get("refresh_token"), "fake-refresh-"):
	case grant == "client_credentials":
		// The application's own token: no refresh token, as on the intra.
		fmt.Fprintf(w, `{"access_token":"fake-app-%d","token_type":"bearer","expires_in":7200,"scope":"public","created_at":%d}`, n, time.Now().Unix())
		return
	default:
		w.WriteHeader(400)
		fmt.Fprint(w, `{"error":"invalid_grant","error_description":"fake intra: unknown code or refresh token"}`)
		return
	}
	fmt.Fprintf(w, `{"access_token":"fake-access-%d","token_type":"bearer","expires_in":7200,"refresh_token":"fake-refresh-%d","scope":"public projects","created_at":%d}`,
		n, n, time.Now().Unix())
}

// auth admits a user token (fake-access-) or the application token
// (fake-app-); which one a route wants is the route's business (exams).
func (f *fake) auth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		bearer := r.Header.Get("Authorization")
		if !strings.HasPrefix(bearer, "Bearer fake-access-") && !strings.HasPrefix(bearer, "Bearer fake-app-") {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(401)
			fmt.Fprint(w, `{"error":"invalid_token"}`)
			return
		}
		w.Header().Set("X-Hourly-Ratelimit-Limit", "1200")
		w.Header().Set("X-Hourly-Ratelimit-Remaining", "1100")
		w.Header().Set("X-Secondly-Ratelimit-Limit", "2")
		w.Header().Set("X-Secondly-Ratelimit-Remaining", "1")
		next(w, r)
	}
}

// ---------------------------------------------------------------- data

func (f *fake) me(w http.ResponseWriter, r *http.Request) {
	http.ServeFile(w, r, filepath.Join(f.dir, "me.json"))
}

func (f *fake) project(w http.ResponseWriter, r *http.Request) {
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	var projects []map[string]any
	if err := readJSON(filepath.Join(f.dir, "projects.json"), &projects); err != nil {
		http.Error(w, err.Error(), 500)
		return
	}
	for _, p := range projects {
		if int64(p["id"].(float64)) == id {
			writeJSON(w, p)
			return
		}
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(404)
	fmt.Fprint(w, `{"error":"Not Found"}`)
}

// scaleTeams is /v2/users/{id}/scale_teams: the completed evaluations only,
// whatever the range (that is what the intra does).
func (f *fake) scaleTeams(w http.ResponseWriter, r *http.Request) {
	items, err := f.evaluations()
	if err != nil {
		http.Error(w, err.Error(), 500)
		return
	}
	var filled []map[string]any
	for _, it := range items {
		if it["filled_at"] != nil {
			filled = append(filled, it)
		}
	}
	f.serve(w, r, filled)
}

// upcomingScaleTeams is /v2/me/scale_teams: the booked, unfilled
// evaluations. filter[future] and range[begin_at] change nothing, as on the
// intra.
func (f *fake) upcomingScaleTeams(w http.ResponseWriter, r *http.Request) {
	items, err := f.evaluations()
	if err != nil {
		http.Error(w, err.Error(), 500)
		return
	}
	var unfilled []map[string]any
	for _, it := range items {
		if it["filled_at"] == nil {
			unfilled = append(unfilled, it)
		}
	}
	r.URL.RawQuery = ""
	f.serve(w, r, unfilled)
}

func (f *fake) slots(w http.ResponseWriter, r *http.Request) {
	items, err := f.load("slots.json", 24*time.Hour)
	if err != nil {
		http.Error(w, err.Error(), 500)
		return
	}
	f.serve(w, r, items)
}

// locations is /v2/users/{id}/locations, the sessions behind the logtime
// mirror: made up on the spot for the last 45 days in the campus time zone
// of me.json — the capture has none (the probe's are the author's own
// whereabouts). Weekdays have a morning and an afternoon session of
// lengths that vary by weekday, Wednesdays a late one that crosses
// midnight, Saturdays a short one, Sundays none; a session that has begun
// but not ended is served open (end_at null), as the intra does for a user
// sitting in the cluster. The host is there to be ignored.
func (f *fake) locations(w http.ResponseWriter, r *http.Request) {
	if f.locationsStatus != 0 {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(f.locationsStatus)
		fmt.Fprint(w, `{"error":"fake intra: locations unavailable"}`)
		return
	}
	loc, campusID, userID := f.campus()
	now := time.Now().In(loc)
	var items []map[string]any
	id := int64(40000000)
	for d := -45; d <= 0; d++ {
		day := time.Date(now.Year(), now.Month(), now.Day()+d, 0, 0, 0, 0, loc)
		wd := time.Duration(day.Weekday())
		var spans [][2]time.Duration // offsets from midnight
		switch day.Weekday() {
		case time.Sunday:
			continue
		case time.Saturday:
			spans = [][2]time.Duration{{13 * time.Hour, 16*time.Hour + 30*time.Minute}}
		default:
			spans = [][2]time.Duration{
				{9*time.Hour + 30*time.Minute + wd*10*time.Minute, 12*time.Hour + 10*time.Minute},
				{13*time.Hour + 20*time.Minute, 18*time.Hour + 40*time.Minute + wd*20*time.Minute},
			}
			if day.Weekday() == time.Wednesday {
				spans = append(spans, [2]time.Duration{22 * time.Hour, 25*time.Hour + 30*time.Minute})
			}
		}
		for _, span := range spans {
			begin, end := day.Add(span[0]), day.Add(span[1])
			if begin.After(now) {
				continue
			}
			id++
			item := map[string]any{
				"id": id, "begin_at": stamp(begin), "end_at": stamp(end), "primary": true, "host": "c1r1s1",
				"campus_id": campusID, "user": map[string]any{"id": userID},
			}
			if end.After(now) {
				item["end_at"] = nil
			}
			items = append(items, item)
		}
	}
	f.serve(w, r, items)
}

// exams is /v2/users/{id}/exams, the user's exam registrations: exams.json
// shifted so its newest begins three days from now, served to the
// application token only, as the intra does (a student token is 403 there,
// probe 2026-10-14). Without the fixture file the user has no registrations.
func (f *fake) exams(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	switch {
	case f.examsStatus != 0:
		w.WriteHeader(f.examsStatus)
		fmt.Fprint(w, `{"error":"fake intra: exams unavailable"}`)
		return
	case !strings.HasPrefix(r.Header.Get("Authorization"), "Bearer fake-app-"):
		w.WriteHeader(403)
		fmt.Fprint(w, `{"error":"Access Denied","message":"You are not authorized to access this page."}`)
		return
	}
	if _, err := os.Stat(filepath.Join(f.dir, "exams.json")); err != nil {
		f.serve(w, r, nil)
		return
	}
	items, err := f.load("exams.json", 72*time.Hour)
	if err != nil {
		http.Error(w, err.Error(), 500)
		return
	}
	f.serve(w, r, items)
}

// campus is the fixture user's primary campus as me.json describes it: its
// zone (UTC when it has none), its id and the user's id.
func (f *fake) campus() (*time.Location, int64, int64) {
	var me struct {
		ID     int64 `json:"id"`
		Campus []struct {
			ID       int64  `json:"id"`
			TimeZone string `json:"time_zone"`
		} `json:"campus"`
		CampusUsers []struct {
			CampusID  int64 `json:"campus_id"`
			IsPrimary bool  `json:"is_primary"`
		} `json:"campus_users"`
	}
	if err := readJSON(filepath.Join(f.dir, "me.json"), &me); err != nil || len(me.Campus) == 0 {
		return time.UTC, 0, me.ID
	}
	primary := me.Campus[0]
	for _, cu := range me.CampusUsers {
		for _, c := range me.Campus {
			if cu.IsPrimary && c.ID == cu.CampusID {
				primary = c
			}
		}
	}
	loc, err := time.LoadLocation(primary.TimeZone)
	if err != nil {
		loc = time.UTC
	}
	return loc, primary.ID, me.ID
}

func stamp(t time.Time) string { return t.UTC().Format("2006-01-02T15:04:05.000Z") }

// evaluations is scale_teams.json shifted so its newest evaluation lands
// two days from now — the ones that land in the future lose their result,
// as the intra would show them (the default flag stays, as on the intra) —
// plus scale_teams_future.json, when present, shifted so its newest lands
// one day from now.
func (f *fake) evaluations() ([]map[string]any, error) {
	items, err := f.load("scale_teams.json", 48*time.Hour)
	if err != nil {
		return nil, err
	}
	now := time.Now()
	for _, it := range items {
		if b, ok := it["begin_at"].(string); ok {
			if t, err := time.Parse(time.RFC3339Nano, b); err == nil && t.After(now) {
				for _, k := range []string{"filled_at", "final_mark", "comment", "feedback"} {
					if _, present := it[k]; present {
						it[k] = nil
					}
				}
			}
		}
	}
	if _, err := os.Stat(filepath.Join(f.dir, "scale_teams_future.json")); err == nil {
		future, err := f.load("scale_teams_future.json", 24*time.Hour)
		if err != nil {
			return nil, err
		}
		items = append(items, future...)
	}
	return items, nil
}

// load reads a fixture array and shifts every *_at in it so that the newest
// begin_at lands ahead from now.
func (f *fake) load(name string, ahead time.Duration) ([]map[string]any, error) {
	var items []map[string]any
	if err := readJSON(filepath.Join(f.dir, name), &items); err != nil {
		return nil, err
	}
	shift := shiftFor(items, ahead)
	for _, it := range items {
		shiftTimes(it, shift)
	}
	return items, nil
}

// serve filters items by range[begin_at] when the request has one and
// paginates the intra way.
func (f *fake) serve(w http.ResponseWriter, r *http.Request, items []map[string]any) {
	var from, to time.Time
	if rng := r.URL.Query().Get("range[begin_at]"); rng != "" {
		parts := strings.SplitN(rng, ",", 2)
		if len(parts) == 2 {
			from, _ = time.Parse(time.RFC3339, parts[0])
			to, _ = time.Parse(time.RFC3339, parts[1])
		}
	}
	var out []map[string]any
	for _, it := range items {
		b, ok := it["begin_at"].(string)
		if !ok {
			continue
		}
		t, err := time.Parse(time.RFC3339Nano, b)
		if err != nil {
			continue
		}
		if !from.IsZero() && (t.Before(from) || !t.Before(to)) {
			continue
		}
		out = append(out, it)
	}
	page, _ := strconv.Atoi(r.URL.Query().Get("page[number]"))
	if page < 1 {
		page = 1
	}
	lo := min((page-1)*pageSize, len(out))
	hi := min(lo+pageSize, len(out))
	w.Header().Set("X-Total", strconv.Itoa(len(out)))
	w.Header().Set("X-Page", strconv.Itoa(page))
	w.Header().Set("X-Per-Page", strconv.Itoa(pageSize))
	if out == nil {
		out = []map[string]any{}
	}
	writeJSON(w, out[lo:hi])
}

// shiftFor moves the newest begin_at in items to now+ahead.
func shiftFor(items []map[string]any, ahead time.Duration) time.Duration {
	var newest time.Time
	for _, it := range items {
		if b, ok := it["begin_at"].(string); ok {
			if t, err := time.Parse(time.RFC3339Nano, b); err == nil && t.After(newest) {
				newest = t
			}
		}
	}
	if newest.IsZero() {
		return 0
	}
	return time.Now().Add(ahead).Sub(newest).Round(15 * time.Minute)
}

// shiftTimes adds d to every RFC 3339 value under a key ending in "_at".
func shiftTimes(v any, d time.Duration) {
	switch x := v.(type) {
	case map[string]any:
		for k, val := range x {
			if s, ok := val.(string); ok && strings.HasSuffix(k, "_at") {
				if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
					x[k] = t.Add(d).UTC().Format("2006-01-02T15:04:05.000Z")
				}
				continue
			}
			shiftTimes(val, d)
		}
	case []any:
		for _, val := range x {
			shiftTimes(val, d)
		}
	}
}

func readJSON(path string, v any) error {
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, v)
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_ = json.NewEncoder(w).Encode(v)
}
