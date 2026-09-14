package intra

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"
)

// fakeClock drives a Limiter deterministically: sleep advances the clock
// instead of waiting.
type fakeClock struct {
	now    time.Time
	sleeps []time.Duration
}

func newTestLimiter() (*Limiter, *fakeClock) {
	c := &fakeClock{now: time.Date(2026, 9, 14, 12, 0, 0, 0, time.UTC)}
	l := NewLimiter()
	l.now = func() time.Time { return c.now }
	l.sleep = func(ctx context.Context, d time.Duration) error {
		c.sleeps = append(c.sleeps, d)
		c.now = c.now.Add(d)
		return nil
	}
	return l, c
}

func hdr(kv ...string) http.Header {
	h := http.Header{}
	for i := 0; i+1 < len(kv); i += 2 {
		h.Set(kv[i], kv[i+1])
	}
	return h
}

func TestLimiterSecondlyWindow(t *testing.T) {
	l, c := newTestLimiter()
	ctx := context.Background()
	for i := 0; i < 2; i++ {
		if err := l.Acquire(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if len(c.sleeps) != 0 {
		t.Fatalf("first two calls should not sleep: %v", c.sleeps)
	}
	// Third call inside the same second waits for the window to move.
	if err := l.Acquire(ctx); err != nil {
		t.Fatal(err)
	}
	if len(c.sleeps) != 1 || c.sleeps[0] != time.Second {
		t.Fatalf("third call should sleep 1s, slept %v", c.sleeps)
	}
	// Fourth call shares the new window; the fifth waits again.
	if err := l.Acquire(ctx); err != nil {
		t.Fatal(err)
	}
	if len(c.sleeps) != 1 {
		t.Fatalf("fourth call should not sleep: %v", c.sleeps)
	}
	if err := l.Acquire(ctx); err != nil {
		t.Fatal(err)
	}
	if len(c.sleeps) != 2 || c.sleeps[1] != time.Second {
		t.Fatalf("fifth call should sleep 1s: %v", c.sleeps)
	}
	if got := l.Budget(); got != DefaultPerHour-5 {
		t.Fatalf("budget after 5 calls: %d", got)
	}
}

func TestLimiterNoSleepWhenCallsAreSpread(t *testing.T) {
	l, c := newTestLimiter()
	ctx := context.Background()
	for i := 0; i < 10; i++ {
		if err := l.Acquire(ctx); err != nil {
			t.Fatal(err)
		}
		c.now = c.now.Add(600 * time.Millisecond)
	}
	if len(c.sleeps) != 0 {
		t.Fatalf("calls 600ms apart must never sleep: %v", c.sleeps)
	}
}

func TestLimiterHeaderOverridesBudget(t *testing.T) {
	l, _ := newTestLimiter()
	l.Observe(200, hdr("X-Hourly-Ratelimit-Remaining", "37"))
	if got := l.Budget(); got != 37 {
		t.Fatalf("budget should follow the header, got %d", got)
	}
	l.Observe(200, hdr()) // no header: unchanged
	if got := l.Budget(); got != 37 {
		t.Fatalf("budget changed without a header: %d", got)
	}
}

func TestLimiterExhaustedHourProbes(t *testing.T) {
	l, c := newTestLimiter()
	ctx := context.Background()
	l.Observe(200, hdr("X-Hourly-Ratelimit-Remaining", "0"))

	err := l.Acquire(ctx)
	var e *Error
	if !errors.As(err, &e) || e.Kind != KindRateLimited || !errors.Is(err, ErrRateLimited) {
		t.Fatalf("expected rate limited error during cooldown, got %v", err)
	}
	if e.RetryAfter != DefaultCooldown {
		t.Fatalf("RetryAfter = %v, want %v", e.RetryAfter, DefaultCooldown)
	}
	if _, active := l.Cooldown(); !active {
		t.Fatal("cooldown should be active")
	}

	// After the cooldown exactly one probe goes through, others are held.
	c.now = c.now.Add(DefaultCooldown)
	if err := l.Acquire(ctx); err != nil {
		t.Fatalf("probe should be allowed: %v", err)
	}
	if err := l.Acquire(ctx); !errors.Is(err, ErrRateLimited) {
		t.Fatalf("second caller should wait for the probe, got %v", err)
	}
	// The probe learns the hour rolled over: everyone may go again.
	l.Observe(200, hdr("X-Hourly-Ratelimit-Remaining", "1199"))
	if err := l.Acquire(ctx); err != nil {
		t.Fatalf("after a good probe calls should pass: %v", err)
	}
	if got := l.Budget(); got != 1198 {
		t.Fatalf("budget = %d, want 1198", got)
	}
}

func TestLimiter429(t *testing.T) {
	cases := []struct {
		name string
		h    http.Header
		want time.Duration
	}{
		{"retry-after seconds", hdr("Retry-After", "7"), 7 * time.Second},
		{"retry-after http date", hdr("Retry-After", "Mon, 14 Sep 2026 12:00:30 GMT"), 30 * time.Second},
		{"secondly limit hit, hour still open", hdr("X-Hourly-Ratelimit-Remaining", "900"), secondlyCooldown},
		{"no hint", hdr(), DefaultCooldown},
		{"absurd retry-after is clamped", hdr("Retry-After", "999999"), maxRetryAfterValue},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			l, c := newTestLimiter()
			l.Observe(429, tc.h)
			until, active := l.Cooldown()
			if !active {
				t.Fatal("429 must start a cooldown")
			}
			if got := until.Sub(c.now); got != tc.want {
				t.Fatalf("cooldown %v, want %v", got, tc.want)
			}
			err := l.Acquire(context.Background())
			var e *Error
			if !errors.As(err, &e) || e.RetryAfter != tc.want {
				t.Fatalf("Acquire should refuse with RetryAfter %v, got %v", tc.want, err)
			}
		})
	}
}

func TestLimiterSuccessEndsCooldown(t *testing.T) {
	l, _ := newTestLimiter()
	l.Observe(429, hdr())
	l.Observe(200, hdr("X-Hourly-Ratelimit-Remaining", "10"))
	if _, active := l.Cooldown(); active {
		t.Fatal("a successful call with budget left must end the cooldown")
	}
	if err := l.Acquire(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestLimiterAcquireHonoursContext(t *testing.T) {
	l, _ := newTestLimiter()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := l.Acquire(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context error, got %v", err)
	}
}

func TestRetryAfterParsing(t *testing.T) {
	now := time.Date(2026, 9, 14, 12, 0, 0, 0, time.UTC)
	if d, ok := retryAfter(hdr("Retry-After", "0"), now); !ok || d != time.Second {
		t.Errorf("zero seconds should clamp to 1s: %v %v", d, ok)
	}
	if _, ok := retryAfter(hdr("Retry-After", "soon"), now); ok {
		t.Error("garbage must not parse")
	}
	if d, ok := retryAfter(hdr("Retry-After", "Mon, 14 Sep 2026 11:00:00 GMT"), now); !ok || d != time.Second {
		t.Errorf("past date should clamp to 1s: %v %v", d, ok)
	}
}
