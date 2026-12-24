package actions

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestInventoryScopesHostAndDockerReads(t *testing.T) {
	const tenant = "t0000000000000001"
	const other = "t0000000000000002"
	ctx := t.Context()
	t.Setenv("HOSTKIT_QUOTA_BACKEND", "none")
	t.Setenv("HOSTKIT_MYSQL_ADMIN_PASSWORD", "")
	t.Setenv("HOSTKIT_CUSTOMER_PG_PASSWORD", "")
	root := t.TempDir()
	home := filepath.Join(root, tenant)
	if err := os.Mkdir(home, 0755); err != nil {
		t.Fatal(err)
	}
	executor := NewExecutor(NewRegistry(), root, nil)
	container := strings.Repeat("a", 64)
	foreign := false
	calls := 0
	executor.host = fakeHost(func(_ context.Context, _ string, _ io.Reader, _ []string, name string, args ...string) ([]byte, error) {
		calls++
		command := name + " " + strings.Join(args, " ")
		switch {
		case command == "getent -- passwd "+tenant:
			return []byte(fmt.Sprintf("%s:x:20000:20000::%s:%s\n", tenant, home, tenantShell)), nil
		case command == "getent -- group "+tenant:
			return []byte(tenant + ":x:20000:\n"), nil
		case command == "id -Gn -- "+tenant:
			return []byte(tenant + " hostkit-sftp\n"), nil
		case name == "docker" && args[0] == "network" && args[1] == "ls":
			return nil, nil
		case name == "docker" && args[0] == "ps" && strings.Contains(command, "project="+tenant):
			if strings.Contains(command, ".Label ") {
				path := home
				if foreign {
					path = filepath.Join(root, other)
				}
				return json.Marshal(path)
			}
			if strings.Contains(command, "working_dir="+home) {
				return []byte(container), nil
			}
		case name == "docker" && args[0] == "inspect" && args[len(args)-2] == "--" && args[len(args)-1] == container:
			return json.Marshal(inventoryContainer{ID: container, Project: tenant, Home: home, Service: "site-1-web", Status: "running", Labels: map[string]string{
				"traefik.http.routers.site-1.rule": "Host(`example.test`)",
				"private.token":                    "must-not-appear",
			}})
		}
		t.Errorf("unexpected privileged command %s", command)
		return nil, fmt.Errorf("unexpected command")
	})
	request := func(user string) json.RawMessage {
		return json.RawMessage(fmt.Sprintf(`{"tenant_linux_user":%q,"unix_uid":20000}`, user))
	}
	if _, err := executor.ExecuteContext(ctx, ActionTenantInventory, tenant, request(other)); err == nil || calls != 0 {
		t.Fatalf("cross-tenant inventory reached host: %d calls, %v", calls, err)
	}
	if _, err := executor.ExecuteContext(ctx, ActionTenantInventory, "--root", request(tenant)); err == nil || calls != 0 {
		t.Fatalf("invalid tenant reached host: %d calls, %v", calls, err)
	}
	malicious := json.RawMessage(`{"tenant_linux_user":"t0000000000000001","unix_uid":20000,"domains":[{"name":"example.test","id":1,"mailboxes":["box@other.test"]}]}`)
	if _, err := executor.ExecuteContext(ctx, ActionTenantInventory, tenant, malicious); err == nil || calls != 0 {
		t.Fatalf("cross-domain mailbox reached host: %d calls, %v", calls, err)
	}
	data, err := executor.ExecuteContext(ctx, ActionTenantInventory, tenant, request(tenant))
	if err != nil || !strings.Contains(data, `"site-1-web:example.test":"present"`) || strings.Contains(data, "must-not-appear") {
		t.Fatalf("scoped inventory: %s %v", data, err)
	}
	foreign = true
	data, err = executor.ExecuteContext(ctx, ActionTenantInventory, tenant, request(tenant))
	if err != nil || !strings.Contains(data, `"containers":"probe unavailable"`) || strings.Contains(data, other) {
		t.Fatalf("foreign Compose project leaked: %s %v", data, err)
	}
}

func TestQuotaHardLimitParser(t *testing.T) {
	tests := []struct{ raw, mount, want string }{
		{"/srv/data 42 0 10240 0", "/srv/data", "10240"},
		{"/srv/data-other 42 0 10240 0", "/srv/data", ""},
		{"/srv/data 42 0 -1 0", "/srv/data", ""},
	}
	for _, tc := range tests {
		got, err := parseQuotaHardLimit([]byte(tc.raw), tc.mount)
		if got != tc.want || (err == nil) != (tc.want != "") {
			t.Errorf("%q => %q %v", tc.raw, got, err)
		}
	}
}
