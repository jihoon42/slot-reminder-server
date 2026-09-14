package auth

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
)

// TokenCipher encrypts the intra tokens at rest: AES-256-GCM, a random
// 12-byte nonce in front of the ciphertext, and the owning user id as
// additional data so a ciphertext moved to another user's row will not
// decrypt. Keys are versioned (TOKEN_ENC_KEYS); the highest version
// encrypts, any configured version decrypts (architecture.md §8).
type TokenCipher struct {
	aeads   map[uint8]cipher.AEAD
	current uint8
}

var ErrUnknownKeyVersion = errors.New("auth: unknown token key version")

// NewTokenCipher builds a cipher from version → 32-byte key.
func NewTokenCipher(keys map[uint8][]byte) (*TokenCipher, error) {
	if len(keys) == 0 {
		return nil, errors.New("auth: no token encryption keys")
	}
	c := &TokenCipher{aeads: map[uint8]cipher.AEAD{}}
	for v, k := range keys {
		if v == 0 {
			return nil, errors.New("auth: token key version 0 is reserved")
		}
		if len(k) != 32 {
			return nil, fmt.Errorf("auth: token key %d must be 32 bytes, got %d", v, len(k))
		}
		block, err := aes.NewCipher(k)
		if err != nil {
			return nil, err
		}
		aead, err := cipher.NewGCM(block)
		if err != nil {
			return nil, err
		}
		c.aeads[v] = aead
		if v > c.current {
			c.current = v
		}
	}
	return c, nil
}

// CurrentVersion is the key version Encrypt uses.
func (c *TokenCipher) CurrentVersion() uint8 { return c.current }

// Encrypt seals plaintext for userID with the current key.
func (c *TokenCipher) Encrypt(userID int64, plaintext string) (ciphertext []byte, version uint8, err error) {
	aead := c.aeads[c.current]
	nonce := make([]byte, aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return nil, 0, err
	}
	out := aead.Seal(nonce, nonce, []byte(plaintext), aad(userID))
	return out, c.current, nil
}

// Decrypt opens a ciphertext produced by Encrypt with the given key version.
func (c *TokenCipher) Decrypt(userID int64, version uint8, ciphertext []byte) (string, error) {
	aead, ok := c.aeads[version]
	if !ok {
		return "", ErrUnknownKeyVersion
	}
	n := aead.NonceSize()
	if len(ciphertext) < n+aead.Overhead() {
		return "", errors.New("auth: ciphertext too short")
	}
	plain, err := aead.Open(nil, ciphertext[:n], ciphertext[n:], aad(userID))
	if err != nil {
		return "", fmt.Errorf("auth: decrypt token: %w", err)
	}
	return string(plain), nil
}

func aad(userID int64) []byte {
	var b [8]byte
	binary.BigEndian.PutUint64(b[:], uint64(userID))
	return b[:]
}

// NewSecret returns 32 random bytes as URL-safe base64 (43 characters):
// session tokens and one-time login codes.
func NewSecret() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

// HashSecret is what the database stores instead of a session token, login
// code or feed token: its SHA-256.
func HashSecret(secret string) []byte {
	sum := sha256.Sum256([]byte(secret))
	return sum[:]
}
