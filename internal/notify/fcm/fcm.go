// Package fcm pushes to Android devices through the FCM HTTP v1 API,
// authenticating as a Firebase service account (RS256 JWT → OAuth 2 access
// token). Standard library only, like the APNs adapter.
//
// Reference: firebase.google.com/docs/cloud-messaging/send-message and
// developers.google.com/identity/protocols/oauth2/service-account.
package fcm

import (
	"bytes"
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/jihoon42/slot-reminder-server/internal/notify"
)

const (
	DefaultEndpoint = "https://fcm.googleapis.com"
	scope           = "https://www.googleapis.com/auth/firebase.messaging"
	tokenLeeway     = 2 * time.Minute
)

// Client sends for one Firebase project.
type Client struct {
	projectID   string
	clientEmail string
	tokenURI    string
	key         *rsa.PrivateKey
	endpoint    string
	http        *http.Client
	now         func() time.Time
	mu          sync.Mutex
	accessToken string
	expiry      time.Time
}

// Option configures New.
type Option func(*Client)

// WithHTTPClient replaces the HTTP client (tests point it at a fake).
func WithHTTPClient(h *http.Client) Option { return func(c *Client) { c.http = h } }

// WithEndpoint overrides the FCM origin (tests).
func WithEndpoint(origin string) Option {
	return func(c *Client) { c.endpoint = strings.TrimRight(origin, "/") }
}

// WithTokenURI overrides the OAuth token endpoint from the service account
// file (tests).
func WithTokenURI(uri string) Option { return func(c *Client) { c.tokenURI = uri } }

// New parses a service-account JSON file (the one Firebase console →
// Project settings → Service accounts hands out).
func New(serviceAccountJSON []byte, opts ...Option) (*Client, error) {
	var sa struct {
		Type        string `json:"type"`
		ProjectID   string `json:"project_id"`
		ClientEmail string `json:"client_email"`
		PrivateKey  string `json:"private_key"`
		TokenURI    string `json:"token_uri"`
	}
	if err := json.Unmarshal(serviceAccountJSON, &sa); err != nil {
		return nil, fmt.Errorf("fcm: service account file: %w", err)
	}
	if sa.Type != "service_account" || sa.ProjectID == "" || sa.ClientEmail == "" || sa.PrivateKey == "" {
		return nil, errors.New("fcm: service account file lacks type/project_id/client_email/private_key")
	}
	block, _ := pem.Decode([]byte(sa.PrivateKey))
	if block == nil {
		return nil, errors.New("fcm: private_key is not PEM")
	}
	parsed, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		return nil, fmt.Errorf("fcm: private_key: %w", err)
	}
	key, ok := parsed.(*rsa.PrivateKey)
	if !ok {
		return nil, errors.New("fcm: private_key is not RSA")
	}
	c := &Client{projectID: sa.ProjectID, clientEmail: sa.ClientEmail, tokenURI: sa.TokenURI, key: key,
		endpoint: DefaultEndpoint, http: &http.Client{Timeout: 15 * time.Second}, now: time.Now}
	if c.tokenURI == "" {
		c.tokenURI = "https://oauth2.googleapis.com/token"
	}
	for _, o := range opts {
		o(c)
	}
	return c, nil
}

// Push implements notify.Pusher.
func (c *Client) Push(ctx context.Context, target notify.Target, msg notify.Message) (string, error) {
	body, err := Payload(target.Token, msg)
	if err != nil {
		return "", &notify.PushError{Reason: err.Error()}
	}
	name, err := c.send(ctx, body, false)
	var pe *notify.PushError
	if errors.As(err, &pe) && pe.Status == http.StatusUnauthorized {
		name, err = c.send(ctx, body, true) // stale access token: fetch a new one once
	}
	return name, err
}

func (c *Client) send(ctx context.Context, body []byte, freshToken bool) (string, error) {
	token, err := c.accessTokenFor(ctx, freshToken)
	if err != nil {
		return "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.endpoint+"/v1/projects/"+c.projectID+"/messages:send", bytes.NewReader(body))
	if err != nil {
		return "", err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json; charset=utf-8")
	resp, err := c.http.Do(req)
	if err != nil {
		return "", fmt.Errorf("fcm: %w", err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if resp.StatusCode == http.StatusOK {
		var ok struct {
			Name string `json:"name"`
		}
		_ = json.Unmarshal(raw, &ok)
		return ok.Name, nil
	}
	return "", classify(resp.StatusCode, raw)
}

// classify maps an FCM error body to what the dispatcher does.
func classify(status int, raw []byte) *notify.PushError {
	var body struct {
		Error struct {
			Status  string `json:"status"`
			Message string `json:"message"`
			Details []struct {
				Type      string `json:"@type"`
				ErrorCode string `json:"errorCode"`
			} `json:"details"`
		} `json:"error"`
	}
	_ = json.Unmarshal(raw, &body)
	code := body.Error.Status
	for _, d := range body.Error.Details {
		if d.ErrorCode != "" {
			code = d.ErrorCode
		}
	}
	if code == "" {
		code = http.StatusText(status)
	}
	e := &notify.PushError{Status: status, Reason: code}
	switch code {
	case "UNREGISTERED", "NOT_FOUND", "SENDER_ID_MISMATCH":
		e.Invalid = true
	case "INVALID_ARGUMENT":
		// A malformed registration token is the device's fault; anything
		// else about the request is ours and will not fix itself.
		e.Invalid = strings.Contains(strings.ToLower(body.Error.Message), "registration token")
	case "UNAVAILABLE", "INTERNAL", "QUOTA_EXCEEDED", "RESOURCE_EXHAUSTED", "UNAUTHENTICATED":
		e.Retry = true
	default:
		e.Retry = status >= 500 || status == http.StatusTooManyRequests
	}
	return e
}

// Payload builds the v1 message: a display notification plus string data
// for deep links; the dedupe key becomes the notification tag so a
// re-sent message replaces its earlier copy.
func Payload(token string, msg notify.Message) ([]byte, error) {
	data := map[string]string{"notification_id": fmt.Sprint(msg.ID), "kind": string(msg.Kind)}
	for k, v := range msg.Data {
		switch x := v.(type) {
		case string:
			data[k] = x
		default:
			b, err := json.Marshal(x)
			if err != nil {
				return nil, err
			}
			data[k] = string(b)
		}
	}
	android := map[string]any{
		"priority":     "high",
		"notification": map[string]any{"tag": msg.CollapseID, "sound": "default"},
	}
	if !msg.Expires.IsZero() {
		ttl := time.Until(msg.Expires)
		if ttl < 0 {
			ttl = 0
		}
		android["ttl"] = fmt.Sprintf("%ds", int(ttl/time.Second))
	}
	root := map[string]any{"message": map[string]any{
		"token":        token,
		"notification": map[string]string{"title": msg.Title, "body": msg.Body},
		"data":         data,
		"android":      android,
	}}
	return json.Marshal(root)
}

// accessTokenFor returns a cached OAuth 2 access token, exchanging a fresh
// RS256 assertion when it is missing, about to expire, or fresh is set.
func (c *Client) accessTokenFor(ctx context.Context, fresh bool) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.now()
	if !fresh && c.accessToken != "" && now.Add(tokenLeeway).Before(c.expiry) {
		return c.accessToken, nil
	}
	assertion, err := c.assertion(now)
	if err != nil {
		return "", err
	}
	form := url.Values{"grant_type": {"urn:ietf:params:oauth:grant-type:jwt-bearer"}, "assertion": {assertion}}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.tokenURI, strings.NewReader(form.Encode()))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := c.http.Do(req)
	if err != nil {
		return "", fmt.Errorf("fcm: token endpoint: %w", err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if resp.StatusCode != http.StatusOK {
		return "", &notify.PushError{Status: resp.StatusCode, Reason: "token endpoint: " + strings.TrimSpace(string(raw)), Retry: resp.StatusCode >= 500}
	}
	var tok struct {
		AccessToken string `json:"access_token"`
		ExpiresIn   int    `json:"expires_in"`
	}
	if err := json.Unmarshal(raw, &tok); err != nil || tok.AccessToken == "" {
		return "", errors.New("fcm: token endpoint returned no access_token")
	}
	c.accessToken = tok.AccessToken
	c.expiry = now.Add(time.Duration(tok.ExpiresIn) * time.Second)
	return c.accessToken, nil
}

// assertion is the signed JWT the token endpoint exchanges.
func (c *Client) assertion(now time.Time) (string, error) {
	header, _ := json.Marshal(map[string]string{"alg": "RS256", "typ": "JWT"})
	claims, _ := json.Marshal(map[string]any{
		"iss": c.clientEmail, "scope": scope, "aud": c.tokenURI,
		"iat": now.Unix(), "exp": now.Add(time.Hour).Unix(),
	})
	input := b64(header) + "." + b64(claims)
	digest := sha256.Sum256([]byte(input))
	sig, err := rsa.SignPKCS1v15(rand.Reader, c.key, crypto.SHA256, digest[:])
	if err != nil {
		return "", fmt.Errorf("fcm: sign assertion: %w", err)
	}
	return input + "." + b64(sig), nil
}

func b64(b []byte) string { return base64.RawURLEncoding.EncodeToString(b) }

// VerifyAssertion checks an assertion this package minted (tests).
func VerifyAssertion(token string, pub *rsa.PublicKey) (issuer, audience string, err error) {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return "", "", errors.New("not a JWT")
	}
	sig, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil {
		return "", "", err
	}
	digest := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if err := rsa.VerifyPKCS1v15(pub, crypto.SHA256, digest[:], sig); err != nil {
		return "", "", err
	}
	var claims struct {
		Iss   string `json:"iss"`
		Aud   string `json:"aud"`
		Scope string `json:"scope"`
	}
	cb, _ := base64.RawURLEncoding.DecodeString(parts[1])
	if json.Unmarshal(cb, &claims) != nil || claims.Scope != scope {
		return "", "", errors.New("bad claims")
	}
	return claims.Iss, claims.Aud, nil
}
