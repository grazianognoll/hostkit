package cronjobs

import (
	"strings"
	"testing"
	"time"
)

func TestCronValidation(t *testing.T) {
	for _, schedule := range []string{"* * * * *", "*/2 8-17 * JAN,MAR MON-FRI", "@hourly", "@daily", "@weekly", "@monthly"} {
		spec, err := Parse(schedule, "UTC")
		if err != nil {
			t.Errorf("%q: %v", schedule, err)
			continue
		}
		now := time.Date(2026, 1, 1, 0, 0, 55, 0, time.UTC)
		first := spec.Next(now)
		if first.Second() != 0 || spec.Next(first).Sub(first) < time.Minute {
			t.Errorf("%q runs faster than once per minute", schedule)
		}
	}
	for _, schedule := range []string{"@reboot", "@every 10s", "* * * * * *", "CRON_TZ=UTC * * * * *", "* * * * *;id", "*/0 * * * *", "60 * * * *", "* * * * MON#2", "* * * * -1", "* * * * *\x00"} {
		if _, err := Parse(schedule, "UTC"); err == nil {
			t.Errorf("accepted invalid schedule %q", schedule)
		}
	}
	for _, zone := range []string{"Local", "../UTC", "UTC\n", "Not/A_Timezone", "", strings.Repeat("a", 129)} {
		if _, err := Parse("@hourly", zone); err == nil {
			t.Errorf("accepted invalid zone %q", zone)
		}
	}
	for _, command := range []string{"", "  ", "a\x00b", "a\nb", "a\rb", strings.Repeat("a", 8193), "\xff"} {
		if ValidCommand(command) {
			t.Errorf("accepted invalid command of length %d", len(command))
		}
	}
	if !ValidCommand(`php task.php && echo "$RESULT"`) {
		t.Error("rejected valid in-container shell command")
	}
}

func TestCronTimeZoneAndDST(t *testing.T) {
	spec, err := Parse("0 9 * * *", "America/New_York")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 3, 7, 13, 30, 0, 0, time.UTC)
	first := spec.Next(now)
	if first.UTC().Hour() != 14 || spec.Next(first).UTC().Hour() != 13 {
		t.Fatalf("wrong local schedule across DST: %s %s", first, spec.Next(first))
	}
}
