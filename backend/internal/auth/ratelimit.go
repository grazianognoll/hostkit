package auth

import (
	"sync"
	"time"
)

const maxLoginBuckets = 16384

type attemptBucket struct {
	attempts int
	expires  time.Time
}

type LoginLimiter struct {
	mu          sync.Mutex
	store       map[string]attemptBucket
	maxAttempts int
	lockWindow  time.Duration
	nextSweep   time.Time
}

func NewLoginLimiter(maxAttempts int, lockWindow time.Duration) *LoginLimiter {
	return &LoginLimiter{
		store: make(map[string]attemptBucket), maxAttempts: maxAttempts, lockWindow: lockWindow,
	}
}

func (l *LoginLimiter) sweep(now time.Time) {
	if now.Before(l.nextSweep) {
		return
	}
	for key, bucket := range l.store {
		if !now.Before(bucket.expires) {
			delete(l.store, key)
		}
	}
	l.nextSweep = now.Add(time.Minute)
}

func (l *LoginLimiter) IsLocked(key string, now time.Time) (bool, time.Time) {
	l.mu.Lock()
	defer l.mu.Unlock()

	l.sweep(now)
	bucket, ok := l.store[key]
	if ok && !now.Before(bucket.expires) {
		delete(l.store, key)
		ok = false
	}
	if !ok && len(l.store) >= maxLoginBuckets {
		return true, l.nextSweep
	}
	return ok && bucket.attempts >= l.maxAttempts, bucket.expires
}

func (l *LoginLimiter) RecordFailure(key string, now time.Time) {
	l.mu.Lock()
	defer l.mu.Unlock()

	l.sweep(now)
	bucket, ok := l.store[key]
	if !ok && len(l.store) >= maxLoginBuckets {
		return
	}
	if !now.Before(bucket.expires) {
		bucket = attemptBucket{expires: now.Add(l.lockWindow)}
	}
	if bucket.attempts < l.maxAttempts {
		bucket.attempts++
		if bucket.attempts == l.maxAttempts {
			bucket.expires = now.Add(l.lockWindow)
		}
		l.store[key] = bucket
	}
}

func (l *LoginLimiter) RecordSuccess(key string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.store, key)
}
