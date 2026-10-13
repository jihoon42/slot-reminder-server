package intra

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

// Token is what the token endpoint returns, with expires_in already turned
// into an instant. RefreshToken rotates on every refresh and the intra
// invalidates the previous access token at that moment (probe-verified), so
// callers persist a new Token before using it.
type Token struct {
	AccessToken  string
	RefreshToken string
	ExpiresAt    time.Time
	Scope        string
}

// Scopes the app asks for. "projects" is required to read /v2/me/slots
// (probe: 403 without it); the consent screen words it as managing slots,
// which the login page explains (architecture.md §5.1).
var Scopes = []string{"public", "projects"}

// AuthorizeURL is where the login flow sends the user's browser.
func (c *Client) AuthorizeURL(redirectURI, state string, scopes ...string) string {
	if len(scopes) == 0 {
		scopes = Scopes
	}
	return c.baseURL + "/oauth/authorize?" + url.Values{
		"client_id":     {c.clientID},
		"redirect_uri":  {redirectURI},
		"response_type": {"code"},
		"scope":         {strings.Join(scopes, " ")},
		"state":         {state},
	}.Encode()
}

// Exchange trades the authorization code from the callback for tokens.
// redirectURI must equal the one used in AuthorizeURL.
func (c *Client) Exchange(ctx context.Context, code, redirectURI string) (Token, error) {
	return c.token(ctx, url.Values{
		"grant_type":   {"authorization_code"},
		"code":         {code},
		"redirect_uri": {redirectURI},
	})
}

// Refresh rotates the tokens. ErrInvalidGrant means the refresh token is
// dead (revoked, already used, or the user logged in elsewhere with a
// conflicting session): the user has to log in again.
func (c *Client) Refresh(ctx context.Context, refreshToken string) (Token, error) {
	return c.token(ctx, url.Values{
		"grant_type":    {"refresh_token"},
		"refresh_token": {refreshToken},
	})
}

// The application's own token (the client_credentials grant), for the
// reads the intra refuses a student token: the user's exam registrations
// (/v2/users/:id/exams is 403 for a student, 200 for the application,
// probe 2026-10-14). It carries no refresh token and is simply fetched
// again when it expires, or once when a call answers 401 (revoked early).
// Such a token can read any user's exams, so the one rule of its use is
// that it is only ever asked about the user being synced, by that user's
// own 42 id (architecture.md §6). It is never logged.
const appTokenLeeway = 5 * time.Minute

type appToken struct {
	mu        sync.Mutex
	token     string
	expiresAt time.Time
}

// appAccessToken returns the application token, fetching a new one when
// none is cached, when the cached one expires within appTokenLeeway, or
// when stale names the cached one (a call with it answered 401). A stale
// token another caller has already replaced is not fetched twice.
func (c *Client) appAccessToken(ctx context.Context, stale string) (string, error) {
	c.app.mu.Lock()
	defer c.app.mu.Unlock()
	if c.app.token != "" && c.app.token != stale && time.Until(c.app.expiresAt) > appTokenLeeway {
		return c.app.token, nil
	}
	tok, err := c.token(ctx, url.Values{"grant_type": {"client_credentials"}})
	if err != nil {
		return "", err
	}
	c.app.token, c.app.expiresAt = tok.AccessToken, tok.ExpiresAt
	return c.app.token, nil
}

type wireToken struct {
	AccessToken  string `json:"access_token"`
	RefreshToken string `json:"refresh_token"`
	ExpiresIn    int    `json:"expires_in"`
	Scope        string `json:"scope"`
	Error        string `json:"error"`
	ErrorDesc    string `json:"error_description"`
}

func (c *Client) token(ctx context.Context, form url.Values) (Token, error) {
	const op = "POST /oauth/token"
	form.Set("client_id", c.clientID)
	form.Set("client_secret", c.clientSecret)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+"/oauth/token", strings.NewReader(form.Encode()))
	if err != nil {
		return Token{}, &Error{Kind: KindPermanent, Op: op, Err: err}
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	received := time.Now()
	r, err := c.do(req, op)
	if err != nil {
		// The intra answers 400/401 with {"error": "invalid_grant", ...} when
		// the code or refresh token is unusable. That is not a config problem.
		var e *Error
		if errors.As(err, &e) && r != nil && (e.Status == http.StatusBadRequest || e.Status == http.StatusUnauthorized) {
			var w wireToken
			_ = json.Unmarshal(r.body, &w)
			if w.Error == "invalid_grant" {
				e.Kind = KindInvalidGrant
			} else if e.Status == http.StatusUnauthorized {
				e.Kind = KindPermanent // invalid_client: our credentials, not the user's token
			}
		}
		return Token{}, err
	}
	var w wireToken
	if err := json.Unmarshal(r.body, &w); err != nil {
		return Token{}, &Error{Kind: KindPermanent, Op: op, Status: r.status, Err: err}
	}
	if w.AccessToken == "" || w.ExpiresIn <= 0 {
		return Token{}, &Error{Kind: KindPermanent, Op: op, Status: r.status, Body: "token response without access_token/expires_in"}
	}
	return Token{
		AccessToken:  w.AccessToken,
		RefreshToken: w.RefreshToken,
		ExpiresAt:    received.Add(time.Duration(w.ExpiresIn) * time.Second),
		Scope:        w.Scope,
	}, nil
}
