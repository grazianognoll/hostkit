package actions

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"

	"gopkg.in/yaml.v3"
	"testing"
)

func TestUpdateDomainRoutingWritesManagedBlock(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	exec := NewExecutor(NewRegistry(), root, nil)

	payload, _ := json.Marshal(map[string]any{
		"tenant_linux_user": "t0000000000000001",
		"domains":           []string{"www.example.com", "example.com", "example.com"},
	})
	_, err := exec.Execute(ActionUpdateDomainRouting, "t0000000000000001", payload)
	if err != nil {
		t.Fatalf("execute update_domain_routing: %v", err)
	}

	composePath := filepath.Join(root, "t0000000000000001", "compose.yml")
	content, err := os.ReadFile(composePath)
	if err != nil {
		t.Fatalf("read compose: %v", err)
	}
	var got map[string]any
	if err := yaml.Unmarshal(content, &got); err != nil {
		t.Fatal(err)
	}
	want := map[string]any{
		"services":          map[string]any{"web": map[string]any{"image": "nginxinc/nginx-unprivileged:alpine"}},
		"x-hostkit-domains": map[string]any{"rules": []any{"Host(`example.com`)", "Host(`www.example.com`)"}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("compose = %#v, want %#v", got, want)
	}

}

func TestUpdateDomainRoutingRollsBackOnInvalidDomain(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	exec := NewExecutor(NewRegistry(), root, nil)

	composePath := filepath.Join(root, "t0000000000000001", "compose.yml")
	if err := os.MkdirAll(filepath.Dir(composePath), 0o700); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	original := "services:\n  web:\n    image: nginx:alpine\n"
	if err := os.WriteFile(composePath, []byte(original), 0o600); err != nil {
		t.Fatalf("write original compose: %v", err)
	}

	payload, _ := json.Marshal(map[string]any{
		"tenant_linux_user": "t0000000000000001",
		"domains":           []string{"bad\"domain.com"},
	})
	if _, err := exec.Execute(ActionUpdateDomainRouting, "t0000000000000001", payload); err == nil {
		t.Fatal("expected error for invalid domain")
	}
	after, err := os.ReadFile(composePath)
	if err != nil {
		t.Fatalf("read compose after failure: %v", err)
	}
	if string(after) != original {
		t.Fatalf("expected rollback to original content, got: %s", string(after))
	}
}

func TestValidateHostname(t *testing.T) {
	label := strings.Repeat("a", 63)
	for _, host := range []string{"example.com", "1.xn--bcher-kva.example", label + "." + label + "." + label + "." + strings.Repeat("b", 61)} {
		if err := validateHostname(host); err != nil {
			t.Errorf("valid hostname %q: %v", host, err)
		}
	}
	for _, host := range []string{
		"", "localhost", "Example.com", "*.example.com", "a..com", "-a.com", "a-.com", "a.com.",
		"a.com\nextra", "a.com\r", "a.com ", "a.com:80", "a'.com", "a\".com", "a{.com", "a\x00.com", "é.com",
		strings.Repeat("a", 64) + ".com", label + "." + label + "." + label + "." + strings.Repeat("b", 62),
	} {
		if _, err := renderComposeWithDomains(defaultComposeTemplate(), []string{host}); err == nil {
			t.Errorf("compose accepted hostname %q", host)
		}
	}
}

func TestRenderComposeReplacesExistingExtensions(t *testing.T) {
	original := defaultComposeTemplate() + "# HOSTKIT_MANAGED_DOMAINS_START\nx-hostkit-domains:\n  rules: [old]\n# HOSTKIT_MANAGED_DOMAINS_END\nx-hostkit-resources:\n  cpu_cores: 1\n"
	content, err := renderComposeWithDomains(original, nil)
	if err != nil {
		t.Fatal(err)
	}
	content, err = renderComposeExtension(content, "x-hostkit-resources", map[string]int{"cpu_cores": 2, "memory_mb": 512})
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	if err := yaml.Unmarshal([]byte(content), &got); err != nil {
		t.Fatal(err)
	}
	want := map[string]any{
		"services":            map[string]any{"web": map[string]any{"image": "nginxinc/nginx-unprivileged:alpine"}},
		"x-hostkit-domains":   map[string]any{"rules": []any{}},
		"x-hostkit-resources": map[string]any{"cpu_cores": 2, "memory_mb": 512},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("compose = %#v, want %#v", got, want)
	}
}

func TestValidateComposeTenantPath(t *testing.T) {
	for _, user := range []string{"../client", "/client", "client\nroot", "client:name", "client name", ""} {
		if err := validateLinuxUser(user); err == nil {
			t.Errorf("accepted invalid tenant path segment %q", user)
		}
	}
	if err := validateLinuxUser("t0000000000000001"); err != nil {
		t.Fatal(err)
	}
}

func TestValidateMailHostname(t *testing.T) {
	for _, address := range []string{"@example.com", "user@xn--bcher-kva.example"} {
		if err := validateMailHostname(address); err != nil {
			t.Errorf("%q: %v", address, err)
		}
	}
	for _, address := range []string{"user", "user@EXAMPLE.com", "user@localhost", "user@example.com\n", "user@*.example.com"} {
		if err := validateMailHostname(address); err == nil {
			t.Errorf("accepted invalid mail address %q", address)
		}
	}
}
