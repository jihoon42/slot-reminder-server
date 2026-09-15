package apns

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jihoon42/slot-reminder-server/internal/notify"
)

// fakeAPNs behaves like Apple's gateway for a few scripted device tokens
// and checks every request the way Apple would.
type fakeAPNs struct {
	t         *testing.T
	pub       *ecdsa.PublicKey
	mu        sync.Mutex
	requests  []*http.Request
	payloads  [][]byte
	jwts      []string
	expireOne bool // answer the next request with ExpiredProviderToken
}

func (f *fakeAPNs) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	body, _ := io.ReadAll(r.Body)
	f.requests = append(f.requests, r)
	f.payloads = append(f.payloads, body)
	if r.ProtoMajor != 2 {
		f.t.Errorf("APNs requires HTTP/2, got %s", r.Proto)
	}
	if r.Method != http.MethodPost || !strings.HasPrefix(r.URL.Path, "/3/device/") {
		http.Error(w, `{"reason":"BadPath"}`, 404)
		return
	}
	auth := r.Header.Get("authorization")
	if !strings.HasPrefix(auth, "bearer ") {
		http.Error(w, `{"reason":"MissingProviderToken"}`, 403)
		return
	}
	jwt := strings.TrimPrefix(auth, "bearer ")
	f.jwts = append(f.jwts, jwt)
	if team, kid, _, err := VerifyProviderToken(jwt, f.pub); err != nil || team != "TEAM123456" || kid != "KEY1234567" {
		f.t.Errorf("provider token: %v (team %q kid %q)", err, team, kid)
		http.Error(w, `{"reason":"InvalidProviderToken"}`, 403)
		return
	}
	if f.expireOne {
		f.expireOne = false
		http.Error(w, `{"reason":"ExpiredProviderToken"}`, 403)
		return
	}
	if r.Header.Get("apns-topic") != "com.example.slotreminder" || r.Header.Get("apns-push-type") != "alert" {
		http.Error(w, `{"reason":"BadTopic"}`, 400)
		return
	}
	w.Header().Set("apns-id", "0F3C4B6E-0000-0000-0000-000000000001")
	switch strings.TrimPrefix(r.URL.Path, "/3/device/") {
	case "good":
		w.WriteHeader(200)
	case "dead":
		w.WriteHeader(410)
		_, _ = w.Write([]byte(`{"reason":"Unregistered","timestamp":1758000000000}`))
	case "wrongapp":
		w.WriteHeader(400)
		_, _ = w.Write([]byte(`{"reason":"DeviceTokenNotForTopic"}`))
	case "busy":
		w.WriteHeader(503)
		_, _ = w.Write([]byte(`{"reason":"ServiceUnavailable"}`))
	default:
		w.WriteHeader(400)
		_, _ = w.Write([]byte(`{"reason":"BadDeviceToken"}`))
	}
}

func newTestClient(t *testing.T) (*Client, *fakeAPNs) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	p8 := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})
	fake := &fakeAPNs{t: t, pub: &key.PublicKey}
	srv := httptest.NewUnstartedServer(fake)
	srv.EnableHTTP2 = true
	srv.StartTLS()
	t.Cleanup(srv.Close)
	c, err := New(p8, "KEY1234567", "TEAM123456", "com.example.slotreminder", WithHTTPClient(srv.Client()), WithHosts(srv.URL, srv.URL))
	if err != nil {
		t.Fatal(err)
	}
	return c, fake
}

func message() notify.Message {
	return notify.Message{ID: 42, Kind: notify.KindEvalReminder, Title: "15분 뒤 평가", Body: "오늘 14:00 · cub3d",
		CollapseID: "eval_reminder:u1:e9:t1758000000:l15", Expires: time.Unix(1758003600, 0),
		Data: map[string]any{"evaluation_id": int64(9)}}
}

func TestPushSuccessSendsWhatAppleExpects(t *testing.T) {
	c, fake := newTestClient(t)
	id, err := c.Push(context.Background(), notify.Target{DeviceID: 1, Platform: "ios", Token: "good", Env: "production"}, message())
	if err != nil {
		t.Fatalf("push: %v", err)
	}
	if id != "0F3C4B6E-0000-0000-0000-000000000001" {
		t.Errorf("apns-id: %q", id)
	}
	req := fake.requests[0]
	if req.Header.Get("apns-collapse-id") != "eval_reminder:u1:e9:t1758000000:l15" || req.Header.Get("apns-expiration") != "1758003600" ||
		req.Header.Get("apns-priority") != "10" {
		t.Errorf("headers: %v", req.Header)
	}
	var payload struct {
		Aps struct {
			Alert    map[string]string `json:"alert"`
			Sound    string            `json:"sound"`
			ThreadID string            `json:"thread-id"`
		} `json:"aps"`
		NotificationID int64  `json:"notification_id"`
		Kind           string `json:"kind"`
		EvaluationID   int64  `json:"evaluation_id"`
	}
	if err := json.Unmarshal(fake.payloads[0], &payload); err != nil {
		t.Fatal(err)
	}
	if payload.Aps.Alert["title"] != "15분 뒤 평가" || payload.Aps.Sound != "default" || payload.Aps.ThreadID != "eval_reminder" ||
		payload.NotificationID != 42 || payload.Kind != "eval_reminder" || payload.EvaluationID != 9 {
		t.Errorf("payload: %s", fake.payloads[0])
	}
}

func TestPushClassifiesFailures(t *testing.T) {
	c, _ := newTestClient(t)
	cases := []struct {
		token   string
		invalid bool
		retry   bool
		reason  string
	}{
		{"dead", true, false, "Unregistered"},
		{"wrongapp", true, false, "DeviceTokenNotForTopic"},
		{"garbage", true, false, "BadDeviceToken"},
		{"busy", false, true, "ServiceUnavailable"},
	}
	for _, tc := range cases {
		_, err := c.Push(context.Background(), notify.Target{Token: tc.token, Env: "sandbox"}, message())
		var pe *notify.PushError
		if !errors.As(err, &pe) {
			t.Errorf("%s: err %v is not a PushError", tc.token, err)
			continue
		}
		if pe.Invalid != tc.invalid || pe.Retry != tc.retry || pe.Reason != tc.reason {
			t.Errorf("%s: got %+v", tc.token, pe)
		}
	}
	_, err := c.Push(context.Background(), notify.Target{Token: "good", Env: "staging"}, message())
	var pe *notify.PushError
	if !errors.As(err, &pe) || !pe.Invalid {
		t.Errorf("unknown env should invalidate the device: %v", err)
	}
}

func TestProviderTokenIsCachedAndRefreshedWhenAppleSaysSo(t *testing.T) {
	c, fake := newTestClient(t)
	now := time.Now()
	c.now = func() time.Time { return now }
	for i := 0; i < 3; i++ {
		if _, err := c.Push(context.Background(), notify.Target{Token: "good", Env: "production"}, message()); err != nil {
			t.Fatal(err)
		}
	}
	if fake.jwts[0] != fake.jwts[1] || fake.jwts[1] != fake.jwts[2] {
		t.Error("JWT was not reused within its lifetime")
	}
	// Apple rejects the token: one fresh token, one retry, success.
	fake.expireOne = true
	if _, err := c.Push(context.Background(), notify.Target{Token: "good", Env: "production"}, message()); err != nil {
		t.Fatalf("after ExpiredProviderToken: %v", err)
	}
	if len(fake.jwts) != 5 || fake.jwts[4] == fake.jwts[3] {
		t.Errorf("expected a re-minted token on retry: %d requests", len(fake.jwts))
	}
	// Time passes: the next push mints a new one on its own.
	now = now.Add(tokenLifetime + time.Minute)
	if _, err := c.Push(context.Background(), notify.Target{Token: "good", Env: "production"}, message()); err != nil {
		t.Fatal(err)
	}
	if fake.jwts[5] == fake.jwts[4] {
		t.Error("JWT not refreshed after its lifetime")
	}
}

func TestPayloadSizeLimit(t *testing.T) {
	m := message()
	m.Body = strings.Repeat("x", 5000)
	if _, err := Payload(m); err == nil {
		t.Error("oversized payload accepted")
	}
	m.Body = "ok"
	m.Data = map[string]any{"aps": "must not override", "evaluation_id": int64(1)}
	b, err := Payload(m)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), "must not override") {
		t.Error("data overrode aps")
	}
}

func TestNewRejectsBadKeys(t *testing.T) {
	if _, err := New([]byte("not a key"), "k", "t", "b"); err == nil {
		t.Error("garbage accepted")
	}
	key, _ := ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
	der, _ := x509.MarshalPKCS8PrivateKey(key)
	if _, err := New(der, "k", "t", "b"); err == nil {
		t.Error("P-384 accepted")
	}
	if _, err := New(der, "", "t", "b"); err == nil {
		t.Error("missing key id accepted")
	}
}
