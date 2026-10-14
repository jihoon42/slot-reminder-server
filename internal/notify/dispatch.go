package notify

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/jihoon42/slot-reminder-server/internal/dbgen"
)

// DispatchOptions tune the loop; zero values take the defaults.
type DispatchOptions struct {
	Tick        time.Duration // how often the outbox is polled
	Batch       int           // due rows per pass
	MaxAttempts int           // after this many failed passes a row is 'failed'
	RetryBase   time.Duration // retry n waits n × RetryBase
	Logger      *slog.Logger
}

const (
	DefaultTick        = 15 * time.Second
	DefaultBatch       = 50
	DefaultMaxAttempts = 5
	DefaultRetryBase   = time.Minute
)

// Dispatcher drains the notifications outbox: each due row is rendered
// again from the database as of now (refresh.go) — or cancelled when its
// subject is gone — then goes to every push target of its user, and the
// outcome is recorded per device. There is
// exactly one dispatcher process (no lease column; architecture.md §3):
// a push in flight when the process dies is simply retried, so delivery is
// at-least-once and the collapse id hides duplicates on the phone.
type Dispatcher struct {
	q       *dbgen.Queries
	pushers map[string]Pusher // platform → adapter; missing = not configured
	o       DispatchOptions
	log     *slog.Logger
	now     func() time.Time
	zones   *zoneCache
}

// NewDispatcher wires the loop. A nil adapter means that platform's devices
// are skipped (the row still completes, so the in-app history is right).
func NewDispatcher(db dbgen.DBTX, apns, fcm Pusher, o DispatchOptions) *Dispatcher {
	if o.Tick <= 0 {
		o.Tick = DefaultTick
	}
	if o.Batch <= 0 {
		o.Batch = DefaultBatch
	}
	if o.MaxAttempts <= 0 {
		o.MaxAttempts = DefaultMaxAttempts
	}
	if o.RetryBase <= 0 {
		o.RetryBase = DefaultRetryBase
	}
	if o.Logger == nil {
		o.Logger = slog.Default()
	}
	pushers := map[string]Pusher{}
	if apns != nil {
		pushers["ios"] = apns
	}
	if fcm != nil {
		pushers["android"] = fcm
	}
	return &Dispatcher{q: dbgen.New(db), pushers: pushers, o: o, log: o.Logger, now: time.Now, zones: newZoneCache(o.Logger)}
}

// Run polls until ctx is cancelled. A full batch is followed by another
// pass immediately, so a backlog drains at the providers' pace.
func (d *Dispatcher) Run(ctx context.Context) error {
	d.log.Info("notification dispatcher started", "tick", d.o.Tick, "batch", d.o.Batch,
		"apns", d.pushers["ios"] != nil, "fcm", d.pushers["android"] != nil)
	timer := time.NewTimer(0)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			d.log.Info("notification dispatcher stopped")
			return nil
		case <-timer.C:
		}
		n, err := d.Once(ctx)
		if err != nil && ctx.Err() == nil {
			d.log.Error("dispatch: pass failed", "err", err)
		}
		if n >= d.o.Batch && ctx.Err() == nil {
			timer.Reset(0)
		} else {
			timer.Reset(d.o.Tick)
		}
	}
}

// Once handles every due row (up to Batch) and returns how many it took.
func (d *Dispatcher) Once(ctx context.Context) (int, error) {
	rows, err := d.q.ListDueNotifications(ctx, int32(d.o.Batch))
	if err != nil {
		return 0, fmt.Errorf("list due: %w", err)
	}
	for _, row := range rows {
		if ctx.Err() != nil {
			return 0, ctx.Err()
		}
		d.dispatch(ctx, row)
	}
	return len(rows), nil
}

// outcome of one row across its devices.
type outcome struct {
	sent, failed, invalid int
	lastErr               string
}

func (d *Dispatcher) dispatch(ctx context.Context, row dbgen.ListDueNotificationsRow) {
	rf, err := d.refresh(ctx, row)
	if err != nil {
		d.log.Error("dispatch: refresh", "notification_id", row.ID, "kind", row.Kind, "err", err)
		d.fail(ctx, row, "refresh: "+err.Error(), d.o.MaxAttempts)
		return
	}
	if rf.cancel != "" {
		if _, err := d.q.CancelNotifications(ctx, []int64{row.ID}); err != nil {
			d.log.Error("dispatch: cancel", "notification_id", row.ID, "err", err)
			return
		}
		d.log.Info("notify.cancelled", "notification_id", row.ID, "kind", row.Kind, "user_id", row.UserID, "reason", rf.cancel)
		return
	}
	if rf.text.Title != row.Title || rf.text.Body != row.Body {
		// The row keeps the words that went out: the in-app history shows them.
		if err := d.q.UpdateNotificationText(ctx, dbgen.UpdateNotificationTextParams{ID: row.ID, Title: rf.text.Title, Body: rf.text.Body}); err != nil {
			d.log.Error("dispatch: update text", "notification_id", row.ID, "err", err)
			d.fail(ctx, row, "update text: "+err.Error(), d.o.MaxAttempts)
			return
		}
		row.Title, row.Body = rf.text.Title, rf.text.Body
	}
	targets, err := d.q.ListPushTargets(ctx, row.UserID)
	if err != nil {
		d.log.Error("dispatch: list targets", "notification_id", row.ID, "err", err)
		return
	}
	msg := d.message(row)
	var o outcome
	for _, t := range targets {
		pusher := d.pushers[t.Platform]
		if pusher == nil || t.PushToken == nil {
			continue // provider not configured (or no token): not this row's problem
		}
		target := Target{DeviceID: t.ID, Platform: t.Platform, Token: *t.PushToken}
		if t.PushEnv != nil {
			target.Env = *t.PushEnv
		}
		provider := "apns"
		if t.Platform == "android" {
			provider = "fcm"
		}
		id, err := pusher.Push(ctx, target, msg)
		if err == nil {
			o.sent++
			d.record(ctx, row.ID, t.ID, provider, "sent", &id, nil)
			continue
		}
		o.failed++
		o.lastErr = err.Error()
		errText := truncate(err.Error(), 500)
		d.record(ctx, row.ID, t.ID, provider, "failed", nil, &errText)
		var pe *PushError
		if errors.As(err, &pe) && pe.Invalid {
			o.invalid++
			if ierr := d.q.InvalidateDeviceToken(ctx, t.ID); ierr != nil {
				d.log.Error("dispatch: invalidate device", "device_id", t.ID, "err", ierr)
			} else {
				d.log.Info("dispatch: device token invalidated", "device_id", t.ID, "reason", pe.Reason)
			}
		}
	}

	switch {
	case o.failed == 0, o.invalid == o.failed && o.sent > 0:
		// Every live device got it — or there was nowhere to push to; the
		// row is still done and shows up in the in-app history.
		if err := d.q.MarkNotificationSent(ctx, row.ID); err != nil {
			d.log.Error("dispatch: mark sent", "notification_id", row.ID, "err", err)
		}
	case o.invalid == o.failed:
		// Only dead tokens, nothing delivered: retrying cannot help, so
		// finish the row now instead of spending the remaining attempts.
		d.fail(ctx, row, o.lastErr, int(row.Attempts)+1)
	default:
		d.fail(ctx, row, o.lastErr, d.o.MaxAttempts)
	}
	d.log.Info("notify.sent", "notification_id", row.ID, "kind", row.Kind, "user_id", row.UserID,
		"devices", len(targets), "ok", o.sent, "failed", o.failed, "attempt", row.Attempts+1)
}

func (d *Dispatcher) fail(ctx context.Context, row dbgen.ListDueNotificationsRow, errText string, maxAttempts int) {
	retryIn := time.Duration(row.Attempts+1) * d.o.RetryBase
	if err := d.q.MarkNotificationFailed(ctx, dbgen.MarkNotificationFailedParams{
		ID: row.ID, Error: truncate(errText, 500), MaxAttempts: int32(maxAttempts), RetryInSeconds: int32(retryIn / time.Second),
	}); err != nil {
		d.log.Error("dispatch: mark failed", "notification_id", row.ID, "err", err)
	}
}

func (d *Dispatcher) record(ctx context.Context, notificationID, deviceID int64, provider, status string, providerID, errText *string) {
	if err := d.q.RecordDelivery(ctx, dbgen.RecordDeliveryParams{NotificationID: notificationID, DeviceID: deviceID,
		Provider: provider, Status: status, ProviderMessageID: providerID, Error: errText}); err != nil {
		d.log.Error("dispatch: record delivery", "notification_id", notificationID, "device_id", deviceID, "err", err)
	}
}

// message turns an outbox row into what the adapters send. Reminders stop
// being useful soon after their moment; other kinds may wait for the phone
// to come back for a day.
func (d *Dispatcher) message(row dbgen.ListDueNotificationsRow) Message {
	msg := Message{ID: row.ID, Kind: Kind(row.Kind), Title: row.Title, Body: row.Body, CollapseID: row.DedupeKey}
	switch msg.Kind {
	case KindEvalReminder, KindSlotReminder, KindExamReminder:
		msg.Expires = d.now().Add(time.Hour)
	default:
		msg.Expires = d.now().Add(24 * time.Hour)
	}
	if len(row.Data) > 0 {
		var data map[string]any
		if err := json.Unmarshal(row.Data, &data); err == nil {
			msg.Data = data
		}
	}
	return msg
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return strings.ToValidUTF8(s[:n], "")
}
