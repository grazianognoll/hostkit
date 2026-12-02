package main

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/emanuele/hostkit/backend/internal/panelclient"
)

const canaryKey = "hk_live_canary_cli_credential"

func runTestCLI(t *testing.T, input string, args ...string) (int, string, string) {
	t.Helper()
	var out, stderr bytes.Buffer
	app := cli{in: strings.NewReader(input), out: &out, stderr: &stderr}
	code := app.run(t.Context(), args)
	if strings.Contains(out.String()+stderr.String(), canaryKey) {
		t.Fatal("CLI leaked the API key")
	}
	return code, out.String(), stderr.String()
}

func TestLoginAndConfigPermissions(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("HOSTKIT_API_URL", "")
	t.Setenv("HOSTKIT_API_KEY", "")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+canaryKey || r.URL.Path != "/api/v1/account" {
			t.Error("invalid authenticated request")
		}
		io.WriteString(w, `{"data":{"key":{"prefix":"sampleprefix","scopes":["deploy"],"expires_at":null}}}`)
	}))
	defer server.Close()
	code, out, stderr := runTestCLI(t, canaryKey+"\n", "login", "--api-url", server.URL, "--key-stdin", "--json")
	if code != 0 || strings.TrimSpace(out) != `{"authenticated":true}` || stderr != "" {
		t.Fatalf("login failed (%d) %s", code, stderr)
	}
	path, _ := configPath()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0600 {
		t.Fatalf("credential file mode %o", info.Mode().Perm())
	}
	code, out, _ = runTestCLI(t, "", "--json", "whoami")
	if code != 0 || !strings.Contains(out, `"prefix":"sampleprefix"`) || !strings.Contains(out, `"scopes":["deploy"]`) {
		t.Fatal("whoami omitted key metadata")
	}
	if err := os.Chmod(path, 0644); err != nil {
		t.Fatal(err)
	}
	if code, _, _ := runTestCLI(t, "", "whoami"); code != 3 {
		t.Fatalf("world-readable key accepted with exit %d", code)
	}
	if err := os.Chmod(path, 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOSTKIT_API_URL", "https://wrong-panel.example")
	if code, _, _ := runTestCLI(t, "", "whoami"); code != 3 {
		t.Fatalf("stored key reused for another origin, exit %d", code)
	}
}

func TestCLIFlagsAndOperations(t *testing.T) {
	for _, tc := range []struct {
		name, input        string
		args               []string
		method, path, body string
	}{
		{"git", "", []string{"deploy", "12", "--git", "https://example.test/site.git", "--ref", "main", "--wait"}, "POST", "/api/v1/sites/12/deployments?wait=60s", `"ref":"refs/heads/main"`},
		{"archive", "", []string{"deploy", "12", "--tar", "release.tar.gz"}, "PUT", "/api/v1/sites/12/deployments", ""},
		{"env create", "value", []string{"env", "set", "12", "APP_ENV", "--create", "--public", "--json"}, "POST", "/api/v1/sites/12/env", `"secret":false`},
		{"env replace", "value", []string{"--json", "env", "set", "12", "APP_ENV"}, "PATCH", "/api/v1/sites/12/env/APP_ENV", `"secret":true`},
		{"env unset", "", []string{"env", "unset", "12", "APP_ENV", "--yes"}, "DELETE", "/api/v1/sites/12/env/APP_ENV?confirm=true", ""},
		{"PHP get", "", []string{"php", "get", "12"}, "GET", "/api/v1/sites/12/php", ""},
		{"PHP set", "", []string{"php", "set", "12", "runtime_version=8.3", "memory_limit=32M", "date.timezone="}, "PATCH", "/api/v1/sites/12/php", `{"runtime_version":"8.3","settings":{"date.timezone":null,"memory_limit":"32M"}}`},
		{"runtime log filters", "", []string{"logs", "12", "--stream", "php", "--since", "2026-01-01T00:00:00Z", "--grep", "literal +"}, "GET", "/api/v1/sites/12/logs?grep=literal+%2B&since=2026-01-01T00%3A00%3A00Z&stream=php", ""},
		{"deployment logs", "", []string{"logs", "12", "--deployment=42", "-f"}, "GET", "/api/v1/sites/12/deployments/42/logs", ""},
		{"notifications get", "", []string{"notifications", "get"}, "GET", "/api/v1/notifications/preferences", ""},
		{"notifications set", "", []string{"notifications", "set", "--quota=false"}, "PATCH", "/api/v1/notifications/preferences", `"quota":false`},
		{"invoice page", "", []string{"billing", "invoices", "--offset", "50"}, "GET", "/api/v1/billing/invoices?offset=50", ""},
		{"coupon page", "", []string{"admin", "coupons", "list", "--starting-after", "Launch"}, "GET", "/api/v1/admin/billing/coupons?starting_after=Launch", ""},
		{"coupon create", "", []string{"admin", "coupons", "create", "repeating", "--percent-off", "12.5", "--months", "3", "--plan-ids", "2,3"}, "POST", "/api/v1/admin/billing/coupons", `"plan_ids":["2","3"]`},
		{"coupon archive", "", []string{"admin", "coupons", "archive", "Launch", "--yes"}, "POST", "/api/v1/admin/billing/coupons/archive?confirm=true", `"id":"Launch"`},

		{"mail alias", "", []string{"mail", "alias", "from@example.test", "to@example.test"}, "POST", "/api/v1/mail/aliases", `"destination":"to@example.test"`},
		{"backup restore", "", []string{"backups", "restore", "web", "12", "local", "snapshot", "export", "--yes"}, "POST", "/api/v1/backups/restores?confirm=true", `"mode":"export"`},
		{"generic webhook", "", []string{"api", "PUT", "/sites/12/deploy-webhook", "--yes"}, "PUT", "/api/v1/sites/12/deploy-webhook", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cmd, args, options, err := parse(tc.args)
			if err != nil {
				t.Fatal(err)
			}
			op, err := cmd.operation(args, options, func(bool) (string, error) { return tc.input, nil })
			if err != nil {
				t.Fatal(err)
			}
			if op.method != tc.method || op.path != tc.path || !strings.Contains(string(op.body), tc.body) {
				t.Fatalf("unexpected operation %+v", op)
			}
			idempotent := tc.method != "GET" && tc.name != "generic webhook"
			if op.idempotent != idempotent {
				t.Fatal("unexpected idempotency settings")
			}
		})
	}
	for _, args := range [][]string{
		{"--api-key", canaryKey, "whoami"}, {"login", "--api-key=" + canaryKey},
		{"sites", "delete", "12"}, {"sites", "show", "12/../../account"},
		{"deploy", "12", "--git", "https://example.test/repo"}, {"deploy", "12", "--tar", "x", "--git", "https://example.test/repo", "--ref", "main"},
		{"notifications", "set", "--quota=0"}, {"notifications", "set"},
		{"api", "GET", "//evil.example.test"}, {"whoami", "--wait"}, {"env", "set", "12", "SECRET", "value-in-argv"},
	} {
		if code, _, _ := runTestCLI(t, "", args...); code != 2 {
			t.Errorf("invalid command accepted (exit %d)", code)
		}
	}
}

func TestCLIMailDomainsDisplaysWebmail(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/api/v1/mail-domains" || r.URL.Query().Get("limit") != "5" {
			t.Errorf("unexpected mail domain request: %s %s", r.Method, r.URL)
		}
		io.WriteString(w, `{"data":[{"id":"1","domain_name":"customer.example.test","webmail_url":"https://mail.example.test/SOGo"}]}`)
	}))
	defer server.Close()
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("HOSTKIT_API_URL", server.URL)
	t.Setenv("HOSTKIT_API_KEY", canaryKey)
	code, out, stderr := runTestCLI(t, "", "mail", "domains", "--limit", "5")
	if code != 0 || !strings.Contains(out, "https://mail.example.test/SOGo") {
		t.Fatalf("mail domains exited %d, stdout %q, stderr %q", code, out, stderr)
	}
}

func TestCLIHTTPExitCodesAndIdempotency(t *testing.T) {
	for _, tc := range []struct {
		name         string
		status, exit int
		body         string
		args         []string
	}{
		{"success", 200, 0, `{"data":[]}`, []string{"sites", "list"}},
		{"auth", 401, 3, `{"error":{"code":"unauthenticated"}}`, []string{"sites", "list"}},
		{"scope", 403, 3, `{"error":{"code":"scope_forbidden"}}`, []string{"sites", "list"}},
		{"not found", 404, 4, `{"error":{"code":"not_found"}}`, []string{"sites", "show", "12"}},
		{"quota", 409, 5, `{"error":{"code":"quota_exceeded"}}`, []string{"sites", "create", "test"}},
		{"rate", 429, 5, `{"error":{"code":"rate_limited"}}`, []string{"sites", "list"}},
		{"job timeout", 200, 6, `{"data":{"status":"running","done":false}}`, []string{"jobs", "wait", "1"}},
		{"deploy timeout", 202, 6, `{"data":{"job":{"id":"2","status":"running","done":false}}}`, []string{"deploy", "12", "--wait"}},
		{"job failed", 200, 1, `{"data":{"job":{"id":"2","status":"failed","done":true}}}`, []string{"deploy", "12", "--wait"}},
		{"secret redaction", 500, 1, `{"error":{"code":"internal_error","message":"` + canaryKey + `"}}`, []string{"sites", "list"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("Authorization") != "Bearer "+canaryKey {
					t.Error("authorization missing")
				}
				if idem := r.Header.Get("Idempotency-Key"); (r.Method == "GET" && idem != "") || (r.Method == "POST" && len(idem) != 32) {
					t.Error("unexpected idempotency header")
				}
				w.WriteHeader(tc.status)
				io.WriteString(w, tc.body)
			}))
			defer server.Close()
			t.Setenv("HOSTKIT_API_URL", server.URL)
			t.Setenv("HOSTKIT_API_KEY", canaryKey)
			code, out, stderr := runTestCLI(t, "", append(tc.args, "--json")...)
			if code != tc.exit {
				t.Fatalf("expected exit %d, got %d (%s %s)", tc.exit, code, out, stderr)
			}
			if tc.status == 202 && !strings.Contains(out, `"id":"2"`) {
				t.Fatal("wait timeout lost the job ID")
			}
		})
	}
}

func TestPrivateFileRejectsSymlinks(t *testing.T) {
	path := filepath.Join(t.TempDir(), "key")
	if err := os.WriteFile(path, []byte(canaryKey), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(path, path+".link"); err != nil {
		t.Fatal(err)
	}
	if _, err := panelclient.ReadSecret(path + ".link"); err == nil {
		t.Fatal("symlink was accepted")
	}
}

func TestTenantDeleteRequiresExactNameOption(t *testing.T) {
	for _, tc := range []struct {
		args       []string
		path, body string
	}{
		{[]string{"--confirm", "Example Studio"}, "/api/v1/admin/tenants/deletion", `{"confirm":true,"name":"Example Studio"}`},
		{[]string{"123", "--confirm", "Example Studio", "--purge-backups"}, "/api/v1/admin/tenants/123/deletion", `{"backups":"purge","confirm":true,"name":"Example Studio"}`},
		{[]string{"123"}, "", ""},
		{[]string{"../123", "--confirm", "Example Studio"}, "", ""},
	} {
		cmd, args, options, err := parse(append([]string{"tenants", "delete"}, tc.args...))
		if err != nil {
			t.Fatal(err)
		}
		op, err := cmd.operation(args, options, nil)
		if tc.path == "" {
			if err == nil {
				t.Fatalf("accepted %v", tc.args)
			}
			continue
		}
		if err != nil || op.method != "POST" || op.path != tc.path || string(op.body) != tc.body {
			t.Fatalf("%v produced %s %s %s: %v", tc.args, op.method, op.path, op.body, err)
		}
	}
}

func TestCronCLICommands(t *testing.T) {
	for _, tc := range []struct {
		args               []string
		method, path, body string
	}{
		{[]string{"cron", "list"}, "GET", "/api/v1/cron", ""},
		{[]string{"cron", "create", "@daily", "--site", "7", "--enabled", "false", "--timeout-seconds", "15"}, "POST", "/api/v1/cron", `{"command":"php script.php","enabled":false,"schedule":"@daily","site_id":"7","timeout_seconds":15}`},
		{[]string{"cron", "update", "8", "--command-stdin", "--timezone", "Asia/Bangkok", "--tenant-wide"}, "PATCH", "/api/v1/cron/8", `{"command":"php script.php","tenant_wide":true,"timezone":"Asia/Bangkok"}`},
		{[]string{"cron", "run", "8"}, "POST", "/api/v1/cron/8/run", ""},
		{[]string{"cron", "delete", "8", "--yes"}, "DELETE", "/api/v1/cron/8?confirm=true", ""},
	} {
		cmd, args, opts, err := parse(tc.args)
		if err != nil {
			t.Fatal(err)
		}
		op, err := cmd.operation(args, opts, func(bool) (string, error) { return "php script.php", nil })
		if err != nil || op.method != tc.method || op.path != tc.path || string(op.body) != tc.body || op.idempotent != (tc.method != "GET") {
			t.Fatalf("unexpected operation for %v: %+v (%v)", tc.args, op, err)
		}
	}
}

func TestWordPressCLICommands(t *testing.T) {
	for _, tc := range []struct {
		args               []string
		method, path, body string
		idempotent         bool
	}{
		{[]string{"wordpress", "install", "7", "Summer's blog", "site-admin", "owner@example.test", "--locale", "fr_FR", "--confirm-overwrite", "--yes"},
			"POST", "/api/v1/sites/7/wordpress", `{"admin_email":"owner@example.test","admin_user":"site-admin","confirm_overwrite":true,"locale":"fr_FR","title":"Summer's blog"}`, true},
		{[]string{"wordpress", "versions", "7"}, "GET", "/api/v1/sites/7/wordpress-versions", "", false},
		{[]string{"wordpress", "status", "7"}, "GET", "/api/v1/sites/7/wordpress", "", false},
		{[]string{"wordpress", "update", "7", "--major", "--plugins", "--themes", "--yes"}, "POST", "/api/v1/sites/7/wordpress/update",
			`{"confirm":true,"core":"major","plugins":true,"themes":true}`, true},
		{[]string{"wordpress", "resume", "7", "--yes"}, "POST", "/api/v1/sites/7/wordpress-resume", "", true},
		{[]string{"wordpress", "staging", "create", "7", "stage.example.test", "--basic-auth", "--yes"}, "POST", "/api/v1/sites/7/wordpress/staging", `{"basic_auth":true,"confirm":true,"hostname":"stage.example.test"}`, true},
		{[]string{"wordpress", "staging", "push", "7", "database", "Live site", "--yes"}, "POST", "/api/v1/sites/7/wordpress/staging/push", `{"confirm":true,"name":"Live site","scope":"database"}`, true},
		{[]string{"wordpress", "staging", "delete", "7", "--yes"}, "POST", "/api/v1/sites/7/wordpress/staging/delete", `{"confirm":true}`, true},
		{[]string{"wordpress", "staging", "password", "7", "--yes"}, "POST", "/api/v1/sites/7/wordpress/staging/password", `{"confirm":true}`, false},
		{[]string{"wordpress", "password", "7", "--yes"}, "POST", "/api/v1/sites/7/wordpress-password", "", false},
	} {
		cmd, args, opts, err := parse(tc.args)
		if err != nil {
			t.Fatal(err)
		}
		op, err := cmd.operation(args, opts, func(bool) (string, error) {
			t.Fatal("WordPress commands should not read stdin")
			return "", nil
		})
		if err != nil || op.method != tc.method || op.path != tc.path || string(op.body) != tc.body || op.idempotent != tc.idempotent {
			t.Fatalf("unexpected operation for %v: %+v (%v)", tc.args, op, err)
		}
	}
}
