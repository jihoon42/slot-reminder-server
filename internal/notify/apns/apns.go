// Package apns pushes to iOS devices through Apple's HTTP/2 provider API
// with token-based (JWT, .p8) authentication. Standard library only: the
// JWT is thirty lines and Go's http client speaks HTTP/2 to TLS hosts.
//
// Reference: "Sending notification requests to APNs" and "Handling
// notification responses from APNs" (developer.apple.com).
package apns

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jihoon42/slot-reminder-server/internal/notify"
)

const (
	ProductionHost = "https://api.push.apple.com"
	SandboxHost    = "https://api.sandbox.push.apple.com"

	// Apple: refresh the provider token at least once an hour and not more
	// often than every 20 minutes.
	tokenLifetime = 50 * time.Minute
	maxPayload    = 4096
)

// Client signs and sends requests for one app (topic = bundle id).
type Client struct {
	key    *ecdsa.PrivateKey
	keyID  string
	teamID string
	topic  string
	http   *http.Client
	hosts  map[string]string // env → origin
	now    func() time.Time
	mu     sync.Mutex
	jwt    string
	issued time.Time
}

// Option configures New.
type Option func(*Client)

// WithHTTPClient replaces the HTTP client (tests point it at a fake).
func WithHTTPClient(h *http.Client) Option { return func(c *Client) { c.http = h } }

// WithHosts overrides the gateways per environment.
func WithHosts(production, sandbox string) Option {
	return func(c *Client) { c.hosts = map[string]string{"production": production, "sandbox": sandbox} }
}

// New parses the .p8 key (PEM or DER PKCS#8, P-256) for the given key id,
// team id and app bundle id.
func New(keyP8 []byte, keyID, teamID, bundleID string, opts ...Option) (*Client, error) {
	if keyID == "" || teamID == "" || bundleID == "" {
		return nil, errors.New("apns: key id, team id and bundle id are required")
	}
	key, err := parseKey(keyP8)
	if err != nil {
		return nil, err
	}
	c := &Client{key: key, keyID: keyID, teamID: teamID, topic: bundleID,
		http:  &http.Client{Timeout: 15 * time.Second, Transport: &http.Transport{ForceAttemptHTTP2: true, MaxIdleConns: 4, IdleConnTimeout: 5 * time.Minute}},
		hosts: map[string]string{"production": ProductionHost, "sandbox": SandboxHost}, now: time.Now}
	for _, o := range opts {
		o(c)
	}
	return c, nil
}

func parseKey(p8 []byte) (*ecdsa.PrivateKey, error) {
	der := p8
	if block, _ := pem.Decode(p8); block != nil {
		der = block.Bytes
	}
	parsed, err := x509.ParsePKCS8PrivateKey(der)
	if err != nil {
		return nil, fmt.Errorf("apns: key is not PKCS#8: %w", err)
	}
	key, ok := parsed.(*ecdsa.PrivateKey)
	if !ok || key.Curve != elliptic.P256() {
		return nil, errors.New("apns: key must be an ECDSA P-256 key (.p8 from the developer portal)")
	}
	return key, nil
}

// Push implements notify.Pusher.
func (c *Client) Push(ctx context.Context, target notify.Target, msg notify.Message) (string, error) {
	host, ok := c.hosts[target.Env]
	if !ok {
		return "", &notify.PushError{Status: 0, Reason: "unknown push_env " + strconv.Quote(target.Env), Invalid: true}
	}
	payload, err := Payload(msg)
	if err != nil {
		return "", &notify.PushError{Reason: err.Error()}
	}
	id, err := c.send(ctx, host, target.Token, msg, payload, false)
	var pe *notify.PushError
	if errors.As(err, &pe) && pe.Status == http.StatusForbidden && strings.HasSuffix(pe.Reason, "ProviderToken") {
		// ExpiredProviderToken / InvalidProviderToken: mint a fresh JWT once.
		id, err = c.send(ctx, host, target.Token, msg, payload, true)
	}
	return id, err
}

func (c *Client) send(ctx context.Context, host, token string, msg notify.Message, payload []byte, freshJWT bool) (string, error) {
	jwt, err := c.providerToken(freshJWT)
	if err != nil {
		return "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, host+"/3/device/"+token, bytes.NewReader(payload))
	if err != nil {
		return "", err
	}
	req.Header.Set("authorization", "bearer "+jwt)
	req.Header.Set("apns-topic", c.topic)
	req.Header.Set("apns-push-type", "alert")
	req.Header.Set("apns-priority", "10")
	req.Header.Set("apns-collapse-id", notify.CollapseID(msg.CollapseID))
	if !msg.Expires.IsZero() {
		req.Header.Set("apns-expiration", strconv.FormatInt(msg.Expires.Unix(), 10))
	}
	req.Header.Set("content-type", "application/json")
	resp, err := c.http.Do(req)
	if err != nil {
		return "", fmt.Errorf("apns: %w", err) // network: the dispatcher retries
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	if resp.StatusCode == http.StatusOK {
		return resp.Header.Get("apns-id"), nil
	}
	var answer struct {
		Reason string `json:"reason"`
	}
	_ = json.Unmarshal(body, &answer)
	if answer.Reason == "" {
		answer.Reason = http.StatusText(resp.StatusCode)
	}
	return "", classify(resp.StatusCode, answer.Reason)
}

// classify maps Apple's status/reason pairs to what the dispatcher does.
func classify(status int, reason string) *notify.PushError {
	e := &notify.PushError{Status: status, Reason: reason}
	switch reason {
	case "BadDeviceToken", "DeviceTokenNotForTopic", "Unregistered", "ExpiredToken":
		e.Invalid = true
	case "TooManyRequests", "TooManyProviderTokenUpdates", "InternalServerError", "ServiceUnavailable", "Shutdown",
		"ExpiredProviderToken", "InvalidProviderToken":
		e.Retry = true
	default:
		e.Retry = status >= 500 || status == http.StatusTooManyRequests
	}
	return e
}

// Payload builds the APNs JSON: alert + sound under "aps", the deep-link
// data at the top level. An oversized payload is refused rather than
// truncated silently.
func Payload(msg notify.Message) ([]byte, error) {
	root := map[string]any{
		"aps": map[string]any{
			"alert":     map[string]string{"title": msg.Title, "body": msg.Body},
			"sound":     "default",
			"thread-id": string(msg.Kind),
		},
		"notification_id": msg.ID,
		"kind":            string(msg.Kind),
	}
	for k, v := range msg.Data {
		if k == "aps" {
			continue
		}
		root[k] = v
	}
	b, err := json.Marshal(root)
	if err != nil {
		return nil, err
	}
	if len(b) > maxPayload {
		return nil, fmt.Errorf("apns: payload %d bytes exceeds %d", len(b), maxPayload)
	}
	return b, nil
}

// providerToken returns a cached ES256 JWT, minting a new one when it is
// older than tokenLifetime or when fresh is set.
func (c *Client) providerToken(fresh bool) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.now()
	if !fresh && c.jwt != "" && now.Sub(c.issued) < tokenLifetime {
		return c.jwt, nil
	}
	header, _ := json.Marshal(map[string]string{"alg": "ES256", "kid": c.keyID})
	claims, _ := json.Marshal(map[string]any{"iss": c.teamID, "iat": now.Unix()})
	signingInput := b64(header) + "." + b64(claims)
	digest := sha256.Sum256([]byte(signingInput))
	r, s, err := ecdsa.Sign(rand.Reader, c.key, digest[:])
	if err != nil {
		return "", fmt.Errorf("apns: sign provider token: %w", err)
	}
	// JWS ES256 signature: r and s as fixed 32-byte big-endian values.
	sig := make([]byte, 64)
	r.FillBytes(sig[:32])
	s.FillBytes(sig[32:])
	c.jwt = signingInput + "." + b64(sig)
	c.issued = now
	return c.jwt, nil
}

func b64(b []byte) string { return base64.RawURLEncoding.EncodeToString(b) }

// VerifyProviderToken checks a JWT this package minted against the public
// key; used by tests (and handy for debugging a real token).
func VerifyProviderToken(token string, pub *ecdsa.PublicKey) (teamID, keyID string, issuedAt time.Time, err error) {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return "", "", time.Time{}, errors.New("not a JWT")
	}
	sig, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil || len(sig) != 64 {
		return "", "", time.Time{}, errors.New("bad signature encoding")
	}
	digest := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if !ecdsa.Verify(pub, digest[:], bigInt(sig[:32]), bigInt(sig[32:])) {
		return "", "", time.Time{}, errors.New("signature does not verify")
	}
	var header struct {
		Alg string `json:"alg"`
		Kid string `json:"kid"`
	}
	var claims struct {
		Iss string `json:"iss"`
		Iat int64  `json:"iat"`
	}
	hb, _ := base64.RawURLEncoding.DecodeString(parts[0])
	cb, _ := base64.RawURLEncoding.DecodeString(parts[1])
	if json.Unmarshal(hb, &header) != nil || json.Unmarshal(cb, &claims) != nil || header.Alg != "ES256" {
		return "", "", time.Time{}, errors.New("bad header or claims")
	}
	return claims.Iss, header.Kid, time.Unix(claims.Iat, 0), nil
}

func bigInt(b []byte) *big.Int { return new(big.Int).SetBytes(b) }
