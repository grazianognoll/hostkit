package auth

import (
	"strconv"
	"testing"
	"time"
)

func TestLoginLimitsExpireBelowThresholdAndCapMemory(t *testing.T) {
	now := time.Now()
	window := time.Minute
	limiter := NewLoginLimiter(2, window)
	limiter.RecordFailure("old", now)
	limiter.RecordFailure("old", now.Add(window))
	if locked, _ := limiter.IsLocked("old", now.Add(window)); locked {
		t.Fatal("expired partial bucket counted toward a lockout")
	}
	for i := 0; i < maxLoginBuckets+10; i++ {
		limiter.RecordFailure(strconv.Itoa(i), now.Add(window))
	}
	if len(limiter.store) != maxLoginBuckets {
		t.Fatalf("bucket count = %d", len(limiter.store))
	}
	if locked, _ := limiter.IsLocked("new", now.Add(window)); !locked {
		t.Fatal("new key bypassed the full limiter")
	}
	limiter.RecordFailure("old", now.Add(window))
	if locked, _ := limiter.IsLocked("old", now.Add(window)); !locked {
		t.Fatal("existing key evaded lockout at capacity")
	}
	if locked, _ := limiter.IsLocked("new", now.Add(2*window)); locked {
		t.Fatal("expired buckets still occupy capacity")
	}
}
