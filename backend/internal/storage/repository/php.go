package repository

import (
	"context"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	_ "time/tzdata"
)

var phpNumber = regexp.MustCompile(`^[0-9]{1,6}$`)
var phpTimezone = regexp.MustCompile(`^[A-Za-z0-9_+/-]{1,64}$`)

var PHPExtensions = strings.Fields("intl gd zip exif imagick redis bcmath soap mysqli pdo_mysql pdo_pgsql opcache")

var PHPNumeric = map[string][2]int{
	"memory_limit": {8, 65536}, "max_execution_time": {1, 300},
	"max_input_time": {1, 300}, "max_input_vars": {1, 10000},
	"post_max_size": {1, 256}, "upload_max_filesize": {1, 256},
	"opcache.memory_consumption": {8, 256}, "session.gc_maxlifetime": {60, 86400},
	"output_buffering": {0, 65536}, "pm.max_children": {1, 64}, "pm.max_requests": {1, 10000},
}

func ValidatePHP(settings map[string]string, memory, pids int) error {
	for key, value := range settings {
		valid := false
		if bounds, ok := PHPNumeric[key]; ok {
			number := value
			switch key {
			case "memory_limit", "post_max_size", "upload_max_filesize":
				number = strings.TrimSuffix(value, "M")
			}
			n, err := strconv.Atoi(number)
			valid = phpNumber.MatchString(number) && err == nil && n >= bounds[0] && n <= bounds[1]
		} else {
			switch key {
			case "display_errors", "short_open_tag", "opcache.enable":
				valid = value == "on" || value == "off"
			case "error_reporting":
				valid = value == "all" || value == "production" || value == "fatal"
			case "date.timezone":
				_, err := time.LoadLocation(value)
				valid = phpTimezone.MatchString(value) && err == nil && value != "Local"
			case "extensions":
				valid = len(value) <= 128
				seen := map[string]bool{}
				if value == "" || !valid {
					break
				}
				for extension := range strings.SplitSeq(value, ",") {
					if seen[extension] || !slices.Contains(PHPExtensions, extension) {
						valid = false
						break
					}
					seen[extension] = true
				}
			}
		}
		if !valid {
			return fmt.Errorf("invalid PHP setting %q", key)
		}
	}
	n := func(key string, fallback int) int {
		if raw, ok := settings[key]; ok {
			value, _ := strconv.Atoi(strings.TrimSuffix(raw, "M"))
			return value
		}
		return fallback
	}
	post := n("post_max_size", 10)
	if n("upload_max_filesize", 8) > post {
		return fmt.Errorf("upload_max_filesize exceeds post_max_size")
	}
	if memory <= 0 || pids <= 0 {
		return fmt.Errorf("PHP runtime budget is unavailable")
	}
	children := n("pm.max_children", max(1, min(4, memory/64)))
	available := memory / 2
	if settings["opcache.enable"] == "on" {
		if !strings.Contains(","+settings["extensions"]+",", ",opcache,") {
			return fmt.Errorf("opcache.enable requires the opcache extension")
		}
		available -= n("opcache.memory_consumption", 32)
	}
	if children >= pids || available < 8*children || n("memory_limit", 8) > available/children || post > min(256, memory) {
		return fmt.Errorf("PHP settings exceed the site runtime budget")
	}
	return nil
}

func IsPHPSetting(key string) bool {
	if _, ok := PHPNumeric[key]; ok {
		return true
	}
	switch key {
	case "display_errors", "short_open_tag", "opcache.enable", "error_reporting", "date.timezone", "extensions":
		return true
	}
	return false
}

// PHPBudget returns the plan's per-service share used to validate saved site
// overrides before asking the agent to apply them.
func PHPBudget(ctx context.Context, store Store, tenantID int64) (int, int, error) {
	limits, err := TenantResourceLimits(ctx, store, tenantID)
	if err != nil {
		return 0, 0, err
	}
	sites, err := store.Sites().ListByTenantID(ctx, tenantID)
	if err != nil {
		return 0, 0, err
	}
	capacity := min(max(limits.RuntimeSlots, SiteServiceCount(sites)), limits.TotalCPU*100, limits.TotalMemory/16, limits.TotalPIDs/16)
	if capacity < 2 {
		return 0, 0, nil
	}
	return min(limits.MemoryMB, limits.TotalMemory/capacity), min(limits.PIDs, limits.TotalPIDs/capacity), nil
}
