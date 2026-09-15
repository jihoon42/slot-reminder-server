package fcm

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jihoon42/slot-reminder-server/internal/notify"
)

// fakeGoogle is the token endpoint and the FCM send endpoint in one.
type fakeGoogle struct {
	t        *testing.T
	pub      *rsa.PublicKey
	mu       sync.Mutex
	tokens   int
	sends    []map[string]any
	auths    []string
	expire   bool // answer the next send with 401 UNAUTHENTICATED
	tokenURI string
}

func (f *fakeGoogle) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	body, _ := io.ReadAll(r.Body)
	switch r.URL.Path {
	case "/token":
		form, err := url.ParseQuery(string(body))
		if err != nil || form.Get("grant_type") != "urn:ietf:params:oauth:grant-type:jwt-bearer" {
			http.Error(w, `{"error":"unsupported_grant_type"}`, 400)
			return
		}
		iss, aud, err := VerifyAssertion(form.Get("assertion"), f.pub)
		if err != nil || iss != "push@example.iam.gserviceaccount.com" || aud != f.tokenURI {
			f.t.Errorf("assertion: %v (iss %q aud %q)", err, iss, aud)
			http.Error(w, `{"error":"invalid_grant"}`, 400)
			return
		}
		f.tokens++
		fmt.Fprintf(w, `{"access_token":"ya29.token-%d","expires_in":3599,"token_type":"Bearer"}`, f.tokens)
	case "/v1/projects/slot-reminder-test/messages:send":
		f.auths = append(f.auths, r.Header.Get("Authorization"))
		if !strings.HasPrefix(r.Header.Get("Authorization"), "Bearer ya29.token-") {
			w.WriteHeader(401)
			_, _ = w.Write([]byte(`{"error":{"code":401,"status":"UNAUTHENTICATED","message":"missing"}}`))
			return
		}
		if f.expire {
			f.expire = false
			w.WriteHeader(401)
			_, _ = w.Write([]byte(`{"error":{"code":401,"status":"UNAUTHENTICATED","message":"expired"}}`))
			return
		}
		var msg map[string]any
		if err := json.Unmarshal(body, &msg); err != nil {
			http.Error(w, "bad json", 400)
			return
		}
		f.sends = append(f.sends, msg)
		token, _ := msg["message"].(map[string]any)["token"].(string)
		switch token {
		case "good":
			fmt.Fprint(w, `{"name":"projects/slot-reminder-test/messages/0:1758000000%2f42"}`)
		case "dead":
			w.WriteHeader(404)
			_, _ = w.Write([]byte(`{"error":{"code":404,"message":"Requested entity was not found.","status":"NOT_FOUND","details":[{"@type":"type.googleapis.com/google.firebase.fcm.v1.FcmError","errorCode":"UNREGISTERED"}]}}`))
		case "malformed":
			w.WriteHeader(400)
			_, _ = w.Write([]byte(`{"error":{"code":400,"message":"The registration token is not a valid FCM registration token","status":"INVALID_ARGUMENT","details":[{"@type":"type.googleapis.com/google.firebase.fcm.v1.FcmError","errorCode":"INVALID_ARGUMENT"}]}}`))
		case "otherproject":
			w.WriteHeader(403)
			_, _ = w.Write([]byte(`{"error":{"code":403,"message":"SenderId mismatch","status":"PERMISSION_DENIED","details":[{"@type":"type.googleapis.com/google.firebase.fcm.v1.FcmError","errorCode":"SENDER_ID_MISMATCH"}]}}`))
		case "busy":
			w.WriteHeader(503)
			_, _ = w.Write([]byte(`{"error":{"code":503,"message":"try later","status":"UNAVAILABLE"}}`))
		default:
			w.WriteHeader(400)
			_, _ = w.Write([]byte(`{"error":{"code":400,"message":"Invalid JSON payload","status":"INVALID_ARGUMENT"}}`))
		}
	default:
		http.NotFound(w, r)
	}
}

func newTestClient(t *testing.T) (*Client, *fakeGoogle) {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	der, _ := x509.MarshalPKCS8PrivateKey(key)
	pemKey := string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}))
	fake := &fakeGoogle{t: t, pub: &key.PublicKey}
	srv := httptest.NewServer(fake)
	t.Cleanup(srv.Close)
	fake.tokenURI = srv.URL + "/token"
	sa, _ := json.Marshal(map[string]string{
		"type": "service_account", "project_id": "slot-reminder-test",
		"client_email": "push@example.iam.gserviceaccount.com", "private_key": pemKey, "token_uri": fake.tokenURI,
	})
	c, err := New(sa, WithHTTPClient(srv.Client()), WithEndpoint(srv.URL))
	if err != nil {
		t.Fatal(err)
	}
	return c, fake
}

func message() notify.Message {
	return notify.Message{ID: 7, Kind: notify.KindEvalCreated, Title: "Evaluation booked", Body: "tomorrow 2:00 PM · cub3d",
		CollapseID: "eval_created:u1:e9", Expires: time.Now().Add(time.Hour), Data: map[string]any{"evaluation_id": int64(9), "note": "x"}}
}

func TestPushSuccess(t *testing.T) {
	c, fake := newTestClient(t)
	name, err := c.Push(context.Background(), notify.Target{Platform: "android", Token: "good"}, message())
	if err != nil {
		t.Fatalf("push: %v", err)
	}
	if !strings.HasPrefix(name, "projects/slot-reminder-test/messages/") {
		t.Errorf("name: %q", name)
	}
	m := fake.sends[0]["message"].(map[string]any)
	data := m["data"].(map[string]any)
	if data["notification_id"] != "7" || data["kind"] != "eval_created" || data["evaluation_id"] != "9" || data["note"] != "x" {
		t.Errorf("data must be strings: %v", data)
	}
	android := m["android"].(map[string]any)
	if android["priority"] != "high" || android["notification"].(map[string]any)["tag"] != "eval_created:u1:e9" || android["ttl"] == nil {
		t.Errorf("android block: %v", android)
	}
	if m["notification"].(map[string]any)["title"] != "Evaluation booked" {
		t.Errorf("notification block: %v", m["notification"])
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
		{"dead", true, false, "UNREGISTERED"},
		{"malformed", true, false, "INVALID_ARGUMENT"},
		{"otherproject", true, false, "SENDER_ID_MISMATCH"},
		{"busy", false, true, "UNAVAILABLE"},
		{"weird", false, false, "INVALID_ARGUMENT"}, // our payload's fault, not the token's
	}
	for _, tc := range cases {
		_, err := c.Push(context.Background(), notify.Target{Token: tc.token}, message())
		var pe *notify.PushError
		if !errors.As(err, &pe) {
			t.Errorf("%s: %v is not a PushError", tc.token, err)
			continue
		}
		if pe.Invalid != tc.invalid || pe.Retry != tc.retry || pe.Reason != tc.reason {
			t.Errorf("%s: got %+v", tc.token, pe)
		}
	}
}

func TestAccessTokenIsCachedAndRefreshed(t *testing.T) {
	c, fake := newTestClient(t)
	now := time.Now()
	c.now = func() time.Time { return now }
	for i := 0; i < 3; i++ {
		if _, err := c.Push(context.Background(), notify.Target{Token: "good"}, message()); err != nil {
			t.Fatal(err)
		}
	}
	if fake.tokens != 1 {
		t.Errorf("token exchanges: %d, want 1", fake.tokens)
	}
	fake.expire = true
	if _, err := c.Push(context.Background(), notify.Target{Token: "good"}, message()); err != nil {
		t.Fatalf("after UNAUTHENTICATED: %v", err)
	}
	if fake.tokens != 2 {
		t.Errorf("token exchanges after 401: %d, want 2", fake.tokens)
	}
	now = now.Add(time.Hour)
	if _, err := c.Push(context.Background(), notify.Target{Token: "good"}, message()); err != nil {
		t.Fatal(err)
	}
	if fake.tokens != 3 {
		t.Errorf("token exchanges after expiry: %d, want 3", fake.tokens)
	}
}

func TestNewRejectsBadFiles(t *testing.T) {
	if _, err := New([]byte(`{"type":"user"}`)); err == nil {
		t.Error("non service account accepted")
	}
	if _, err := New([]byte(`{"type":"service_account","project_id":"p","client_email":"e","private_key":"nope"}`)); err == nil {
		t.Error("bad key accepted")
	}
}
