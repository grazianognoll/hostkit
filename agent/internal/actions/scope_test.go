package actions

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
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
	input := json.RawMessage(`{"tenant_linux_user":"t0000000000000001","password_hash":"some-hash"}`)
	tenant := filepath.Join(root, "t0000000000000001")
	if err := os.Symlink(other, tenant); err != nil {
		t.Fatal(err)
	}
	if _, err := executor.Execute(ActionRotateSFTPPassword, "t0000000000000001", input); err == nil {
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
	if _, err := executor.Execute(ActionRotateSFTPPassword, "t0000000000000001", input); err == nil {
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
		{ActionMysqlGrant, `{"db_name":"t0000000000000001_db","username":"other_user"}`, "tenant prefix"},
		{ActionMysqlRevoke, `{"db_name":"other_db","username":"t0000000000000001_user"}`, "tenant prefix"},
		{ActionMailcowEditMailbox, `{"domain":"example.test","mailbox":"a@other.test"}`, "tenant domain"},
		{ActionMailcowDeleteMailbox, `{"domain":"example.test","mailbox":"a@other.test@example.test"}`, "tenant domain"},
		{ActionMailcowSyncAliases, `{"domain":"example.test","aliases":[{"source":"@other.test"}]}`, "tenant domain"},
	} {
		t.Run(tc.action, func(t *testing.T) {
			if _, err := executor.Execute(tc.action, "t0000000000000001", json.RawMessage(tc.input)); err == nil || !strings.Contains(err.Error(), tc.reason) {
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
	for _, name := range []string{"t0000000000000001", "Tenant", "_tenant", "hostkit-encoded-54656e616e74"} {
		project := composeProject(name)
		if seen[project] {
			t.Fatalf("duplicate project %q", project)
		}
		seen[project] = true
	}
}

func TestTenantDeployChecksComposeAndProjectOwnership(t *testing.T) {
	root := t.TempDir()
	tenant := filepath.Join(root, "t0000000000000001")
	if err := os.Mkdir(tenant, 0o700); err != nil {
		t.Fatal(err)
	}
	composePath := filepath.Join(tenant, "compose.yml")
	if err := os.Symlink("../other-compose.yml", composePath); err != nil {
		t.Fatal(err)
	}
	executor := NewExecutor(NewRegistry(), root, nil)
	payload := json.RawMessage(`{"tenant_linux_user":"t0000000000000001","unix_uid":20000,"cpu_cores":1,"memory_mb":256,"pids_limit":128,"disk_limit_mb":10,"total_cpu_cores":8,"total_memory_mb":5120,"total_pids":1280,"runtime_slots":20,"runtime_services":1}`)
	if _, err := executor.Execute(ActionDeployTenantStack, "t0000000000000001", payload); err == nil || !strings.Contains(err.Error(), "regular file") {
		t.Fatalf("deploy used a symlinked compose file: %v", err)
	}
	if err := os.Remove(composePath); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(composePath, []byte(defaultComposeTemplate()), 0o600); err != nil {
		t.Fatal(err)
	}
	workingDir := filepath.Join(root, "other")
	running := false
	withdrewRoute := false
	manifestPath := "compose.yml"
	executor.host = fakeHost(func(_ context.Context, dir string, _ io.Reader, _ []string, name string, args ...string) ([]byte, error) {
		if name == "getent" {
			return fmt.Appendf(nil, "%s:x:20000:20000::%s:%s\n", isolationTenant, tenant, tenantShell), nil
		}
		if name != "docker" {
			t.Fatalf("unexpected command %s", name)
		}
		if args[0] == "ps" && args[1] == "-a" {
			return json.Marshal(workingDir)
		}
		bridge := siteNetworkName(isolationTenant, 14, "edge")
		if args[0] == "network" {
			switch args[1] {
			case "ls":
				return []byte("site-edge-ID"), nil
			case "inspect":
				return json.Marshal(siteBridge{ID: "site-edge-ID", Driver: "bridge", Labels: map[string]string{siteNetworkOwner: bridge}})
			}
		}
		if args[0] == "container" && args[1] == "inspect" {
			return json.Marshal(map[string]any{bridge: struct{}{}})
		}
		if args[0] == "compose" && dir == tenant && slices.Equal(args[1:7], []string{"--project-name", "t0000000000000001", "--env-file", os.DevNull, "-f", manifestPath}) {
			if slices.Contains(args, "ps") {
				return []byte(`[{"Service":"site-14-web","State":"running"}]`), nil
			}
			if slices.Contains(args, "stop") {
				withdrewRoute = true
			}
			return nil, nil
		}
		if args[0] == "ps" && slices.Contains(args, "label=com.docker.compose.project.working_dir="+tenant) {
			if running && !slices.Contains(args, "--all") {
				return []byte("container\n"), nil
			}
			return nil, nil
		}
		t.Fatalf("unexpected Docker arguments %v", args)
		return nil, nil
	})
	if _, err := executor.Execute(ActionDeployTenantStack, "t0000000000000001", payload); err == nil || !strings.Contains(err.Error(), "outside the tenant directory") {
		t.Fatalf("deploy accepted a foreign project: %v", err)
	}
	workingDir = tenant
	if _, err := executor.Execute(ActionSetContainerLimits, isolationTenant, payload); err == nil || !strings.Contains(err.Error(), "no running tenant containers") {
		t.Fatalf("no-op limit update succeeded: %v", err)
	}
	running = true
	output, err := executor.Execute(ActionDeployTenantStack, "t0000000000000001", payload)
	if err != nil || !strings.Contains(output, "stack deployed for t0000000000000001") {
		t.Fatalf("scoped deployment failed: %s, %v", output, err)
	}
	manifestPath = ".hostkit/site-14.yml"
	sitePayload := json.RawMessage(`{"tenant_linux_user":"t0000000000000001","unix_uid":20000,"cpu_cores":1,"memory_mb":256,"pids_limit":128,"disk_limit_mb":10,"total_cpu_cores":8,"total_memory_mb":5120,"total_pids":1280,"runtime_slots":20,"runtime_services":1,"sites":[{"id":14,"runtime":"static","domains":["example.test"]}]}`)
	if _, err := executor.Execute(ActionDeployTenantStack, isolationTenant, sitePayload); err != nil {
		t.Fatal(err)
	}
	manifest, err := os.ReadFile(filepath.Join(tenant, manifestPath))
	if err != nil || !strings.Contains(string(manifest), "Host(`example.test`)") {
		t.Fatalf("missing verified route: %s %v", manifest, err)
	}
	revoked := json.RawMessage(strings.ReplaceAll(string(sitePayload), `"domains":["example.test"]`, `"domains":[],"withdraw_routes":true`))
	if _, err := executor.Execute(ActionUpdateDomainRouting, isolationTenant, revoked); err != nil {
		t.Fatal(err)
	}
	if !withdrewRoute {
		t.Fatal("did not disable old routes before replacing the containers")
	}
	manifest, err = os.ReadFile(filepath.Join(tenant, manifestPath))
	if err != nil || strings.Contains(string(manifest), "traefik.") {
		t.Fatalf("revoked route remained: %s %v", manifest, err)
	}

}

func TestAliasSyncOnlyMutatesDeclaredDomain(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/get/domain/example.test":
			_ = json.NewEncoder(w).Encode(map[string]string{"domain_name": "example.test", "description": inventoryDomainMarker(isolationTenant, 1)})
		case "/get/alias/all/example.test":
			_, _ = io.WriteString(w, `[{"id":1,"address":"a@example.test"},{"id":2,"address":"a@other.test"},{"id":3,"address":"foreign@example.test"}]`)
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
	result, err := executor.Execute(ActionMailcowSyncAliases, "t0000000000000001", json.RawMessage(`{"domain":"example.test","domain_id":1,"aliases":[],"managed_aliases":{"a@example.test":1,"a@other.test":2}}`))
	if err != nil || result != `{"errors":null,"managed_aliases":{}}` {
		t.Fatalf("alias sync = %q, %v", result, err)
	}
}

func TestOverlappingDisplayNamesDoNotAuthorizeOtherTenantResources(t *testing.T) {
	ids := map[string]string{"foo": "t0000000000000001", "foo-bar": "t0000000000000002", "foo_bar": "t0000000000000003"}
	executor := NewExecutor(NewRegistry(), t.TempDir(), nil)
	executor.host = fakeHost(func(context.Context, string, io.Reader, []string, string, ...string) ([]byte, error) {
		t.Fatal("foreign request reached the host")
		return nil, nil
	})
	for name, id := range ids {
		if _, err := executor.Execute(ActionMysqlDropDatabase, name, json.RawMessage(`{"db_name":"foo_bar_db"}`)); err == nil {
			t.Fatalf("display name %s was accepted as a signed identity", name)
		}
		for otherName, otherID := range ids {
			if name == otherName {
				continue
			}
			for _, operation := range []struct{ action, field, value string }{
				{ActionMysqlDropDatabase, "db_name", otherID + "_db"},
				{ActionMysqlDropUser, "username", otherID + "_user"},
				{ActionDeleteLinuxUser, "tenant_linux_user", otherID},
				{ActionDeployTenantStack, "tenant_linux_user", otherID},
			} {
				payload, err := json.Marshal(map[string]string{operation.field: operation.value})
				if err != nil {
					t.Fatal(err)
				}
				if _, err := executor.Execute(operation.action, id, payload); err == nil {
					t.Errorf("%s was authorized for %s's %s", name, otherName, operation.action)
				}
			}
		}
	}
}
