package auth

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// StateSigner makes and checks the OAuth `state` parameter without storing
// anything: base64url(platform|nonce|expiry) "." base64url(HMAC-SHA256).
// The intra hands the state back untouched on the callback, where it proves
// the login was started by this server, for this platform, recently. A
// captured state could be replayed inside its lifetime, but the code that
// comes with it is single-use on the intra's side, so the replay yields
// nothing (architecture.md §5.1).
type StateSigner struct {
	key []byte
	ttl time.Duration
	now func() time.Time
}

// DefaultStateTTL bounds how long a login page may sit open.
const DefaultStateTTL = 10 * time.Minute

var (
	ErrInvalidState = errors.New("auth: invalid or expired state")

	// Platforms a login may be started for (api/openapi.yaml: Platform).
	Platforms = []string{"ios", "android"}
)

// NewStateSigner returns a signer for a 32-byte key.
func NewStateSigner(key []byte, ttl time.Duration) (*StateSigner, error) {
	if len(key) < 32 {
		return nil, fmt.Errorf("auth: state key must be at least 32 bytes, got %d", len(key))
	}
	if ttl <= 0 {
		ttl = DefaultStateTTL
	}
	return &StateSigner{key: append([]byte(nil), key...), ttl: ttl, now: time.Now}, nil
}

// Sign returns a fresh state for platform.
func (s *StateSigner) Sign(platform string) (string, error) {
	if !validPlatform(platform) {
		return "", fmt.Errorf("auth: unknown platform %q", platform)
	}
	nonce := make([]byte, 16)
	if _, err := rand.Read(nonce); err != nil {
		return "", err
	}
	payload := platform + "|" + base64.RawURLEncoding.EncodeToString(nonce) + "|" +
		strconv.FormatInt(s.now().Add(s.ttl).Unix(), 10)
	return base64.RawURLEncoding.EncodeToString([]byte(payload)) + "." +
		base64.RawURLEncoding.EncodeToString(s.mac(payload)), nil
}

// Verify checks the signature and expiry and returns the platform.
func (s *StateSigner) Verify(state string) (platform string, err error) {
	dot := strings.IndexByte(state, '.')
	if dot <= 0 || len(state) > 512 {
		return "", ErrInvalidState
	}
	payload, err := base64.RawURLEncoding.DecodeString(state[:dot])
	if err != nil {
		return "", ErrInvalidState
	}
	mac, err := base64.RawURLEncoding.DecodeString(state[dot+1:])
	if err != nil {
		return "", ErrInvalidState
	}
	if subtle.ConstantTimeCompare(mac, s.mac(string(payload))) != 1 {
		return "", ErrInvalidState
	}
	parts := strings.Split(string(payload), "|")
	if len(parts) != 3 || !validPlatform(parts[0]) {
		return "", ErrInvalidState
	}
	exp, err := strconv.ParseInt(parts[2], 10, 64)
	if err != nil || s.now().Unix() > exp {
		return "", ErrInvalidState
	}
	return parts[0], nil
}

func (s *StateSigner) mac(payload string) []byte {
	h := hmac.New(sha256.New, s.key)
	h.Write([]byte(payload))
	return h.Sum(nil)
}

func validPlatform(p string) bool {
	for _, v := range Platforms {
		if p == v {
			return true
		}
	}
	return false
}
