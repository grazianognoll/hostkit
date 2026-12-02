package actions

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestPHPSettingsRender(t *testing.T) {
	site := siteDeployment{ID: 7, Runtime: "php", Version: "8.4"}
	for _, test := range []map[string]string{
		{"extension": "test.so"}, {"disable_functions": ""}, {"auto_prepend_file": "/srv/site/payload.php"},
		{"extensions": "/tmp/redis.so"}, {"extensions": "redis,redis"}, {"extensions": "redis,"},
		{"extensions": "redis;foo"}, {"extensions": "unknown"}, {"extensions": "intl\nzend_extension=evil"},
		{"date.timezone": "../../../etc/passwd"}, {"date.timezone": "Local"}, {"date.timezone": "\"UTC\""},
		{"display_errors": "on; off"}, {"max_execution_time": "301"}, {"upload_max_filesize": "20M"},
		{"pm.max_children": "8", "memory_limit": "80M"}, {"memory_limit": "-1"},
		{"opcache.enable": "on"}, {"extensions": "opcache", "opcache.enable": "on", "opcache.memory_consumption": "256"},
	} {
		site.PHPSettings = test
		if _, _, err := renderSite(isolationTenant, site, "20000", 1, 256, 32); err == nil {
			t.Errorf("agent accepted invalid PHP settings: %v", test)
		}
	}
	site.PHPSettings = map[string]string{
		"extensions": "intl,opcache", "opcache.enable": "on", "memory_limit": "032M",
		"max_execution_time": "45", "max_input_time": "15", "pm.max_children": "2",
		"post_max_size": "48", "upload_max_filesize": "32M", "date.timezone": "Asia/Bangkok",
	}
	manifest, configs, err := renderSite(isolationTenant, site, "20000", 1, 256, 32)
	if err != nil {
		t.Fatal(err)
	}
	fpm := manifest.Services["site-7-fpm"]
	if fpm.Image != extendedPHPImage("8.4") || fpm.PullPolicy != "never" || fpm.Environment["PHP_INI_SCAN_DIR"] != "" {
		t.Fatalf("incorrect PHP container: %+v", fpm)
	}
	checks := map[string][]string{
		"php.ini":    {"extension=intl.so", "zend_extension=opcache.so", "memory_limit = 32M", "disable_functions = exec", "user_ini.filename =", "date.timezone = Asia/Bangkok", "display_errors = 0"},
		"fpm.conf":   {"pm.max_children = 2", "request_terminate_timeout = 60s", "php_admin_value[memory_limit] = 32M", "catch_workers_output = yes"},
		"nginx.conf": {"client_max_body_size 48m", "fastcgi_read_timeout 65s"},
	}
	for path, config := range configs {
		for ending, expected := range checks {
			if !strings.HasSuffix(path, ending) {
				continue
			}
			for _, match := range expected {
				if !strings.Contains(config, match) {
					t.Errorf("%s missing %q", path, match)
				}
			}
			delete(checks, ending)
		}
	}
	smallCache, _, _, _ := renderPHP(map[string]string{"extensions": "opcache", "opcache.enable": "on", "opcache.memory_consumption": "8"}, 64)
	if !strings.Contains(smallCache, "opcache.interned_strings_buffer = 4") {
		t.Fatal("minimum OPcache allocation retained the oversized default interned-string buffer")
	}
	if len(checks) != 0 {
		t.Fatalf("missing configuration files: %v", checks)
	}
}

func TestPHPSettingsPlanReduction(t *testing.T) {
	settings := map[string]string{"memory_limit": "32M", "post_max_size": "50", "pm.max_children": "2", "date.timezone": "Asia/Bangkok"}
	adjusted := phpSettingsForBudget(settings, 32, 16)
	if err := validatePHP(adjusted, 32, 16); err != nil || len(adjusted) != 1 || adjusted["date.timezone"] != "Asia/Bangkok" || len(settings) != 4 {
		t.Fatalf("plan reduction yielded %v: %v", adjusted, err)
	}
	if got := phpSettingsForBudget(map[string]string{"extensions": "../bad"}, 16, 16); got["extensions"] != "../bad" {
		t.Fatal("budget reconciliation swallowed an invalid extension")
	}
}

func TestPHPSettingsRollback(t *testing.T) {
	for _, outcome := range []string{"validation failure", "recreation failure", "success"} {
		t.Run(outcome, func(t *testing.T) {
			root := t.TempDir()
			home := filepath.Join(root, isolationTenant)
			if err := os.MkdirAll(filepath.Join(home, ".hostkit"), 0700); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(home, siteManifestPath(7))
			prior := "services:\n  site-7-fpm:\n    image: php:8.4-fpm-alpine\n"
			if err := os.WriteFile(path, []byte(prior), 0600); err != nil {
				t.Fatal(err)
			}
			envPath := filepath.Join(home, siteEnvPath(7))
			const priorEnvironment = "APP_TOKEN=old-value\n"
			if err := os.WriteFile(envPath, []byte(priorEnvironment), 0600); err != nil {
				t.Fatal(err)
			}
			e := NewExecutor(NewRegistry(), root, nil)
			var calls []string
			e.host = fakeHost(func(_ context.Context, dir string, input io.Reader, env []string, name string, args ...string) ([]byte, error) {
				if name == "getent" {
					return fmt.Appendf(nil, "%s:x:20000:20000::%s:%s\n", isolationTenant, home, tenantShell), nil
				}
				switch args[0] {
				case "ps":
					return nil, nil
				case "run":
					if dir != home || input != nil || len(env) != 0 || !slices.Contains(args, "--network=none") ||
						!slices.Contains(args, "20000:20000") || !slices.Contains(args, "--pull=never") ||
						!slices.Contains(args, "--tmpfs") {
						t.Fatalf("unsafe isolated PHP validation: %v", args)
					}
					for _, arg := range args {
						if strings.Contains(arg, "source=") &&
							(!strings.Contains(arg, home+"/.hostkit/site-7-") || !strings.HasSuffix(arg, "readonly")) {
							t.Fatalf("unsafe config bind: %s", arg)
						}
					}
					if slices.Contains(args, "-m") {
						calls = append(calls, "modules")
						if outcome == "validation failure" {
							return []byte("[PHP Modules]\n"), nil
						}
						return []byte("[PHP Modules]\nintl\n"), nil
					}
					calls = append(calls, "pool")
				case "network":
					if args[1] == "ls" {
						return []byte("site-bridge"), nil
					}
					network := args[len(args)-1]
					return json.Marshal(map[string]any{"Id": "site-bridge", "Driver": "bridge", "Internal": strings.HasSuffix(network, "-db"),
						"Labels": map[string]string{siteNetworkOwner: network}, "IPAM": map[string]any{"Config": []map[string]string{{"Subnet": "172.30.128.0/28"}}}})
				case "container":
					return json.Marshal(map[string]any{siteNetworkName(isolationTenant, 7, "db"): map[string][]string{"Aliases": {"mysql", "customer-postgres"}}})
				case "compose":
					if dir != home || !slices.Equal(args[:9], siteComposeArgs(isolationTenant, home, 7)) {
						t.Fatalf("Compose escaped site scope: %v", args)
					}
					if args[9] == "ps" {
						return []byte(`[{"Service":"site-7-web","State":"running"},{"Service":"site-7-fpm","State":"running"}]`), nil
					}
					if args[9] != "up" {
						t.Fatalf("unexpected Compose command: %v", args)
					}
					raw, err := os.ReadFile(path)
					if err != nil {
						t.Fatal(err)
					}
					if string(raw) == prior {
						calls = append(calls, "rollback")
						return nil, nil
					}
					calls = append(calls, "recreate")
					if outcome == "recreation failure" {
						return nil, errors.New("failed test deployment")
					}
				default:
					t.Fatalf("unexpected command: %s %v", name, args)
				}
				return nil, nil
			})
			payload := []byte(`{"tenant_linux_user":"t0000000000000001","unix_uid":20000,"site_id":7,"apply_live":true,"cpu_cores":1,"memory_mb":128,"pids_limit":32,"disk_limit_mb":100,"total_cpu_cores":2,"total_memory_mb":256,"total_pids":64,"runtime_services":2,"runtime_slots":2,"sites":[{"id":7,"runtime":"php","version":"8.3","php_settings":{"extensions":"intl"},"environment":{"APP_TOKEN":"new-value"},"environment_revision":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}]}`)
			if _, err := e.Execute(ActionSiteApplyRuntime, "t0000000000000002", payload); err == nil || len(calls) != 0 {
				t.Fatal("cross-tenant PHP apply was not rejected before host operations")
			}
			_, err := e.Execute(ActionSiteApplyRuntime, isolationTenant, payload)
			expected := map[string][]string{
				"validation failure": {"modules"},
				"recreation failure": {"modules", "pool", "recreate", "rollback"},
				"success":            {"modules", "pool", "recreate"},
			}
			if !slices.Equal(calls, expected[outcome]) || (err == nil) != (outcome == "success") {
				t.Fatalf("PHP apply %s called %v: %v", outcome, calls, err)
			}
			raw, err := os.ReadFile(path)
			if err != nil || (string(raw) == prior) != (outcome != "success") {
				t.Fatalf("incorrect manifest after PHP apply %s: %v", outcome, err)
			}
			env, err := os.ReadFile(envPath)
			if err != nil || (string(env) == priorEnvironment) != (outcome != "success") {
				t.Fatalf("incorrect environment after PHP apply %s: %v", outcome, err)
			}
		})
	}
}
