package cronjobs

import (
	"fmt"
	"regexp"
	"strings"
	"time"
	_ "time/tzdata"
	"unicode/utf8"

	"github.com/robfig/cron/v3"
)

var parser = cron.NewParser(cron.Minute | cron.Hour | cron.Dom | cron.Month | cron.Dow | cron.Descriptor)

const cronRange = `(?:\*|[A-Za-z0-9]+(?:-[A-Za-z0-9]+)?)(?:/[0-9]+)?`

var field = regexp.MustCompile(`^` + cronRange + `(?:,` + cronRange + `)*$`)
var zone = regexp.MustCompile(`^[A-Za-z0-9_+\-]+(/[A-Za-z0-9_+\-]+)*$`)

func Parse(schedule, timezone string) (cron.Schedule, error) {
	if len(schedule) > 128 || strings.ContainsAny(schedule, "\x00\r\n") || len(timezone) > 128 || timezone == "Local" || !zone.MatchString(timezone) {
		return nil, fmt.Errorf("invalid schedule or time zone")
	}
	location, err := time.LoadLocation(timezone)
	if err != nil {
		return nil, fmt.Errorf("unknown IANA time zone")
	}
	switch schedule {
	case "@hourly", "@daily", "@weekly", "@monthly":
	default:
		fields := strings.Fields(schedule)
		if len(fields) != 5 {
			return nil, fmt.Errorf("expected a five-field cron schedule or supported alias")
		}
		for _, item := range fields {
			if !field.MatchString(item) {
				return nil, fmt.Errorf("invalid cron field")
			}
		}
		schedule = strings.Join(fields, " ")
	}
	spec, err := parser.Parse(schedule)
	if err != nil {
		return nil, fmt.Errorf("invalid cron schedule")
	}
	spec.(*cron.SpecSchedule).Location = location
	return spec, nil
}

func ValidCommand(command string) bool {
	return len(command) <= 8192 && strings.TrimSpace(command) != "" && utf8.ValidString(command) &&
		!strings.ContainsAny(command, "\x00\r\n")
}

func CommandAAD(tenant int64) []byte {
	return fmt.Appendf(nil, "hostkit-cron-command-v1:%d", tenant)
}

func Next(schedule cron.Schedule, now time.Time) int64 {
	next := schedule.Next(now)
	if next.IsZero() {
		return 0
	}
	return next.Unix()
}
