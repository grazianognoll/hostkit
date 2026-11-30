package jobs

import "testing"

func TestDatabaseQuotaHysteresis(t *testing.T) {
	for _, tc := range []struct {
		usage, limit int64
		wasLocked    bool
		percent      int
		want         bool
	}{
		{100, 100, false, 90, false},
		{101, 100, false, 90, true},
		{95, 100, true, 90, true},
		{90, 100, true, 90, true},
		{89, 100, true, 90, false},
		{80, 100, true, 85, false},
		{81, 100, true, 75, true},
		{100, 0, true, 90, false},
	} {
		if got := databaseOverQuota(tc.usage, tc.limit, tc.wasLocked, tc.percent); got != tc.want {
			t.Errorf("%+v yielded %v", tc, got)
		}
	}
}
