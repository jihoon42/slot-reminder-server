package intra

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"
)

// appTokenEndpoint serves /oauth/token for the client_credentials grant:
// one token per request, numbered, with the given lifetime. Anything but
// that grant is refused the way the intra refuses a bad grant.
func (f *fakeIntra) appTokenEndpoint(expiresIn int) *int {
	issued := 0
	f.routes["/oauth/token"] = func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		w.Header().Set("Content-Type", "application/json")
		if r.PostForm.Get("grant_type") != "client_credentials" || r.PostForm.Get("client_id") != "uid" || r.PostForm.Get("client_secret") != "secret" {
			w.WriteHeader(400)
			fmt.Fprint(w, `{"error":"invalid_grant"}`)
			return
		}
		if r.PostForm.Get("refresh_token") != "" || r.PostForm.Get("code") != "" {
			f.t.Errorf("the client_credentials form carries a user's credential: %v", r.PostForm)
		}
		issued++
		f.mu.Lock()
		f.token = fmt.Sprintf("app-%d", issued) // what the server accepts from now on
		f.mu.Unlock()
		fmt.Fprintf(w, `{"access_token":"app-%d","token_type":"bearer","expires_in":%d,"scope":"public","created_at":1789300000}`, issued, expiresIn)
	}
	return &issued
}

// The application token is fetched once and reused until it expires, and
// fetched again when a call made with it answers 401: the call is then
// made once more with the new token. The user's own exams come back
// through the lenient decoder, inside the range asked for.
func TestClientAppTokenIsCachedAndRenewedOn401(t *testing.T) {
	f := newFakeIntra(t)
	issued := f.appTokenEndpoint(7200)
	var items []json.RawMessage
	if err := json.Unmarshal(readTestdata(t, "exams.json"), &items); err != nil {
		t.Fatal(err)
	}
	f.routes["/v2/users/100001/exams"] = f.paged(items, true)
	c := f.client()
	from, to := time.Date(2026, 10, 13, 0, 0, 0, 0, time.UTC), time.Date(2026, 12, 12, 0, 0, 0, 0, time.UTC)

	list, err := c.App().UserExams(context.Background(), 100001, from, to)
	if err != nil {
		t.Fatal(err)
	}
	if len(list.Items) != 3 || list.Total != 3 || list.Truncated || list.Skipped != 0 || *issued != 1 {
		t.Fatalf("list: %d exams, total %d, truncated %v, skipped %d, tokens issued %d", len(list.Items), list.Total, list.Truncated, list.Skipped, *issued)
	}
	want := []string{
		"POST /oauth/token",
		"GET /v2/users/100001/exams?page%5Bnumber%5D=1&page%5Bsize%5D=100&range%5Bbegin_at%5D=2026-10-13T00%3A00%3A00Z%2C2026-12-12T00%3A00%3A00Z",
	}
	if len(f.calls) != 2 || f.calls[0] != want[0] || f.calls[1] != want[1] {
		t.Errorf("calls:\n got %v\nwant %v", f.calls, want)
	}
	x := list.Items[1]
	if x.ID != 20002 || x.Name != "EXAM" || x.Location != "cluster3" || x.CampusID != 69 || x.CampusName != "Gyeongsan" ||
		!x.BeginAt.Equal(time.Date(2026, 10, 20, 6, 0, 0, 0, time.UTC)) || !x.EndAt.Equal(time.Date(2026, 10, 20, 9, 0, 0, 0, time.UTC)) {
		t.Errorf("decoded: %+v", x)
	}
	if x := list.Items[2]; x.Location != "" || x.CampusID != 69 {
		t.Errorf("null location: %+v", x)
	}

	// Again: the cached token, no token request.
	f.calls = nil
	if _, err := c.App().UserExams(context.Background(), 100001, from, to); err != nil {
		t.Fatal(err)
	}
	if *issued != 1 || len(f.calls) != 1 || !strings.HasPrefix(f.calls[0], "GET /v2/users/100001/exams") {
		t.Errorf("second read: tokens issued %d, calls %v", *issued, f.calls)
	}

	// The intra revokes the token early: the 401 is answered by one new
	// token and one more attempt, which succeeds.
	f.mu.Lock()
	f.token = "revoked"
	f.mu.Unlock()
	f.calls = nil
	list, err = c.App().UserExams(context.Background(), 100001, from, to)
	if err != nil || len(list.Items) != 3 {
		t.Fatalf("after a revocation: %v, %d exams", err, len(list.Items))
	}
	if *issued != 2 || len(f.calls) != 3 || f.calls[1] != "POST /oauth/token" {
		t.Errorf("after a revocation: tokens issued %d, calls %v", *issued, f.calls)
	}

	// Expired (or about to): fetched again before the call.
	c.app.expiresAt = time.Now().Add(appTokenLeeway - time.Second)
	f.calls = nil
	if _, err := c.App().UserExams(context.Background(), 100001, from, to); err != nil {
		t.Fatal(err)
	}
	if *issued != 3 || len(f.calls) != 2 || f.calls[0] != "POST /oauth/token" {
		t.Errorf("after expiry: tokens issued %d, calls %v", *issued, f.calls)
	}

	// A token the intra keeps refusing is not fetched in a loop: one new
	// token, one retry, then the 401 is the caller's.
	f.routes["/oauth/token"] = func(w http.ResponseWriter, r *http.Request) {
		*issued++
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"access_token":"app-refused","token_type":"bearer","expires_in":7200}`)
	}
	f.mu.Lock()
	f.token = "never"
	f.mu.Unlock()
	f.calls = nil
	if _, err := c.App().UserExams(context.Background(), 100001, from, to); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("persistent 401: %v", err)
	}
	if *issued != 4 || len(f.calls) != 3 {
		t.Errorf("persistent 401: tokens issued %d, calls %v", *issued, f.calls)
	}
}

// Errors of the token endpoint and of the read are classified like every
// other call's, and the token never appears in an error.
func TestClientAppTokenErrors(t *testing.T) {
	from, to := time.Date(2026, 10, 13, 0, 0, 0, 0, time.UTC), time.Date(2026, 12, 12, 0, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name     string
		status   int
		body     string
		sentinel error
	}{
		{"invalid_client", 401, `{"error":"invalid_client","error_description":"Client authentication failed"}`, ErrPermanent},
		{"429", 429, `{}`, ErrRateLimited},
		{"502", 502, ``, ErrTransient},
		{"no token in the answer", 200, `{"token_type":"bearer"}`, ErrPermanent},
	} {
		t.Run("token "+tc.name, func(t *testing.T) {
			f := newFakeIntra(t)
			f.routes["/oauth/token"] = f.static(tc.status, tc.body)
			_, err := f.client().App().UserExams(context.Background(), 100001, from, to)
			if !errors.Is(err, tc.sentinel) {
				t.Fatalf("got %v, want %v", err, tc.sentinel)
			}
			if strings.Contains(err.Error(), "secret") {
				t.Errorf("error text leaks the client secret: %v", err)
			}
			if len(f.calls) != 1 {
				t.Errorf("no read should be attempted without a token: %v", f.calls)
			}
		})
	}
	// The read itself: a 403 (the intra took the permission away) is
	// permanent and does not cost a new token; a 5xx is transient.
	for _, tc := range []struct {
		name     string
		status   int
		sentinel error
	}{{"403", 403, ErrPermanent}, {"503", 503, ErrTransient}} {
		t.Run("read "+tc.name, func(t *testing.T) {
			f := newFakeIntra(t)
			issued := f.appTokenEndpoint(7200)
			f.routes["/v2/users/100001/exams"] = f.static(tc.status, `{"error":"Access Denied"}`)
			c := f.client()
			for i := 0; i < 2; i++ {
				_, err := c.App().UserExams(context.Background(), 100001, from, to)
				if !errors.Is(err, tc.sentinel) {
					t.Fatalf("got %v, want %v", err, tc.sentinel)
				}
				if strings.Contains(err.Error(), "app-1") {
					t.Errorf("error text leaks the application token: %v", err)
				}
			}
			if *issued != 1 || len(f.calls) != 3 {
				t.Errorf("tokens issued %d, calls %v", *issued, f.calls)
			}
		})
	}
}

// The read pages like any list, is cut by the page cap like any list, and
// skips objects it cannot use one by one.
func TestClientUserExamsPaginatesAndSkipsOddObjects(t *testing.T) {
	f := newFakeIntra(t)
	f.appTokenEndpoint(7200)
	var captured []map[string]any
	if err := json.Unmarshal(readTestdata(t, "exams.json"), &captured); err != nil {
		t.Fatal(err)
	}
	var items []json.RawMessage
	for i := 0; len(items) < 120; i++ {
		obj := captured[i%len(captured)]
		obj["id"] = 30000 + i
		b, err := json.Marshal(obj)
		if err != nil {
			t.Fatal(err)
		}
		items = append(items, b)
	}
	odd := []json.RawMessage{
		json.RawMessage(`{"id": 1, "name": "no times", "campus": {"id": 69}}`),
		json.RawMessage(`{"id": 2, "name": "ends first", "begin_at": "2026-10-20T09:00:00.000Z", "end_at": "2026-10-20T06:00:00.000Z"}`),
		json.RawMessage(`{"name": "no id", "begin_at": "2026-10-20T06:00:00.000Z", "end_at": "2026-10-20T09:00:00.000Z"}`),
		json.RawMessage(`[]`),
	}
	withCampusString := json.RawMessage(`{"id": 3, "name": "odd campus", "begin_at": "2026-10-20T06:00:00.000Z", "end_at": "2026-10-20T09:00:00.000Z", "campus": "Gyeongsan"}`)
	mixed := append([]json.RawMessage{}, items[:2]...)
	mixed = append(mixed, odd...)
	mixed = append(mixed, withCampusString)
	items = append(mixed, items[2:]...)
	f.routes["/v2/users/100001/exams"] = f.paged(items, true)
	from, to := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC), time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)

	list, err := f.client().App().UserExams(context.Background(), 100001, from, to)
	if err != nil {
		t.Fatal(err)
	}
	if len(list.Items) != 121 || list.Total != len(items) || list.Truncated || list.Skipped != len(odd) {
		t.Fatalf("list: %d exams, total %d, truncated %v, skipped %d", len(list.Items), list.Total, list.Truncated, list.Skipped)
	}
	if len(f.calls) != 3 || !strings.Contains(f.calls[2], "page%5Bnumber%5D=2") {
		t.Errorf("calls: %v", f.calls)
	}
	if x := list.Items[2]; x.ID != 3 || x.CampusID != 0 || x.Name != "odd campus" {
		t.Errorf("an exam with a campus of another shape should keep everything else: %+v", x)
	}
	f.calls = nil
	list, err = f.client(WithMaxPages(1)).App().UserExams(context.Background(), 100001, from, to)
	if err != nil {
		t.Fatal(err)
	}
	if !list.Truncated || len(list.Items) != 96 || len(f.calls) != 2 {
		t.Errorf("capped: %d exams, truncated %v, calls %d", len(list.Items), list.Truncated, len(f.calls))
	}
}

// The fixture serves exams.json to its own user, inside the range, and to
// nobody else; scripted failures and the shift apply to it too.
func TestFixtureExams(t *testing.T) {
	f, err := LoadFixture("testdata")
	if err != nil {
		t.Fatal(err)
	}
	if len(f.Exams) != 3 {
		t.Fatalf("exams: %d", len(f.Exams))
	}
	ctx := context.Background()
	all := time.Date(2100, 1, 1, 0, 0, 0, 0, time.UTC)
	list, err := f.UserExams(ctx, f.User.ID, time.Time{}, all)
	if err != nil || len(list.Items) != 3 || list.Total != 3 {
		t.Fatalf("all: %+v %v", list, err)
	}
	for i := 1; i < len(list.Items); i++ {
		if list.Items[i].BeginAt.Before(list.Items[i-1].BeginAt) {
			t.Fatal("not sorted by begin_at")
		}
	}
	if part, _ := f.UserExams(ctx, f.User.ID, list.Items[1].BeginAt, all); len(part.Items) != 2 || part.Items[0].ID != 20002 {
		t.Errorf("window from the second: %+v", part.Items)
	}
	if other, _ := f.UserExams(ctx, 424242, time.Time{}, all); len(other.Items) != 0 {
		t.Errorf("another user got %d exams", len(other.Items))
	}
	if f.Calls[len(f.Calls)-1] != "UserExams(424242, 0001-01-01T00:00:00Z, 2100-01-01T00:00:00Z)" {
		t.Errorf("calls: %v", f.Calls)
	}
	f.FailNext("UserExams", &Error{Kind: KindPermanent, Op: "GET /v2/users/100001/exams", Status: 403})
	if _, err := f.UserExams(ctx, f.User.ID, time.Time{}, all); !errors.Is(err, ErrPermanent) {
		t.Errorf("scripted failure: %v", err)
	}
	before := f.Exams[0].BeginAt
	f.Shift(24 * time.Hour)
	if f.Exams[0].BeginAt.Sub(before) != 24*time.Hour || f.Exams[0].EndAt.Sub(f.Exams[0].BeginAt) != 3*time.Hour {
		t.Errorf("shift: %+v", f.Exams[0])
	}
}
