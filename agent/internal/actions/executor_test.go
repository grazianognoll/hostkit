package actions

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestUpdateDomainRoutingWritesManagedBlock(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	exec := NewExecutor(NewRegistry(), root, nil)

	payload, _ := json.Marshal(map[string]any{
		"tenant_linux_user": "client1",
		"domains":           []string{"example.com", "www.example.com"},
	})
	_, err := exec.Execute(ActionUpdateDomainRouting, payload)
	if err != nil {
		t.Fatalf("execute update_domain_routing: %v", err)
	}

	composePath := filepath.Join(root, "client1", "compose.yml")
	content, err := os.ReadFile(composePath)
	if err != nil {
		t.Fatalf("read compose: %v", err)
	}
	text := string(content)
	if !strings.Contains(text, "# HOSTKIT_MANAGED_DOMAINS_START") {
		t.Fatalf("managed start marker missing: %s", text)
	}
	if !strings.Contains(text, "Host(`example.com`)") {
		t.Fatalf("expected example.com rule, got: %s", text)
	}
}

func TestUpdateDomainRoutingRollsBackOnInvalidDomain(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	exec := NewExecutor(NewRegistry(), root, nil)

	composePath := filepath.Join(root, "client1", "compose.yml")
	if err := os.MkdirAll(filepath.Dir(composePath), 0o700); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	original := "services:\n  web:\n    image: nginx:alpine\n"
	if err := os.WriteFile(composePath, []byte(original), 0o600); err != nil {
		t.Fatalf("write original compose: %v", err)
	}

	payload, _ := json.Marshal(map[string]any{
		"tenant_linux_user": "client1",
		"domains":           []string{"bad\"domain.com"},
	})
	if _, err := exec.Execute(ActionUpdateDomainRouting, payload); err == nil {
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
