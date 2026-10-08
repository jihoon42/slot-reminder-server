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
// the sync's one-time scale → project harvest reads. Every response also carries
// X-Hourly-Ratelimit-Remaining so the server's limiter sees what it would
// see in production.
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
)

const pageSize = 100

type fake struct {
	dir    string
	tokens atomic.Int64
}

func main() {
	addr := flag.String("addr", ":8484", "listen address")
	dir := flag.String("fixtures", "internal/intra/testdata", "fixture directory (me.json, scale_teams.json, slots.json, projects.json)")
	flag.Parse()
	f := &fake{dir: *dir}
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
	switch {
	case grant == "authorization_code" && strings.HasPrefix(r.PostForm.Get("code"), "fake-code-"):
	case grant == "refresh_token" && strings.HasPrefix(r.PostForm.Get("refresh_token"), "fake-refresh-"):
	default:
		w.WriteHeader(400)
		fmt.Fprint(w, `{"error":"invalid_grant","error_description":"fake intra: unknown code or refresh token"}`)
		return
	}
	n := f.tokens.Add(1)
	fmt.Fprintf(w, `{"access_token":"fake-access-%d","token_type":"bearer","expires_in":7200,"refresh_token":"fake-refresh-%d","scope":"public projects","created_at":%d}`,
		n, n, time.Now().Unix())
}

func (f *fake) auth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.Header.Get("Authorization"), "Bearer fake-access-") {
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
