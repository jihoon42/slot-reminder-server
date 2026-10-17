package api

import (
	"bytes"
	"context"
	"net/http"
	"net/url"
	"testing"

	"github.com/jihoon42/slot-reminder-server/internal/auth"
	"github.com/jihoon42/slot-reminder-server/internal/demo"
	"github.com/jihoon42/slot-reminder-server/internal/intra"
	"github.com/jihoon42/slot-reminder-server/internal/store"
	"github.com/jihoon42/slot-reminder-server/internal/testdb"
)

// newAuthService is the real login service on the test database: demo login
// open, no 42 behind it (the demo flow never calls the intra).
func newAuthService(t *testing.T, pool *store.Pool) *auth.Service {
	t.Helper()
	signer, err := auth.NewStateSigner(bytes.Repeat([]byte{3}, 32), 0)
	if err != nil {
		t.Fatal(err)
	}
	cipher, err := auth.NewTokenCipher(map[uint8][]byte{1: bytes.Repeat([]byte{1}, 32)})
	if err != nil {
		t.Fatal(err)
	}
	app, _ := url.Parse("https://app.example.com/login")
	svc, err := auth.New(pool, intra.New("uid", "secret"), signer, cipher, auth.Options{
		CallbackURL: "https://api.example.com/v1/auth/callback", AppReturnURL: app, DemoEnabled: true, DemoCode: "review-code-2026"})
	if err != nil {
		t.Fatal(err)
	}
	return svc
}

func countRows(t *testing.T, pool *store.Pool, where string) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(context.Background(), "SELECT count(*) FROM "+where).Scan(&n); err != nil {
		t.Fatalf("count %s: %v", where, err)
	}
	return n
}

// The review account's campus is the seed's synthetic row (demo.CampusID),
// not a 42 campus: /me and the login response leave campus_id out for it,
// so the apps' settings screens do not show "campus -1". A real account's
// campus is shown as before.
func TestDemoAccountHasNoCampusId(t *testing.T) {
	pool := testdb.New(t)
	ctx := context.Background()
	if _, err := demo.Seed(ctx, pool, demo.Options{}); err != nil {
		t.Fatal(err)
	}
	h := New(Deps{DB: fakeDB{}, Queries: pool, Tx: pool, Version: "test", Auth: newAuthService(t, pool)})

	rec, body := request(t, h, http.MethodPost, "/v1/auth/demo", "", `{"code":"review-code-2026"}`)
	if rec.Code != 200 {
		t.Fatalf("demo login: %d %s", rec.Code, rec.Body.String())
	}
	user, _ := body["user"].(map[string]any)
	if _, has := user["campus_id"]; has || user["is_demo"] != true {
		t.Errorf("login response user: %v", user)
	}
	token := body["session_token"].(string)
	rec, body = request(t, h, http.MethodGet, "/v1/me", token, "")
	if _, has := body["campus_id"]; rec.Code != 200 || has || body["is_demo"] != true {
		t.Errorf("GET /me on the demo account: %d %v", rec.Code, body)
	}
	if n := countRows(t, pool, "intra_users WHERE id = -1 AND campus_id = -1"); n != 1 {
		t.Errorf("the synthetic campus should stay on the row (the logtime marks hang on it): %d", n)
	}

	// A real account shows its 42 campus.
	mustExec(t, pool, `INSERT INTO intra_users (id, login, campus_id) VALUES (100001, 'user01', 69)`)
	mustExec(t, pool, `INSERT INTO users (id) VALUES (100001)`)
	mustExec(t, pool, `INSERT INTO sessions (user_id, token_hash, platform, expires_at) VALUES (100001, $1, 'ios', now() + interval '1 day')`, auth.HashSecret("tok-real"))
	rec, body = request(t, h, http.MethodGet, "/v1/me", "tok-real", "")
	if rec.Code != 200 || body["campus_id"] != float64(69) || body["is_demo"] != false {
		t.Errorf("GET /me on a real account: %d %v", rec.Code, body)
	}
}

// The review account survives its own DELETE /me: the data is put back to
// the seed, the session that asked is gone, and the next demo login works
// (docs/architecture.md §5.7). A real account is deleted outright.
func TestDeleteMeOnTheDemoAccountReseeds(t *testing.T) {
	pool := testdb.New(t)
	ctx := context.Background()
	if _, err := demo.Seed(ctx, pool, demo.Options{}); err != nil {
		t.Fatal(err)
	}
	h := New(Deps{DB: fakeDB{}, Queries: pool, Tx: pool, Version: "test", Auth: newAuthService(t, pool),
		DemoReset: func(ctx context.Context) error {
			_, err := demo.Seed(ctx, pool, demo.Options{})
			return err
		}})
	login := func() string {
		t.Helper()
		rec, body := request(t, h, http.MethodPost, "/v1/auth/demo", "", `{"code":"review-code-2026"}`)
		if rec.Code != 200 {
			t.Fatalf("demo login: %d %s", rec.Code, rec.Body.String())
		}
		return body["session_token"].(string)
	}

	token := login()
	// The reviewer changes a setting and removes a timetable, then "deletes the account".
	if rec, _ := request(t, h, http.MethodPatch, "/v1/me", token, `{"locale":"fr"}`); rec.Code != 200 {
		t.Fatalf("patch: %d %s", rec.Code, rec.Body.String())
	}
	mustExec(t, pool, `DELETE FROM timetables WHERE user_id = $1`, demo.UserID)
	if rec, _ := request(t, h, http.MethodDelete, "/v1/me", token, ""); rec.Code != 204 {
		t.Fatalf("delete: %d %s", rec.Code, rec.Body.String())
	}
	if rec, _ := request(t, h, http.MethodGet, "/v1/me", token, ""); rec.Code != 401 {
		t.Errorf("the session that deleted the account still works: %d", rec.Code)
	}

	// The account is still there, with the seed's data and preferences.
	token = login()
	rec, body := request(t, h, http.MethodGet, "/v1/me", token, "")
	if rec.Code != 200 || body["is_demo"] != true || body["login"] != demo.Login || body["locale"] != demo.DefaultLocale {
		t.Errorf("me after reset: %d %v", rec.Code, body)
	}
	for where, want := range map[string]int{
		"users WHERE id = -1": 1, "timetables WHERE user_id = -1": 1, "evaluations WHERE id < 0": 5, "slots WHERE user_id = -1": 24,
		"sessions WHERE user_id = -1 AND revoked_at IS NULL": 1, "sessions WHERE user_id = -1 AND revoked_at IS NOT NULL": 1,
	} {
		if n := countRows(t, pool, where); n != want {
			t.Errorf("%s: %d rows, want %d", where, n, want)
		}
	}
	if rec, list := requestList(t, h, http.MethodGet, "/v1/me/timetables", token, ""); rec.Code != 200 || len(list) != 1 {
		t.Errorf("timetables after reset: %d %v", rec.Code, list)
	}

	// A real account goes through the cascade as before.
	mustExec(t, pool, `INSERT INTO intra_users (id, login) VALUES (100001, 'user01')`)
	mustExec(t, pool, `INSERT INTO users (id) VALUES (100001)`)
	mustExec(t, pool, `INSERT INTO sessions (user_id, token_hash, platform, expires_at) VALUES (100001, $1, 'ios', now() + interval '1 day')`, auth.HashSecret("tok-real"))
	if rec, _ := request(t, h, http.MethodDelete, "/v1/me", "tok-real", ""); rec.Code != 204 {
		t.Fatalf("delete real account: %d %s", rec.Code, rec.Body.String())
	}
	if n := countRows(t, pool, "users WHERE id = 100001"); n != 0 {
		t.Errorf("real account still there")
	}
	if n := countRows(t, pool, "users WHERE id = -1"); n != 1 {
		t.Errorf("demo account gone with the real one")
	}
}
