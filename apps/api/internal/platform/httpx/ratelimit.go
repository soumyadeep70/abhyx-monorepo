package httpx

import (
	"context"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

// ClientIP returns the caller's address honouring `hops` trusted proxies
// (Express's `trust proxy = N`): the Nth entry from the right of
// X-Forwarded-For, or the socket address when there are not enough entries.
func ClientIP(r *http.Request, hops int) string {
	if hops > 0 {
		if xff := r.Header.Get("X-Forwarded-For"); xff != "" {
			parts := strings.Split(xff, ",")
			if idx := len(parts) - hops; idx >= 0 {
				if ip := strings.TrimSpace(parts[idx]); ip != "" {
					return ip
				}
			}
		}
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

// RateLimiter is a fixed-window, in-memory, per-IP limiter equivalent to
// express-rate-limit's default MemoryStore. One instance may guard several
// routes; they then share a counter (as the original authRateLimiter did).
//
// NOTE: state is per-process. Behind several replicas, move this to a shared
// store (Redis) or enforce limits at the gateway.
type RateLimiter struct {
	limit   int
	window  time.Duration
	hops    int
	now     func() time.Time
	reject  func(w http.ResponseWriter, r *http.Request)
	mu      sync.Mutex
	entries map[string]*bucket
}

type bucket struct {
	count   int
	resetAt time.Time
}

// RateLimitOptions configure NewRateLimiter.
type RateLimitOptions struct {
	Limit       int
	Window      time.Duration
	TrustedHops int
	// Reject writes the 429 body. Defaults to the plain-text express-rate-limit message.
	Reject func(w http.ResponseWriter, r *http.Request)
	// Now is injectable for tests.
	Now func() time.Time
}

func NewRateLimiter(o RateLimitOptions) *RateLimiter {
	l := &RateLimiter{limit: o.Limit, window: o.Window, hops: o.TrustedHops, now: o.Now, reject: o.Reject, entries: map[string]*bucket{}}
	if l.now == nil {
		l.now = time.Now
	}
	if l.reject == nil {
		l.reject = func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte("Too many requests, please try again later."))
		}
	}
	return l
}

// Sweep periodically evicts expired windows until ctx ends.
func (l *RateLimiter) Sweep(ctx context.Context) {
	t := time.NewTicker(l.window)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			l.mu.Lock()
			now := l.now()
			for k, b := range l.entries {
				if !now.Before(b.resetAt) {
					delete(l.entries, k)
				}
			}
			l.mu.Unlock()
		}
	}
}

// Middleware enforces the limit and emits draft-6 RateLimit-* headers.
func (l *RateLimiter) Middleware() Middleware {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			key := ClientIP(r, l.hops)
			now := l.now()

			l.mu.Lock()
			b := l.entries[key]
			if b == nil || !now.Before(b.resetAt) {
				b = &bucket{resetAt: now.Add(l.window)}
				l.entries[key] = b
			}
			b.count++
			count, resetAt := b.count, b.resetAt
			l.mu.Unlock()

			remaining := l.limit - count
			if remaining < 0 {
				remaining = 0
			}
			resetSecs := int(resetAt.Sub(now).Seconds() + 0.999)
			h := w.Header()
			h.Set("RateLimit-Limit", strconv.Itoa(l.limit))
			h.Set("RateLimit-Remaining", strconv.Itoa(remaining))
			h.Set("RateLimit-Reset", strconv.Itoa(resetSecs))

			if count > l.limit {
				h.Set("Retry-After", strconv.Itoa(resetSecs))
				l.reject(w, r)
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}
