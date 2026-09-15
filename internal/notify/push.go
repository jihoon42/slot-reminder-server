package notify

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"time"
)

// Pusher delivers one message to one device through a push provider
// (internal/notify/apns, internal/notify/fcm).
type Pusher interface {
	// Push returns the provider's message id on success. A failure is a
	// *PushError when the provider answered, or a plain error (network,
	// context) which the dispatcher treats as retryable.
	Push(ctx context.Context, target Target, msg Message) (providerMessageID string, err error)
}

// Target is one device as ListPushTargets returns it.
type Target struct {
	DeviceID int64
	Platform string // "ios" | "android"
	Token    string
	Env      string // APNs gateway for iOS: "sandbox" | "production"; "" for Android
}

// Message is one notification ready to be pushed.
type Message struct {
	ID         int64 // notifications.id
	Kind       Kind
	Title      string
	Body       string
	CollapseID string    // dedupe key; the same message pushed twice shows once
	Expires    time.Time // the provider drops the message if undeliverable by then
	Data       map[string]any
}

// PushError is a provider's answer for a failed push.
type PushError struct {
	Status  int    // HTTP status the provider returned
	Reason  string // provider's reason code ("Unregistered", "UNREGISTERED", …)
	Invalid bool   // the token is dead for good: invalidate the device
	Retry   bool   // transient: the same push may succeed later
}

func (e *PushError) Error() string {
	return fmt.Sprintf("push: %d %s", e.Status, e.Reason)
}

// CollapseID fits a dedupe key into APNs' 64-byte limit for
// apns-collapse-id; short keys pass through unchanged.
func CollapseID(key string) string {
	if len(key) <= 64 {
		return key
	}
	sum := sha256.Sum256([]byte(key))
	return hex.EncodeToString(sum[:])
}
