package api

import (
	"net"
	"net/http"
	"sync"
	"time"
)

// ipLimiter is a token bucket per client address for the two endpoints
// that accept a guessable secret (POST /auth/exchange, POST /auth/demo):
// architecture.md §9 says 10 per minute per IP. Memory only, which is fine
// for one API process; buckets idle for ten minutes are dropped.
type ipLimiter struct {
	rate  float64 // tokens per second
	burst float64
	now   func() time.Time

	mu        sync.Mutex
	buckets   map[string]*bucket
	lastSweep time.Time
}

type bucket struct {
	tokens float64
	last   time.Time
}

const limiterIdle = 10 * time.Minute

func newIPLimiter(perMinute int) *ipLimiter {
	return &ipLimiter{rate: float64(perMinute) / 60, burst: float64(perMinute), now: time.Now, buckets: map[string]*bucket{}}
}

// Allow reports whether one more request from ip may proceed.
func (l *ipLimiter) Allow(ip string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	if now.Sub(l.lastSweep) > limiterIdle {
		for k, b := range l.buckets {
			if now.Sub(b.last) > limiterIdle {
				delete(l.buckets, k)
			}
		}
		l.lastSweep = now
	}
	b, ok := l.buckets[ip]
	if !ok {
		b = &bucket{tokens: l.burst, last: now}
		l.buckets[ip] = b
	}
	b.tokens = min(l.burst, b.tokens+now.Sub(b.last).Seconds()*l.rate)
	b.last = now
	if b.tokens < 1 {
		return false
	}
	b.tokens--
	return true
}

// clientIP is the peer address; behind a proxy chi's RealIP middleware has
// already replaced it with X-Forwarded-For (TRUST_PROXY=true).
func clientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}
