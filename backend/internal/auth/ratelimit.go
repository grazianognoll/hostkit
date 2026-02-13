package auth

import (
	"sync"
	"time"
)

type attemptBucket struct {
	Attempts    int
	LockedUntil time.Time
}

type LoginLimiter struct {
	mu          sync.Mutex
	store       map[string]attemptBucket
	maxAttempts int
	lockWindow  time.Duration
}

func NewLoginLimiter(maxAttempts int, lockWindow time.Duration) *LoginLimiter {
	return &LoginLimiter{
		store:       map[string]attemptBucket{},
		maxAttempts: maxAttempts,
		lockWindow:  lockWindow,
	}
}

func (l *LoginLimiter) IsLocked(key string, now time.Time) (bool, time.Time) {
	l.mu.Lock()
	defer l.mu.Unlock()

	bucket, ok := l.store[key]
	if !ok {
		return false, time.Time{}
	}
	if bucket.LockedUntil.After(now) {
		return true, bucket.LockedUntil
	}
	if bucket.LockedUntil.IsZero() {
		return false, time.Time{}
	}
	// Expired lockout: reset bucket.
	delete(l.store, key)
	return false, time.Time{}
}

func (l *LoginLimiter) RecordFailure(key string, now time.Time) {
	l.mu.Lock()
	defer l.mu.Unlock()

	bucket := l.store[key]
	bucket.Attempts++
	if bucket.Attempts >= l.maxAttempts {
		bucket.LockedUntil = now.Add(l.lockWindow)
	}
	l.store[key] = bucket
}

func (l *LoginLimiter) RecordSuccess(key string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.store, key)
}
