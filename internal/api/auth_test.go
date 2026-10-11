package api

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jihoon42/slot-reminder-server/internal/auth"
)

// fakeAuth stands in for internal/auth: one valid session token, one valid
// login code, canned users.
type fakeAuth struct {
	demoEnabled bool
	loggedOut   []int64
	deleted     []int64
	updated     []string
}

const (
	goodToken = "tok-good"
	demoToken = "tok-demo" // what DemoLogin issues: the demo principal
	goodCode  = "code-good"
)

func (f *fakeAuth) user() auth.User {
	name := "User 01"
	return auth.User{ID: 100001, Login: "user01", DisplayName: &name, Timezone: "Asia/Seoul", Locale: "ko",
		CreatedAt: time.Date(2026, 9, 1, 0, 0, 0, 0, time.UTC)}
}

func (f *fakeAuth) StartLogin(platform string) (string, error) {
	if platform != "ios" && platform != "android" {
		return "", errors.New("bad platform")
	}
	return "https://intra.example/oauth/authorize?state=s&platform=" + platform, nil
}

func (f *fakeAuth) FinishLogin(_ context.Context, p auth.CallbackParams) (string, error) {
	switch {
	case p.State != "valid-state":
		return "", auth.ErrInvalidState
	case p.Error != "":
		return "slotreminder://auth?error=" + p.Error, nil
	default:
		return "slotreminder://auth?code=" + goodCode, nil
	}
}

func (f *fakeAuth) Exchange(_ context.Context, code string, _ *string) (auth.Session, error) {
	if code != goodCode {
		return auth.Session{}, auth.ErrInvalidCode
	}
	kst := time.FixedZone("KST", 9*3600) // what pgx returns on a Korean machine
	return auth.Session{Token: goodToken, ExpiresAt: time.Date(2027, 3, 1, 9, 0, 0, 0, kst), User: f.user()}, nil
}

func (f *fakeAuth) DemoLogin(_ context.Context, code string) (auth.Session, error) {
	if !f.demoEnabled {
		return auth.Session{}, auth.ErrDemoDisabled
	}
	if code != "demo-code" {
		return auth.Session{}, auth.ErrInvalidCode
	}
	u := f.user()
	u.ID, u.IsDemo, u.Login = -1, true, "demo"
	return auth.Session{Token: "tok-demo", ExpiresAt: time.Now().Add(time.Hour), User: u}, nil
}

func (f *fakeAuth) Authenticate(_ context.Context, token string) (auth.Principal, error) {
	if token == demoToken {
		return auth.Principal{SessionID: 8, UserID: -1, IsDemo: true, Platform: "web", Timezone: "Asia/Seoul", Locale: "en"}, nil
	}
	if token != goodToken {
		return auth.Principal{}, auth.ErrUnauthorized
	}
	return auth.Principal{SessionID: 7, UserID: 100001, Platform: "ios", Timezone: "Asia/Seoul", Locale: "ko"}, nil
}

func (f *fakeAuth) Logout(_ context.Context, id int64) error {
	f.loggedOut = append(f.loggedOut, id)
	return nil
}

func (f *fakeAuth) User(_ context.Context, id int64) (auth.User, error) {
	if id != 100001 {
		return auth.User{}, auth.ErrNotFound
	}
	return f.user(), nil
}

func (f *fakeAuth) UpdateUser(_ context.Context, id int64, tz, locale *string) (auth.User, error) {
	if tz != nil && *tz == "Mars/Olympus" {
		return auth.User{}, &auth.ValidationError{Field: "timezone", Message: "unknown IANA zone name"}
	}
	u := f.user()
	if tz != nil {
		u.Timezone = *tz
		f.updated = append(f.updated, "timezone="+*tz)
	}
	if locale != nil {
		u.Locale = *locale
		f.updated = append(f.updated, "locale="+*locale)
	}
	return u, nil
}

func (f *fakeAuth) DeleteUser(_ context.Context, id int64) error {
	f.deleted = append(f.deleted, id)
	return nil
}

func newTestServer(t *testing.T, a Auth) http.Handler {
	t.Helper()
	return New(Deps{DB: fakeDB{}, Version: "test", Auth: a})
}

func request(t *testing.T, h http.Handler, method, path, token, body string) (*httptest.ResponseRecorder, map[string]any) {
	t.Helper()
	var r io.Reader
	if body != "" {
		r = strings.NewReader(body)
	}
	req := httptest.NewRequest(method, path, r)
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	var parsed map[string]any
	if strings.HasPrefix(rec.Header().Get("Content-Type"), "application/json") && rec.Body.Len() > 0 &&
		strings.HasPrefix(strings.TrimSpace(rec.Body.String()), "{") {
		if err := json.Unmarshal(rec.Body.Bytes(), &parsed); err != nil {
			t.Fatalf("%s %s: bad JSON %q", method, path, rec.Body.String())
		}
	}
	return rec, parsed
}

// requestList is request for endpoints that answer with a JSON array.
func requestList(t *testing.T, h http.Handler, method, path, token, body string) (*httptest.ResponseRecorder, []map[string]any) {
	t.Helper()
	rec, _ := request(t, h, method, path, token, body)
	var parsed []map[string]any
	if strings.HasPrefix(rec.Header().Get("Content-Type"), "application/json") && strings.HasPrefix(strings.TrimSpace(rec.Body.String()), "[") {
		if err := json.Unmarshal(rec.Body.Bytes(), &parsed); err != nil {
			t.Fatalf("%s %s: bad JSON %q", method, path, rec.Body.String())
		}
	}
	return rec, parsed
}

func TestLoginPages(t *testing.T) {
	h := newTestServer(t, &fakeAuth{})

	rec, _ := request(t, h, "GET", "/v1/auth/login?platform=ios", "", "")
	if rec.Code != 302 || !strings.Contains(rec.Header().Get("Location"), "platform=ios") {
		t.Errorf("start: %d %s", rec.Code, rec.Header().Get("Location"))
	}
	for _, path := range []string{"/v1/auth/login", "/v1/auth/login?platform=windows"} {
		rec, _ = request(t, h, "GET", path, "", "")
		if rec.Code != 400 || !strings.HasPrefix(rec.Header().Get("Content-Type"), "text/html") {
			t.Errorf("%s: %d %s", path, rec.Code, rec.Header().Get("Content-Type"))
		}
	}

	rec, _ = request(t, h, "GET", "/v1/auth/callback?state=valid-state&code=abc", "", "")
	if rec.Code != 302 || rec.Header().Get("Location") != "slotreminder://auth?code="+goodCode {
		t.Errorf("callback: %d %s", rec.Code, rec.Header().Get("Location"))
	}
	rec, _ = request(t, h, "GET", "/v1/auth/callback?state=valid-state&error=access_denied", "", "")
	if rec.Code != 302 || rec.Header().Get("Location") != "slotreminder://auth?error=access_denied" {
		t.Errorf("denied callback: %d %s", rec.Code, rec.Header().Get("Location"))
	}
	rec, _ = request(t, h, "GET", "/v1/auth/callback?state=forged&code=abc", "", "")
	if rec.Code != 400 || !strings.Contains(rec.Body.String(), "no longer valid") || !strings.HasPrefix(rec.Header().Get("Content-Type"), "text/html") {
		t.Errorf("forged state: %d %s", rec.Code, rec.Body.String())
	}
	rec, _ = request(t, h, "GET", "/v1/auth/callback?code=abc", "", "")
	if rec.Code != 400 || !strings.HasPrefix(rec.Header().Get("Content-Type"), "text/html") {
		t.Errorf("missing state should be an HTML 400: %d", rec.Code)
	}
}

func TestExchangeAndSessions(t *testing.T) {
	fa := &fakeAuth{}
	h := newTestServer(t, fa)

	rec, body := request(t, h, "POST", "/v1/auth/exchange", "", `{"code":"`+goodCode+`"}`)
	if rec.Code != 200 || body["session_token"] != goodToken {
		t.Fatalf("exchange: %d %v", rec.Code, body)
	}
	if !strings.HasSuffix(body["expires_at"].(string), "Z") {
		t.Errorf("timestamps must be UTC on the wire: %v", body["expires_at"])
	}
	user := body["user"].(map[string]any)
	if user["login"] != "user01" || user["locale"] != "ko" || user["timezone"] != "Asia/Seoul" || user["is_demo"] != false {
		t.Errorf("user: %v", user)
	}

	rec, body = request(t, h, "POST", "/v1/auth/exchange", "", `{"code":"stale"}`)
	if rec.Code != 401 || body["code"] != "unauthorized" || rec.Header().Get("WWW-Authenticate") == "" {
		t.Errorf("bad code: %d %v", rec.Code, body)
	}
	rec, body = request(t, h, "POST", "/v1/auth/exchange", "", `{"code":`)
	if rec.Code != 400 || body["code"] != "validation" {
		t.Errorf("bad json: %d %v", rec.Code, body)
	}
	rec, body = request(t, h, "POST", "/v1/auth/exchange", "", `{}`)
	if rec.Code != 400 || body["code"] != "validation" {
		t.Errorf("empty code: %d %v", rec.Code, body)
	}

	// Protected routes.
	rec, body = request(t, h, "GET", "/v1/me", "", "")
	if rec.Code != 401 || body["code"] != "unauthorized" {
		t.Errorf("no token: %d %v", rec.Code, body)
	}
	rec, body = request(t, h, "GET", "/v1/me", "wrong", "")
	if rec.Code != 401 {
		t.Errorf("wrong token: %d %v", rec.Code, body)
	}
	rec, body = request(t, h, "GET", "/v1/me", goodToken, "")
	if rec.Code != 200 || body["id"] != float64(100001) || body["display_name"] != "User 01" {
		t.Errorf("me: %d %v", rec.Code, body)
	}
	rec, body = request(t, h, "PATCH", "/v1/me", goodToken, `{"timezone":"Europe/Paris","locale":"fr"}`)
	if rec.Code != 200 || body["timezone"] != "Europe/Paris" || body["locale"] != "fr" {
		t.Errorf("patch: %d %v", rec.Code, body)
	}
	rec, body = request(t, h, "PATCH", "/v1/me", goodToken, `{"timezone":"Mars/Olympus"}`)
	if rec.Code != 400 || body["code"] != "validation" || body["details"].(map[string]any)["timezone"] == nil {
		t.Errorf("bad zone: %d %v", rec.Code, body)
	}
	rec, _ = request(t, h, "POST", "/v1/auth/logout", goodToken, "")
	if rec.Code != 204 || len(fa.loggedOut) != 1 || fa.loggedOut[0] != 7 {
		t.Errorf("logout: %d %v", rec.Code, fa.loggedOut)
	}
	rec, _ = request(t, h, "DELETE", "/v1/me", goodToken, "")
	if rec.Code != 204 || len(fa.deleted) != 1 || fa.deleted[0] != 100001 {
		t.Errorf("delete: %d %v", rec.Code, fa.deleted)
	}

	// Every operation sits behind the session check, even one that needs
	// the database this server does not have.
	rec, body = request(t, h, "GET", "/v1/me/feeds", goodToken, "")
	if rec.Code != 503 || body["code"] != "internal" {
		t.Errorf("no database: %d %v", rec.Code, body)
	}
	rec, _ = request(t, h, "GET", "/v1/me/feeds", "", "")
	if rec.Code != 401 {
		t.Errorf("without token: %d", rec.Code)
	}
}

func TestDemoAndRateLimit(t *testing.T) {
	h := newTestServer(t, &fakeAuth{})
	rec, body := request(t, h, "POST", "/v1/auth/demo", "", `{"code":"demo-code"}`)
	if rec.Code != 404 || body["code"] != "demo_disabled" {
		t.Errorf("demo disabled: %d %v", rec.Code, body)
	}

	h = newTestServer(t, &fakeAuth{demoEnabled: true})
	rec, body = request(t, h, "POST", "/v1/auth/demo", "", `{"code":"demo-code"}`)
	if rec.Code != 200 || body["user"].(map[string]any)["is_demo"] != true {
		t.Errorf("demo: %d %v", rec.Code, body)
	}

	// 10 attempts per minute per address; the 11th is refused.
	var last int
	for i := 0; i < 12; i++ {
		rec, _ = request(t, h, "POST", "/v1/auth/demo", "", `{"code":"wrong"}`)
		last = rec.Code
	}
	if last != 429 {
		t.Errorf("12th attempt: %d", last)
	}
	rec, body = request(t, h, "POST", "/v1/auth/exchange", "", `{"code":"x"}`)
	if rec.Code != 429 || body["code"] != "rate_limited" {
		t.Errorf("exchange shares the budget: %d %v", rec.Code, body)
	}
}

func TestAuthNotConfigured(t *testing.T) {
	h := newTestServer(t, nil)
	rec, body := request(t, h, "GET", "/v1/me", goodToken, "")
	if rec.Code != 503 || body["code"] != "internal" {
		t.Errorf("me: %d %v", rec.Code, body)
	}
	rec, _ = request(t, h, "POST", "/v1/auth/exchange", "", `{"code":"x"}`)
	if rec.Code != 503 {
		t.Errorf("exchange: %d", rec.Code)
	}
	rec, _ = request(t, h, "GET", "/v1/auth/login?platform=ios", "", "")
	if rec.Code != 400 || !strings.HasPrefix(rec.Header().Get("Content-Type"), "text/html") {
		t.Errorf("login page: %d", rec.Code)
	}
	rec, _ = request(t, h, "GET", "/v1/healthz", "", "")
	if rec.Code != 200 {
		t.Errorf("health must not need auth: %d", rec.Code)
	}
}

func TestIPLimiter(t *testing.T) {
	l := newIPLimiter(10)
	now := time.Now()
	l.now = func() time.Time { return now }
	for i := 0; i < 10; i++ {
		if !l.Allow("a") {
			t.Fatalf("attempt %d refused", i)
		}
	}
	if l.Allow("a") {
		t.Fatal("11th allowed")
	}
	if !l.Allow("b") {
		t.Fatal("other address blocked")
	}
	now = now.Add(6 * time.Second) // one token refilled
	if !l.Allow("a") || l.Allow("a") {
		t.Fatal("refill")
	}
	now = now.Add(20 * time.Minute) // idle buckets are swept, budget is full again
	if !l.Allow("a") || len(l.buckets) != 1 {
		t.Fatalf("sweep: %d buckets", len(l.buckets))
	}
}

// DELETE /me on the demo account re-seeds it and revokes the session that
// asked; a real account is deleted. Without a seeder the demo account
// answers 503 and nothing is touched.
func TestDeleteMeResetsTheDemoAccount(t *testing.T) {
	fa := &fakeAuth{}
	resets := 0
	h := New(Deps{DB: fakeDB{}, Version: "test", Auth: fa, DemoReset: func(context.Context) error { resets++; return nil }})
	rec, _ := request(t, h, "DELETE", "/v1/me", demoToken, "")
	if rec.Code != 204 || resets != 1 || len(fa.deleted) != 0 || len(fa.loggedOut) != 1 || fa.loggedOut[0] != 8 {
		t.Errorf("demo: %d resets %d deleted %v logged out %v", rec.Code, resets, fa.deleted, fa.loggedOut)
	}
	rec, _ = request(t, h, "DELETE", "/v1/me", goodToken, "")
	if rec.Code != 204 || resets != 1 || len(fa.deleted) != 1 || fa.deleted[0] != 100001 || len(fa.loggedOut) != 1 {
		t.Errorf("real account: %d resets %d deleted %v logged out %v", rec.Code, resets, fa.deleted, fa.loggedOut)
	}

	fa = &fakeAuth{}
	rec, body := request(t, newTestServer(t, fa), "DELETE", "/v1/me", demoToken, "")
	if rec.Code != 503 || body["code"] != "internal" || len(fa.loggedOut) != 0 || len(fa.deleted) != 0 {
		t.Errorf("no seeder: %d %v logged out %v deleted %v", rec.Code, body, fa.loggedOut, fa.deleted)
	}
	h = New(Deps{DB: fakeDB{}, Version: "test", Auth: fa, DemoReset: func(context.Context) error { return errors.New("boom") }})
	rec, body = request(t, h, "DELETE", "/v1/me", demoToken, "")
	if rec.Code != 500 || body["code"] != "internal" || len(fa.loggedOut) != 0 {
		t.Errorf("failed reset: %d %v logged out %v", rec.Code, body, fa.loggedOut)
	}
}
