package actions

import (
	"bytes"
	"context"
	"encoding/csv"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	_ "time/tzdata"
)

var phpNumber = regexp.MustCompile(`^[0-9]{1,6}$`)
var phpTimezone = regexp.MustCompile(`^[A-Za-z0-9_+/-]{1,64}$`)

var phpExtensions = strings.Fields("intl gd zip exif imagick redis bcmath soap mysqli pdo_mysql pdo_pgsql opcache")

var phpNumeric = map[string][2]int{
	"memory_limit": {8, 65536}, "max_execution_time": {1, 300},
	"max_input_time": {1, 300}, "max_input_vars": {1, 10000},
	"post_max_size": {1, 256}, "upload_max_filesize": {1, 256},
	"opcache.memory_consumption": {8, 256}, "session.gc_maxlifetime": {60, 86400},
	"output_buffering": {0, 65536}, "pm.max_children": {1, 64}, "pm.max_requests": {1, 10000},
}

var errPHPBudget = errors.New("PHP settings exceed the site runtime budget")

func validatePHP(settings map[string]string, memory, pids int) error {
	for key, value := range settings {
		valid := false
		if bounds, ok := phpNumeric[key]; ok {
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
					if seen[extension] || !slices.Contains(phpExtensions, extension) {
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
		return errPHPBudget
	}
	return nil
}

// Plan reconciliation must still apply lower container limits when the
// deployed overrides were chosen under a larger budget. Stored preferences
// are left intact for an explicit apply under a budget that permits them.
func phpSettingsForBudget(settings map[string]string, memory, pids int) map[string]string {
	if !errors.Is(validatePHP(settings, memory, pids), errPHPBudget) {
		return settings
	}
	adjusted := maps.Clone(settings)
	for _, key := range []string{"memory_limit", "pm.max_children", "post_max_size", "upload_max_filesize", "opcache.enable"} {
		delete(adjusted, key)
	}
	return adjusted
}

func extendedPHPImage(version string) string {
	return "hostkit/php:" + version + "-fpm"
}

// Render after validation. Emit canonical values rather than copying numeric
// strings into PHP and Nginx, whose parsers may interpret them differently.
func renderPHP(settings map[string]string, memory int) (ini, pool string, post, timeout int) {
	n := func(key string, fallback int) int {
		if raw, ok := settings[key]; ok {
			value, _ := strconv.Atoi(strings.TrimSuffix(raw, "M"))
			return value
		}
		return fallback
	}
	flag := func(key string) int {
		if settings[key] == "on" {
			return 1
		}
		return 0
	}
	children := n("pm.max_children", max(1, min(4, memory/64)))
	available := memory / 2
	if flag("opcache.enable") == 1 {
		available -= n("opcache.memory_consumption", 32)
	}
	execution, input := n("max_execution_time", 30), n("max_input_time", 30)
	post, timeout = n("post_max_size", 10), execution+input
	pool = fmt.Sprintf(siteFPMConfig, children, n("pm.max_requests", 500), timeout)
	ini = sitePHPIni
	// An 8 MiB cache cannot hold PHP's default 8 MiB interned-string
	// buffer alongside its own metadata.
	if flag("opcache.enable") == 1 && n("opcache.memory_consumption", 32) < 16 {
		ini += "opcache.interned_strings_buffer = 4\n"
	}
	for extension := range strings.SplitSeq(settings["extensions"], ",") {
		switch extension {
		case "":
		case "opcache":
			ini += "zend_extension=opcache.so\n"
		default:
			ini += "extension=" + extension + ".so\n"
		}
	}
	reporting := map[string]int{"all": 32767, "production": 22527, "fatal": 341}[settings["error_reporting"]]
	if reporting == 0 {
		reporting = 22527
	}
	timezone := settings["date.timezone"]
	if timezone == "" {
		timezone = "UTC"
	}
	directives := []struct{ key, value string }{
		{"memory_limit", fmt.Sprintf("%dM", n("memory_limit", min(128, available/children)))},
		{"max_execution_time", strconv.Itoa(execution)},
		{"max_input_time", strconv.Itoa(input)},
		{"max_input_vars", strconv.Itoa(n("max_input_vars", 1000))},
		{"post_max_size", fmt.Sprintf("%dM", post)},
		{"upload_max_filesize", fmt.Sprintf("%dM", n("upload_max_filesize", 8))},
		{"display_errors", strconv.Itoa(flag("display_errors"))},
		{"error_reporting", strconv.Itoa(reporting)},
		{"date.timezone", timezone},
		{"opcache.enable", strconv.Itoa(flag("opcache.enable"))},
		{"opcache.memory_consumption", strconv.Itoa(n("opcache.memory_consumption", 32))},
		{"session.gc_maxlifetime", strconv.Itoa(n("session.gc_maxlifetime", 1440))},
		{"short_open_tag", strconv.Itoa(flag("short_open_tag"))},
		{"output_buffering", strconv.Itoa(n("output_buffering", 0))},
	}
	for _, directive := range directives {
		ini += fmt.Sprintf("%s = %s\n", directive.key, directive.value)
		pool += fmt.Sprintf("php_admin_value[%s] = %s\n", directive.key, directive.value)
	}
	pool += "php_admin_flag[log_errors] = on\nphp_admin_value[error_log] = /proc/self/fd/2\n"
	return ini, pool, post, timeout
}

func (e *Executor) checkPHPConfig(ctx context.Context, home string, service siteService, extensions string) error {
	args := []string{"run", "--rm", "--network=none", "--read-only", "--cap-drop=ALL",
		"--security-opt=no-new-privileges:true", "--user", service.User,
		"--memory", service.Memory, "--memory-swap", service.Swap, "--pids-limit", strconv.Itoa(service.PIDs),
		"--cpus", strconv.FormatFloat(service.CPU, 'f', 2, 64), "--env", "PHP_INI_SCAN_DIR="}
	for _, mount := range service.Tmpfs {
		args = append(args, "--tmpfs", mount)
	}
	if service.PullPolicy == "never" {
		args = append(args, "--pull=never")
	}
	for _, bind := range service.Volumes {
		if bind.Target != "/etc/hostkit/php.ini" && bind.Target != "/etc/hostkit/fpm.conf" {
			continue
		}
		var mount strings.Builder
		writer := csv.NewWriter(&mount)
		if err := writer.Write([]string{"type=bind", "source=" + filepath.Join(home, bind.Source), "target=" + bind.Target, "readonly"}); err != nil {
			return err
		}
		writer.Flush()
		args = append(args, "--mount", strings.TrimSuffix(mount.String(), "\n"))
	}
	for _, check := range [][]string{
		{"php", "-c", "/etc/hostkit/php.ini", "-d", "display_startup_errors=1", "-d", "display_errors=1", "-d", "log_errors=0", "-m"},
		{"php-fpm", "-c", "/etc/hostkit/php.ini", "-y", "/etc/hostkit/fpm.conf", "-t"},
	} {
		command := append(slices.Clone(args), "--entrypoint", check[0], "--", service.Image)
		out, err := e.host.run(ctx, home, nil, nil, "docker", append(command, check[1:]...)...)
		if err != nil || strings.Contains(string(out), "Warning:") || strings.Contains(string(out), "Unable to load") {
			return fmt.Errorf("PHP configuration validation failed (%s)", check[0])
		}
		if check[0] == "php" && extensions != "" {
			modules := strings.Split(strings.ToLower(string(out)), "\n")
			for extension := range strings.SplitSeq(extensions, ",") {
				module := extension
				if extension == "opcache" {
					module = "zend opcache"
				}
				if !slices.Contains(modules, module) {
					return fmt.Errorf("PHP module %s failed to load", extension)
				}
			}
		}
	}
	return nil
}

// Keep the previous raw environment alongside the previous manifest when a
// concurrent environment edit has already been picked up by this apply job.
func (e *Executor) restorePHPEnvironment(path string, prior []byte, existed bool, uid int64) error {
	if !existed {
		if err := e.files.Remove(path); err != nil && !os.IsNotExist(err) {
			return err
		}
		return nil
	}
	if current, err := e.files.ReadFile(path); err == nil && bytes.Equal(current, prior) {
		return nil
	}
	if err := atomicWrite(e.files, path, prior, 0600); err != nil {
		return err
	}
	return e.host.chown(e.files, path, int(uid), int(uid))
}
