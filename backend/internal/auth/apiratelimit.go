package auth

import (
	"sync"
	"time"
)

type apiBucket struct {
	Tokens   float64
	LastFill time.Time
}

// APIRateLimiter implements a per-key token bucket rate limiter.
type APIRateLimiter struct {
	mu        sync.Mutex
	buckets   map[string]*apiBucket
	max       float64
	rate      float64
	nextSweep time.Time
}

// NewAPIRateLimiter creates a rate limiter with the given max burst and tokens-per-second rate.
func NewAPIRateLimiter(maxBurst int, tokensPerSecond float64) *APIRateLimiter {
	return &APIRateLimiter{
		buckets: map[string]*apiBucket{},
		max:     float64(maxBurst),
		rate:    tokensPerSecond,
	}
}

// Allow checks if a request for the given key is allowed. Returns true if allowed.
func (l *APIRateLimiter) Allow(key string, now time.Time) bool {
	return l.allow(key, now, l.max, l.rate)
}

// AllowPerMinute uses the configured request budget as both burst and refill.
func (l *APIRateLimiter) AllowPerMinute(key string, now time.Time, perMinute int) bool {
	return l.allow(key, now, float64(perMinute), float64(perMinute)/60)
}

func (l *APIRateLimiter) allow(key string, now time.Time, burst, rate float64) bool {
	l.mu.Lock()
	defer l.mu.Unlock()

	if !now.Before(l.nextSweep) {
		l.cleanup(now.Add(-15 * time.Minute))
		l.nextSweep = now.Add(time.Minute)
	}

	b, ok := l.buckets[key]
	if !ok {
		if len(l.buckets) >= maxLoginBuckets {
			return false
		}
		b = &apiBucket{Tokens: burst, LastFill: now}
		l.buckets[key] = b
	}

	elapsed := max(0, now.Sub(b.LastFill).Seconds())
	b.Tokens = min(burst, b.Tokens+elapsed*rate)
	if now.After(b.LastFill) {
		b.LastFill = now
	}

	if b.Tokens < 1 {
		return false
	}
	b.Tokens--
	return true
}

// Cleanup removes stale buckets older than the given duration.
func (l *APIRateLimiter) Cleanup(maxAge time.Duration) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.cleanup(time.Now().Add(-maxAge))
}

func (l *APIRateLimiter) cleanup(cutoff time.Time) {
	for key, b := range l.buckets {
		if b.LastFill.Before(cutoff) {
			delete(l.buckets, key)
		}
	}
}
