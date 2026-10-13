package auth

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jihoon42/slot-reminder-server/internal/dbgen"
	"github.com/jihoon42/slot-reminder-server/internal/demo"
	"github.com/jihoon42/slot-reminder-server/internal/intra"
	"github.com/jihoon42/slot-reminder-server/internal/store"
	"github.com/jihoon42/slot-reminder-server/internal/testdb"
)

// fakeIntra answers the two calls a login makes: the code exchange and /v2/me
// (served from the anonymised probe capture).
type fakeIntra struct {
	srv       *httptest.Server
	tokens    atomic.Int32
	rejectAll bool
	exchanged []url.Values
}

func newFakeIntra(t *testing.T) *fakeIntra {
	t.Helper()
	me, err := os.ReadFile(filepath.Join("..", "intra", "testdata", "me.json"))
	if err != nil {
		t.Fatal(err)
	}
	f := &fakeIntra{}
	mux := http.NewServeMux()
	mux.HandleFunc("/oauth/token", func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		f.exchanged = append(f.exchanged, r.PostForm)
		w.Header().Set("Content-Type", "application/json")
		if f.rejectAll || r.PostForm.Get("code") != "good-code" {
			w.WriteHeader(400)
			fmt.Fprint(w, `{"error":"invalid_grant","error_description":"bad code"}`)
			return
		}
		n := f.tokens.Add(1)
		fmt.Fprintf(w, `{"access_token":"at-%d","token_type":"bearer","expires_in":7200,"refresh_token":"rt-%d","scope":"public projects","created_at":1789300000}`, n, n)
	})
	mux.HandleFunc("/v2/me", func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.Header.Get("Authorization"), "Bearer at-") {
			w.WriteHeader(401)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("X-Hourly-Ratelimit-Remaining", "1100")
		_, _ = w.Write(me)
	})
	f.srv = httptest.NewServer(mux)
	t.Cleanup(f.srv.Close)
	return f
}

type fixture struct {
	svc    *Service
	intra  *fakeIntra
	db     *store.Pool
	q      *dbgen.Queries
	cipher *TokenCipher
	now    time.Time
}

func newFixture(t *testing.T, demo bool) *fixture {
	t.Helper()
	pool := testdb.New(t)
	fi := newFakeIntra(t)
	client := intra.New("uid", "secret", intra.WithBaseURL(fi.srv.URL))
	signer, err := NewStateSigner(bytes.Repeat([]byte{3}, 32), 10*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	cipher, err := NewTokenCipher(testKeys())
	if err != nil {
		t.Fatal(err)
	}
	app, _ := url.Parse("https://app.example.com/login?src=server")
	svc, err := New(pool, client, signer, cipher, Options{
		CallbackURL:  "https://api.example.com/v1/auth/callback",
		AppReturnURL: app,
		DemoEnabled:  demo,
		DemoCode:     "review-code-2026",
	})
	if err != nil {
		t.Fatal(err)
	}
	f := &fixture{svc: svc, intra: fi, db: pool, q: dbgen.New(pool), cipher: cipher, now: time.Now()}
	svc.now = func() time.Time { return f.now }
	signer.now = svc.now
	return f
}

// login runs the browser part of the flow and returns the one-time code.
func (f *fixture) login(t *testing.T, platform, code string) (redirect *url.URL) {
	t.Helper()
	start, err := f.svc.StartLogin(platform)
	if err != nil {
		t.Fatal(err)
	}
	su, err := url.Parse(start)
	if err != nil {
		t.Fatal(err)
	}
	if su.Host != "" && !strings.Contains(start, f.intra.srv.URL) {
		t.Fatalf("authorize URL should point at the intra: %s", start)
	}
	state := su.Query().Get("state")
	if su.Query().Get("redirect_uri") != "https://api.example.com/v1/auth/callback" || state == "" {
		t.Fatalf("authorize URL: %s", start)
	}
	loc, err := f.svc.FinishLogin(context.Background(), CallbackParams{Code: code, State: state})
	if err != nil {
		t.Fatalf("FinishLogin: %v", err)
	}
	redirect, err = url.Parse(loc)
	if err != nil {
		t.Fatal(err)
	}
	if redirect.Host != "app.example.com" || redirect.Query().Get("src") != "server" {
		t.Fatalf("redirect should be the app link with its own query kept: %s", loc)
	}
	return redirect
}

func TestLoginFlow(t *testing.T) {
	f := newFixture(t, false)
	ctx := context.Background()

	redirect := f.login(t, "ios", "good-code")
	code := redirect.Query().Get("code")
	if code == "" || redirect.Query().Get("error") != "" {
		t.Fatalf("expected a login code: %s", redirect)
	}
	if form := f.intra.exchanged[0]; form.Get("grant_type") != "authorization_code" || form.Get("redirect_uri") != "https://api.example.com/v1/auth/callback" {
		t.Errorf("exchange form: %v", form)
	}

	sess, err := f.svc.Exchange(ctx, code, nil)
	if err != nil {
		t.Fatal(err)
	}
	u := sess.User
	if u.ID != 100001 || u.Login != "user01" || u.Timezone != "Asia/Seoul" || u.Locale != "ko" || u.IsDemo {
		t.Errorf("user: %+v", u)
	}
	if u.CampusID == nil || u.DisplayName == nil || *u.DisplayName != "User 01" || u.ImageURL == nil || !strings.Contains(*u.ImageURL, "medium") {
		t.Errorf("user profile: campus=%v display=%v image=%v", u.CampusID, u.DisplayName, u.ImageURL)
	}
	// The campus, with the zone the logtime mirror cuts days in.
	var campuses int
	if err := f.db.QueryRow(ctx, `SELECT count(*) FROM campuses WHERE id = $1 AND time_zone = 'Asia/Seoul' AND language = 'ko'`, u.CampusID).Scan(&campuses); err != nil || campuses != 1 {
		t.Errorf("campus row for %v: %d %v", u.CampusID, campuses, err)
	}
	if ttl := sess.ExpiresAt.Sub(f.now); ttl < DefaultSessionTTL-time.Minute || ttl > DefaultSessionTTL+time.Minute {
		t.Errorf("session ttl %v", ttl)
	}

	// The code is single-use.
	if _, err := f.svc.Exchange(ctx, code, nil); !errors.Is(err, ErrInvalidCode) {
		t.Errorf("second exchange: %v", err)
	}

	p, err := f.svc.Authenticate(ctx, sess.Token)
	if err != nil || p.UserID != 100001 || p.Platform != "ios" || p.Timezone != "Asia/Seoul" || p.Locale != "ko" || p.IsDemo {
		t.Fatalf("authenticate: %+v %v", p, err)
	}
	for _, bad := range []string{"", "nope", sess.Token + "x", strings.ToUpper(sess.Token)} {
		if _, err := f.svc.Authenticate(ctx, bad); !errors.Is(err, ErrUnauthorized) {
			t.Errorf("token %q accepted: %v", bad, err)
		}
	}

	// Everything a login must leave behind.
	tok, err := f.q.GetIntraToken(ctx, 100001)
	if err != nil {
		t.Fatal(err)
	}
	if at, err := f.cipher.Decrypt(100001, uint8(tok.KeyVersion), tok.AccessTokenEnc); err != nil || at != "at-1" {
		t.Errorf("access token: %q %v", at, err)
	}
	if rt, err := f.cipher.Decrypt(100001, uint8(tok.KeyVersion), tok.RefreshTokenEnc); err != nil || rt != "rt-1" {
		t.Errorf("refresh token: %q %v", rt, err)
	}
	if tok.Scope != "public projects" || tok.InvalidSince != nil || tok.AccessTokenExpiresAt.Before(f.now.Add(time.Hour)) {
		t.Errorf("token row: %+v", tok)
	}
	if st, err := f.q.GetSyncState(ctx, 100001); err != nil || st.NextSyncAt.After(time.Now()) || st.PausedReason != nil {
		t.Errorf("sync state: %+v %v", st, err)
	}
	var settings, projects int
	if err := f.db.QueryRow(ctx, `SELECT count(*) FROM notification_settings WHERE user_id = 100001`).Scan(&settings); err != nil || settings != 1 {
		t.Errorf("notification settings: %d %v", settings, err)
	}
	if err := f.db.QueryRow(ctx, `SELECT count(*) FROM projects`).Scan(&projects); err != nil || projects != 12 {
		t.Errorf("projects preloaded: %d %v", projects, err)
	}

	// A second login keeps the user's own settings, rotates the tokens and
	// un-pauses the sync.
	if _, err := f.svc.UpdateUser(ctx, 100001, ptr("Europe/Paris"), ptr("fr")); err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.Exec(ctx, `UPDATE sync_states SET paused_reason = 'token_invalid' WHERE user_id = 100001`); err != nil {
		t.Fatal(err)
	}
	redirect = f.login(t, "android", "good-code")
	sess2, err := f.svc.Exchange(ctx, redirect.Query().Get("code"), ptr("1.0.3"))
	if err != nil {
		t.Fatal(err)
	}
	if sess2.User.Timezone != "Europe/Paris" || sess2.User.Locale != "fr" {
		t.Errorf("re-login must keep preferences: %+v", sess2.User)
	}
	tok, _ = f.q.GetIntraToken(ctx, 100001)
	if at, _ := f.cipher.Decrypt(100001, uint8(tok.KeyVersion), tok.AccessTokenEnc); at != "at-2" {
		t.Errorf("token not rotated: %q", at)
	}
	if st, _ := f.q.GetSyncState(ctx, 100001); st.PausedReason != nil {
		t.Error("re-login should un-pause the sync")
	}
	p2, _ := f.svc.Authenticate(ctx, sess2.Token)
	if p2.Platform != "android" {
		t.Errorf("platform: %+v", p2)
	}
	var sessions int
	_ = f.db.QueryRow(ctx, `SELECT count(*) FROM sessions WHERE user_id = 100001 AND revoked_at IS NULL`).Scan(&sessions)
	if sessions != 2 {
		t.Errorf("sessions: %d", sessions)
	}

	// Logout revokes just that session.
	if err := f.svc.Logout(ctx, p.SessionID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.Authenticate(ctx, sess.Token); !errors.Is(err, ErrUnauthorized) {
		t.Error("revoked session still valid")
	}
	if _, err := f.svc.Authenticate(ctx, sess2.Token); err != nil {
		t.Error("other session lost")
	}

	// Account deletion cascades.
	if err := f.svc.DeleteUser(ctx, 100001); err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.Authenticate(ctx, sess2.Token); !errors.Is(err, ErrUnauthorized) {
		t.Error("session survived account deletion")
	}
	if _, err := f.q.GetIntraToken(ctx, 100001); err == nil {
		t.Error("tokens survived account deletion")
	}
	var mirror int
	_ = f.db.QueryRow(ctx, `SELECT count(*) FROM intra_users WHERE id = 100001`).Scan(&mirror)
	if mirror != 1 {
		t.Error("the intra mirror row must stay")
	}
	if err := f.svc.DeleteUser(ctx, 100001); !errors.Is(err, ErrNotFound) {
		t.Errorf("second delete: %v", err)
	}
}

func TestLoginCodeExpires(t *testing.T) {
	f := newFixture(t, false)
	redirect := f.login(t, "ios", "good-code")
	f.now = f.now.Add(DefaultLoginCodeTTL + 2*time.Second)
	// The database compares against its own clock, so wait for it too.
	if _, err := f.db.Exec(context.Background(), `UPDATE login_codes SET expires_at = now() - interval '1 second'`); err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.Exchange(context.Background(), redirect.Query().Get("code"), nil); !errors.Is(err, ErrInvalidCode) {
		t.Errorf("expired code: %v", err)
	}
}

func TestCallbackFailures(t *testing.T) {
	f := newFixture(t, false)
	ctx := context.Background()
	start, _ := f.svc.StartLogin("ios")
	su, _ := url.Parse(start)
	state := su.Query().Get("state")

	cases := []struct {
		name string
		p    CallbackParams
		want string
	}{
		{"user refused", CallbackParams{State: state, Error: "access_denied", ErrorDescription: "The resource owner denied the request."}, CallbackAccessDenied},
		{"no code", CallbackParams{State: state}, CallbackIntraDenied},
		{"intra rejects the code", CallbackParams{State: state, Code: "stale-code"}, CallbackIntraDenied},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			loc, err := f.svc.FinishLogin(ctx, tc.p)
			if err != nil {
				t.Fatal(err)
			}
			u, _ := url.Parse(loc)
			if u.Host != "app.example.com" || u.Query().Get("error") != tc.want || u.Query().Get("code") != "" {
				t.Errorf("redirect %s, want error=%s", loc, tc.want)
			}
		})
	}
	var users int
	_ = f.db.QueryRow(ctx, `SELECT count(*) FROM users`).Scan(&users)
	if users != 0 {
		t.Errorf("failed logins must not create users: %d", users)
	}

	if _, err := f.svc.FinishLogin(ctx, CallbackParams{State: "bogus", Code: "good-code"}); !errors.Is(err, ErrInvalidState) {
		t.Errorf("bad state: %v", err)
	}
	if _, err := f.svc.StartLogin("web"); err == nil {
		t.Error("web platform accepted")
	}

	// The intra is down: the app learns it is temporary.
	f.intra.srv.Close()
	loc, err := f.svc.FinishLogin(ctx, CallbackParams{State: state, Code: "good-code"})
	if err != nil {
		t.Fatal(err)
	}
	if u, _ := url.Parse(loc); u.Query().Get("error") != CallbackIntraUnavailable {
		t.Errorf("intra down: %s", loc)
	}
}

func TestUpdateUserValidation(t *testing.T) {
	f := newFixture(t, false)
	ctx := context.Background()
	redirect := f.login(t, "ios", "good-code")
	if _, err := f.svc.Exchange(ctx, redirect.Query().Get("code"), nil); err != nil {
		t.Fatal(err)
	}
	var ve *ValidationError
	if _, err := f.svc.UpdateUser(ctx, 100001, ptr("Mars/Olympus"), nil); !errors.As(err, &ve) || ve.Field != "timezone" {
		t.Errorf("bad zone: %v", err)
	}
	if _, err := f.svc.UpdateUser(ctx, 100001, nil, ptr("ja")); !errors.As(err, &ve) || ve.Field != "locale" {
		t.Errorf("bad locale: %v", err)
	}
	u, err := f.svc.UpdateUser(ctx, 100001, nil, ptr("pt"))
	if err != nil || u.Locale != "pt" || u.Timezone != "Asia/Seoul" {
		t.Errorf("partial update: %+v %v", u, err)
	}
	if _, err := f.svc.User(ctx, 424242); !errors.Is(err, ErrNotFound) {
		t.Errorf("unknown user: %v", err)
	}
}

func TestDemoLogin(t *testing.T) {
	ctx := context.Background()
	off := newFixture(t, false)
	if _, err := off.svc.DemoLogin(ctx, "review-code-2026"); !errors.Is(err, ErrDemoDisabled) {
		t.Errorf("disabled: %v", err)
	}

	f := newFixture(t, true)
	if _, err := f.svc.DemoLogin(ctx, "wrong"); !errors.Is(err, ErrInvalidCode) {
		t.Errorf("wrong code: %v", err)
	}
	if _, err := f.svc.DemoLogin(ctx, "review-code-2026"); !errors.Is(err, ErrDemoDisabled) {
		t.Errorf("not seeded: %v", err)
	}
	if demo.UserID != DemoUserID {
		t.Fatalf("demo.UserID %d and auth.DemoUserID %d disagree", demo.UserID, DemoUserID)
	}
	if _, err := demo.Seed(ctx, f.db, demo.Options{}); err != nil {
		t.Fatal(err)
	}
	sess, err := f.svc.DemoLogin(ctx, "review-code-2026")
	if err != nil {
		t.Fatal(err)
	}
	if !sess.User.IsDemo || sess.User.ID != DemoUserID || sess.User.Login != demo.Login {
		t.Errorf("demo session: %+v", sess.User)
	}
	p, err := f.svc.Authenticate(ctx, sess.Token)
	if err != nil || !p.IsDemo || p.Platform != PlatformWeb {
		t.Errorf("demo principal: %+v %v", p, err)
	}
}

func ptr(s string) *string { return &s }
