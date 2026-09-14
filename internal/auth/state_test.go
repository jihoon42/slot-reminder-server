package auth

import (
	"bytes"
	"errors"
	"strings"
	"testing"
	"time"
)

func testSigner(t *testing.T) (*StateSigner, *time.Time) {
	t.Helper()
	s, err := NewStateSigner(bytes.Repeat([]byte{7}, 32), 10*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 9, 14, 12, 0, 0, 0, time.UTC)
	s.now = func() time.Time { return now }
	return s, &now
}

func TestStateRoundTrip(t *testing.T) {
	s, now := testSigner(t)
	for _, platform := range Platforms {
		st, err := s.Sign(platform)
		if err != nil {
			t.Fatal(err)
		}
		if strings.ContainsAny(st, "+/=") {
			t.Errorf("state must be URL-safe: %q", st)
		}
		got, err := s.Verify(st)
		if err != nil || got != platform {
			t.Errorf("verify: %q %v", got, err)
		}
		// Two states for the same platform differ (nonce).
		st2, _ := s.Sign(platform)
		if st2 == st {
			t.Error("states must be unique")
		}
	}
	st, _ := s.Sign("ios")
	*now = now.Add(10*time.Minute + time.Second)
	if _, err := s.Verify(st); !errors.Is(err, ErrInvalidState) {
		t.Errorf("expired state accepted: %v", err)
	}
}

func TestStateRejectsTampering(t *testing.T) {
	s, _ := testSigner(t)
	st, _ := s.Sign("android")
	dot := strings.IndexByte(st, '.')
	other, _ := NewStateSigner(bytes.Repeat([]byte{8}, 32), time.Minute)
	otherState, _ := other.Sign("android")
	cases := map[string]string{
		"empty":           "",
		"no dot":          strings.ReplaceAll(st, ".", "_"),
		"bad mac":         st[:dot+1] + "AAAA",
		"swapped payload": otherState[:strings.IndexByte(otherState, '.')] + st[dot:],
		"other key":       otherState,
		"not base64":      "%%%." + st[dot+1:],
		"unknown platform": func() string {
			s2, _ := testSigner(t)
			s2.now = s.now
			x, _ := s2.Sign("ios")
			return strings.Replace(x, x[:2], "zz", 1)
		}(),
		"too long": st + strings.Repeat("a", 600),
	}
	for name, bad := range cases {
		if _, err := s.Verify(bad); !errors.Is(err, ErrInvalidState) {
			t.Errorf("%s: accepted (%v)", name, err)
		}
	}
	if _, err := s.Sign("web"); err == nil {
		t.Error("web is not a login platform")
	}
	if _, err := NewStateSigner([]byte("short"), time.Minute); err == nil {
		t.Error("short key accepted")
	}
}
