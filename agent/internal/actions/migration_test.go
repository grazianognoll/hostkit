package actions

import (
	"encoding/json"
	"testing"
)

func TestTenantMigrationActionsAreAllowlistedAndScoped(t *testing.T) {
	registry := NewRegistry()
	executor := NewExecutor(registry, t.TempDir(), nil)
	payload, _ := json.Marshal(map[string]any{
		"tenant_linux_user": "t0000000000000001", "migration_id": 9, "target_node_id": 2, "generation": 1,
	})
	for _, action := range []string{
		ActionTenantMigrationStage, ActionTenantMigrationSync, ActionTenantMigrationVerify,
		ActionTenantMigrationCutover, ActionTenantMigrationCleanup, ActionTenantMigrationRollback,
	} {
		if !registry.IsAllowed(action) {
			t.Fatalf("%s missing from allowlist", action)
		}
		if _, err := executor.Execute(action, "t0000000000000001", payload); err != nil {
			t.Fatalf("%s: %v", action, err)
		}
	}
	if _, err := executor.Execute(ActionTenantMigrationStage, "t0000000000000002", payload); err == nil {
		t.Fatal("expected tenant scope rejection")
	}
}
