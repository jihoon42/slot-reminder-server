package auth

import (
	"bytes"
	"errors"
	"strings"
	"testing"
)

func testKeys() map[uint8][]byte {
	return map[uint8][]byte{1: bytes.Repeat([]byte{1}, 32), 2: bytes.Repeat([]byte{2}, 32)}
}

func TestTokenCipherRoundTrip(t *testing.T) {
	c, err := NewTokenCipher(testKeys())
	if err != nil {
		t.Fatal(err)
	}
	if c.CurrentVersion() != 2 {
		t.Fatalf("current version %d", c.CurrentVersion())
	}
	ct, v, err := c.Encrypt(100001, "access-token-value")
	if err != nil || v != 2 {
		t.Fatalf("encrypt: v=%d %v", v, err)
	}
	if bytes.Contains(ct, []byte("access-token")) {
		t.Error("ciphertext contains plaintext")
	}
	pt, err := c.Decrypt(100001, 2, ct)
	if err != nil || pt != "access-token-value" {
		t.Fatalf("decrypt: %q %v", pt, err)
	}
	// Same plaintext encrypts differently every time (random nonce).
	ct2, _, _ := c.Encrypt(100001, "access-token-value")
	if bytes.Equal(ct, ct2) {
		t.Error("nonce reuse")
	}
}

func TestTokenCipherRejects(t *testing.T) {
	c, _ := NewTokenCipher(testKeys())
	ct, _, _ := c.Encrypt(100001, "secret")
	if _, err := c.Decrypt(100002, 2, ct); err == nil {
		t.Error("ciphertext bound to another user decrypted")
	}
	if _, err := c.Decrypt(100001, 1, ct); err == nil {
		t.Error("wrong key version decrypted")
	}
	if _, err := c.Decrypt(100001, 9, ct); !errors.Is(err, ErrUnknownKeyVersion) {
		t.Errorf("unknown version: %v", err)
	}
	flipped := append([]byte(nil), ct...)
	flipped[len(flipped)-1] ^= 1
	if _, err := c.Decrypt(100001, 2, flipped); err == nil {
		t.Error("tampered ciphertext decrypted")
	}
	if _, err := c.Decrypt(100001, 2, ct[:5]); err == nil {
		t.Error("truncated ciphertext decrypted")
	}
	// Old key versions keep decrypting after a rotation.
	old, _ := NewTokenCipher(map[uint8][]byte{1: testKeys()[1]})
	ct1, v1, _ := old.Encrypt(100001, "before rotation")
	if pt, err := c.Decrypt(100001, v1, ct1); err != nil || pt != "before rotation" {
		t.Errorf("rotation: %q %v", pt, err)
	}
	for name, keys := range map[string]map[uint8][]byte{
		"none":      {},
		"short":     {1: []byte("short")},
		"version 0": {0: bytes.Repeat([]byte{1}, 32)},
	} {
		if _, err := NewTokenCipher(keys); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestSecrets(t *testing.T) {
	a, err := NewSecret()
	if err != nil {
		t.Fatal(err)
	}
	b, _ := NewSecret()
	if len(a) != 43 || a == b || strings.ContainsAny(a, "+/=") {
		t.Errorf("secret %q / %q", a, b)
	}
	if h := HashSecret(a); len(h) != 32 || bytes.Equal(h, HashSecret(b)) {
		t.Error("hash")
	}
}
