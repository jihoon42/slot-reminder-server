package intra

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"
)

func TestAuthorizeURL(t *testing.T) {
	c := New("uid-123", "secret")
	got := c.AuthorizeURL("https://api.example.com/v1/auth/callback", "st4te")
	u, err := url.Parse(got)
	if err != nil {
		t.Fatal(err)
	}
	if u.Scheme != "https" || u.Host != "api.intra.42.fr" || u.Path != "/oauth/authorize" {
		t.Errorf("url: %s", got)
	}
	q := u.Query()
	if q.Get("client_id") != "uid-123" || q.Get("response_type") != "code" || q.Get("state") != "st4te" ||
		q.Get("redirect_uri") != "https://api.example.com/v1/auth/callback" || q.Get("scope") != "public projects" {
		t.Errorf("query: %v", q)
	}
	if strings.Contains(got, "secret") {
		t.Error("the client secret must never appear in the authorize URL")
	}
	if !strings.Contains(c.AuthorizeURL("r", "s", "public"), "scope=public&") {
		t.Error("explicit scopes should be used")
	}
}

func TestExchangeAndRefresh(t *testing.T) {
	f := newFakeIntra(t)
	var forms []url.Values
	f.routes["/oauth/token"] = func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil {
			t.Error(err)
		}
		forms = append(forms, r.PostForm)
		if r.Header.Get("Content-Type") != "application/x-www-form-urlencoded" {
			t.Errorf("content type: %s", r.Header.Get("Content-Type"))
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"access_token":"at-%d","token_type":"bearer","expires_in":7200,"refresh_token":"rt-%d","scope":"public projects","created_at":1789300000}`, len(forms), len(forms))
	}
	c := f.client()
	before := time.Now()
	tok, err := c.Exchange(context.Background(), "the-code", "https://api.example.com/cb")
	if err != nil {
		t.Fatal(err)
	}
	if tok.AccessToken != "at-1" || tok.RefreshToken != "rt-1" || tok.Scope != "public projects" {
		t.Errorf("token: %+v", tok)
	}
	if ttl := tok.ExpiresAt.Sub(before); ttl < 7199*time.Second || ttl > 7201*time.Second {
		t.Errorf("expiry should be ~2h from now, got %v", ttl)
	}
	want := url.Values{"grant_type": {"authorization_code"}, "code": {"the-code"}, "redirect_uri": {"https://api.example.com/cb"},
		"client_id": {"uid"}, "client_secret": {"secret"}}
	if forms[0].Encode() != want.Encode() {
		t.Errorf("exchange form:\n got %v\nwant %v", forms[0], want)
	}

	tok2, err := c.Refresh(context.Background(), tok.RefreshToken)
	if err != nil {
		t.Fatal(err)
	}
	if tok2.AccessToken != "at-2" || tok2.RefreshToken != "rt-2" {
		t.Errorf("rotated token: %+v", tok2)
	}
	want = url.Values{"grant_type": {"refresh_token"}, "refresh_token": {"rt-1"}, "client_id": {"uid"}, "client_secret": {"secret"}}
	if forms[1].Encode() != want.Encode() {
		t.Errorf("refresh form:\n got %v\nwant %v", forms[1], want)
	}
}

func TestTokenEndpointErrors(t *testing.T) {
	long := strings.Repeat("x", 600) // pushes the error past the body snippet
	cases := []struct {
		name     string
		status   int
		body     string
		sentinel error
	}{
		{"invalid_grant", 400, `{"error":"invalid_grant","error_description":"The provided authorization grant is invalid, expired, revoked, does not match the redirection URI used in the authorization request, or was issued to another client."}`, ErrInvalidGrant},
		{"invalid_grant 401", 401, `{"error":"invalid_grant","error_description":"revoked"}`, ErrInvalidGrant},
		{"invalid_grant after a long description", 400, `{"error_description":"` + long + `","error":"invalid_grant"}`, ErrInvalidGrant},
		{"invalid_client", 401, `{"error":"invalid_client","error_description":"Client authentication failed"}`, ErrPermanent},
		{"other 400", 400, `{"error":"invalid_request"}`, ErrPermanent},
		{"429", 429, `{}`, ErrRateLimited},
		{"500", 500, ``, ErrTransient},
		{"no access token", 200, `{"token_type":"bearer"}`, ErrPermanent},
		{"garbage", 200, `nope`, ErrPermanent},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newFakeIntra(t)
			f.routes["/oauth/token"] = f.static(tc.status, tc.body)
			_, err := f.client().Refresh(context.Background(), "rt")
			if !errors.Is(err, tc.sentinel) {
				t.Fatalf("got %v, want %v", err, tc.sentinel)
			}
			if strings.Contains(err.Error(), "secret") {
				t.Errorf("error text leaks the client secret: %v", err)
			}
		})
	}
}

func TestTokenErrorNeverEchoesTokens(t *testing.T) {
	f := newFakeIntra(t)
	f.routes["/oauth/token"] = f.static(400, `{"error":"invalid_grant"}`)
	_, err := f.client().Refresh(context.Background(), "rt-super-secret")
	if err == nil || strings.Contains(err.Error(), "rt-super-secret") {
		t.Fatalf("refresh token in error: %v", err)
	}
}
