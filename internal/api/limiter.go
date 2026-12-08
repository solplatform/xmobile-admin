package api

import (
	"net"
	"net/http"
	"sync"
	"time"
)

// attemptLimiter throttles repeated failures for a key (see handleChangeOwnPassword:
// "domain/login|client-ip"). Only failures are counted and a success clears the counter,
// so legitimate use — including several devices behind one NAT — is never blocked.
type attemptLimiter struct {
	mu     sync.Mutex
	limit  int
	window time.Duration
	now    func() time.Time
	seen   map[string][]time.Time
}

func newAttemptLimiter(limit int, window time.Duration) *attemptLimiter {
	return &attemptLimiter{
		limit:  limit,
		window: window,
		now:    time.Now,
		seen:   make(map[string][]time.Time),
	}
}

// Allow reports whether another attempt for key is allowed right now.
func (l *attemptLimiter) Allow(key string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.pruneLocked(key)) < l.limit
}

// Fail records one failed attempt for key.
func (l *attemptLimiter) Fail(key string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.seen[key] = append(l.pruneLocked(key), l.now())
}

// Reset forgets the failures of key (called after a successful attempt).
func (l *attemptLimiter) Reset(key string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.seen, key)
}

// pruneLocked drops timestamps older than the window and returns what is left.
func (l *attemptLimiter) pruneLocked(key string) []time.Time {
	existing := l.seen[key]
	if len(existing) == 0 {
		return nil
	}
	cutoff := l.now().Add(-l.window)
	kept := existing[:0]
	for _, ts := range existing {
		if ts.After(cutoff) {
			kept = append(kept, ts)
		}
	}
	if len(kept) == 0 {
		delete(l.seen, key)
		return nil
	}
	l.seen[key] = kept
	return kept
}

// clientIP returns the caller address without the port. Forwarded headers are deliberately
// ignored: this endpoint is called directly, and trusting a header would let a client
// bypass the throttle by spoofing it.
func clientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}
