package api

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestAttemptLimiterBlocksAfterLimitAndResetsOnSuccess(t *testing.T) {
	now := time.Unix(0, 0)
	l := newAttemptLimiter(3, 10*time.Minute)
	l.now = func() time.Time { return now }

	key := "solsip.com/admin|1.2.3.4"
	for i := 0; i < 3; i++ {
		if !l.Allow(key) {
			t.Fatalf("attempt %d must be allowed", i+1)
		}
		l.Fail(key)
	}
	if l.Allow(key) {
		t.Fatal("attempt over the limit must be blocked")
	}

	// Another account (or another IP) is not affected.
	if !l.Allow("solsip.com/other|1.2.3.4") {
		t.Fatal("another login must not be affected")
	}
	if !l.Allow("solsip.com/admin|5.6.7.8") {
		t.Fatal("another client ip must not be affected")
	}

	// The window slides: old failures stop counting.
	now = now.Add(10*time.Minute + time.Second)
	if !l.Allow(key) {
		t.Fatal("attempt after the window must be allowed")
	}

	// A successful attempt clears the history.
	l.Fail(key)
	l.Reset(key)
	if !l.Allow(key) {
		t.Fatal("after reset the attempt must be allowed")
	}
}

func TestClientIPIgnoresForwardedHeaders(t *testing.T) {
	req := httptest.NewRequest(http.MethodPost, "/v1/account/password", nil)
	req.RemoteAddr = "203.0.113.7:443"
	req.Header.Set("X-Forwarded-For", "198.51.100.9")
	if got := clientIP(req); got != "203.0.113.7" {
		t.Fatalf("clientIP = %q, want the socket address", got)
	}
}
