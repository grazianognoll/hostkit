package actions

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/emanuele/hostkit/agent/internal/mailcow"
)

func TestTenantFileSymlinkEscape(t *testing.T) {
	root := t.TempDir()
	other := filepath.Join(root, "other")
	if err := os.MkdirAll(filepath.Join(other, ".hostkit"), 0o700); err != nil {
		t.Fatal(err)
	}
	executor := NewExecutor(NewRegistry(), root, nil)
	input := json.RawMessage(`{"tenant_linux_user":"tenant","password_hash":"some-hash"}`)
	tenant := filepath.Join(root, "tenant")
	if err := os.Symlink(other, tenant); err != nil {
		t.Fatal(err)
	}
	if _, err := executor.Execute(ActionRotateSFTPPassword, "tenant", input); err == nil {
		t.Fatal("tenant root symlink accepted")
	}
	if err := os.Remove(tenant); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(tenant, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(other, ".hostkit"), filepath.Join(tenant, ".hostkit")); err != nil {
		t.Fatal(err)
	}
	if _, err := executor.Execute(ActionRotateSFTPPassword, "tenant", input); err == nil {
		t.Fatal("nested symlink accepted")
	}
	if _, err := os.Stat(filepath.Join(other, ".hostkit", "sftp_password_hash")); !os.IsNotExist(err) {
		t.Fatalf("other tenant touched: %v", err)
	}
}

func TestResourceScopes(t *testing.T) {
	executor := NewExecutor(NewRegistry(), t.TempDir(), nil)
	for _, tc := range []struct{ action, input, reason string }{
		{ActionMysqlDropDatabase, `{"db_name":"other_db"}`, "tenant prefix"},
		{ActionMysqlDropUser, `{"username":"tes_tenant_user"}`, "tenant prefix"},
		{ActionMysqlGrant, `{"db_name":"test_tenant_db","username":"other_user"}`, "tenant prefix"},
		{ActionMysqlRevoke, `{"db_name":"other_db","username":"test_tenant_user"}`, "tenant prefix"},
		{ActionMailcowEditMailbox, `{"domain":"example.test","mailbox":"a@other.test"}`, "tenant domain"},
		{ActionMailcowDeleteMailbox, `{"domain":"example.test","mailbox":"a@other.test@example.test"}`, "tenant domain"},
		{ActionMailcowSyncAliases, `{"domain":"example.test","aliases":[{"source":"@other.test"}]}`, "tenant domain"},
	} {
		t.Run(tc.action, func(t *testing.T) {
			if _, err := executor.Execute(tc.action, "test-tenant", json.RawMessage(tc.input)); err == nil || !strings.Contains(err.Error(), tc.reason) {
				t.Fatalf("expected scope rejection, got %v", err)
			}
		})
	}
	if err := validateMailScope(ActionMailcowSyncAliases, json.RawMessage(`{"domain":"example.test","aliases":[{"source":"@example.test","destination":"external@other.test"}]}`)); err != nil {
		t.Fatal(err)
	}
}

func TestComposeProjectsAreDistinct(t *testing.T) {
	seen := make(map[string]bool)
	for _, name := range []string{"tenant", "Tenant", "_tenant", "hostkit-encoded-54656e616e74"} {
		project := composeProject(name)
		if seen[project] {
			t.Fatalf("duplicate project %q", project)
		}
		seen[project] = true
	}
}

func TestTenantDeployChecksComposeAndProjectOwnership(t *testing.T) {
	root := t.TempDir()
	tenant := filepath.Join(root, "tenant")
	if err := os.Mkdir(tenant, 0o700); err != nil {
		t.Fatal(err)
	}
	composePath := filepath.Join(tenant, "compose.yml")
	if err := os.Symlink("../other-compose.yml", composePath); err != nil {
		t.Fatal(err)
	}
	executor := NewExecutor(NewRegistry(), root, nil)
	payload := json.RawMessage(`{"tenant_linux_user":"tenant"}`)
	if _, err := executor.Execute(ActionDeployTenantStack, "tenant", payload); err == nil || !strings.Contains(err.Error(), "regular file") {
		t.Fatalf("deploy used a symlinked compose file: %v", err)
	}
	if err := os.Remove(composePath); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(composePath, []byte(defaultComposeTemplate()), 0o600); err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	t.Setenv("PATH", bin)
	t.Setenv("HOSTKIT_TEST_TENANT_DIR", tenant)
	script := `#!/bin/sh
if [ "$1" = ps ] && [ "$2" = -a ]; then
  printf '"%s"\n' "$HOSTKIT_TEST_WORKING_DIR"
elif [ "$1" = compose ]; then
  [ "$PWD" = "$HOSTKIT_TEST_TENANT_DIR" ] &&
  [ "$2" = --project-name ] && [ "$3" = tenant ] &&
  [ "$4" = --env-file ] && [ "$5" = /dev/null ] &&
  [ "$6" = -f ] && [ "$7" = compose.yml ]
elif [ "$1" = ps ]; then
  [ "$2" = --filter ] && [ "$3" = label=com.docker.compose.project=tenant ] &&
  [ "$4" = --filter ] && [ "$5" = "label=com.docker.compose.project.working_dir=$HOSTKIT_TEST_TENANT_DIR" ]
else
  exit 1
fi
`
	if err := os.WriteFile(filepath.Join(bin, "docker"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOSTKIT_TEST_WORKING_DIR", filepath.Join(root, "other"))
	if _, err := executor.Execute(ActionDeployTenantStack, "tenant", payload); err == nil || !strings.Contains(err.Error(), "outside the tenant directory") {
		t.Fatalf("deploy accepted a foreign project: %v", err)
	}
	t.Setenv("HOSTKIT_TEST_WORKING_DIR", tenant)
	output, err := executor.Execute(ActionDeployTenantStack, "tenant", payload)
	if err != nil || !strings.Contains(output, "stack deployed for tenant") {
		t.Fatalf("scoped deployment failed: %s, %v", output, err)
	}
}

func TestAliasSyncOnlyMutatesDeclaredDomain(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/get/alias/all/example.test":
			_, _ = io.WriteString(w, `[{"id":1,"address":"a@example.test"},{"id":2,"address":"a@other.test"}]`)
		case "/delete/alias":
			var ids []string
			if err := json.NewDecoder(r.Body).Decode(&ids); err != nil || len(ids) != 1 || ids[0] != "1" {
				t.Errorf("unexpected aliases to delete: %v, %v", ids, err)
			}
			_, _ = io.WriteString(w, `[{"type":"success"}]`)
		default:
			t.Errorf("unexpected route %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()
	executor := NewExecutor(NewRegistry(), t.TempDir(), mailcow.NewClient(server.URL, "test-key"))
	result, err := executor.Execute(ActionMailcowSyncAliases, "tenant", json.RawMessage(`{"domain":"example.test","aliases":[]}`))
	if err != nil || !strings.Contains(result, "1 deleted") {
		t.Fatalf("alias sync = %q, %v", result, err)
	}
}
