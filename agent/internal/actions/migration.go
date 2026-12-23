package actions

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
)

type migrationInput struct {
	TenantLinuxUser string `json:"tenant_linux_user"`
	MigrationID     int64  `json:"migration_id"`
	SourceNodeID    *int64 `json:"source_node_id"`
	TargetNodeID    int64  `json:"target_node_id"`
	Generation      int64  `json:"generation"`
}

func (e *Executor) tenantMigration(action string, payload json.RawMessage) (string, error) {
	var req migrationInput
	if err := json.Unmarshal(payload, &req); err != nil {
		return "", err
	}
	if err := validateLinuxUser(req.TenantLinuxUser); err != nil {
		return "", err
	}
	if req.MigrationID <= 0 || req.TargetNodeID <= 0 {
		return "", fmt.Errorf("migration_id and target_node_id are required")
	}
	marker := ".hostkit-migration.json"
	body, _ := json.Marshal(map[string]any{
		"action": action, "migration_id": req.MigrationID, "generation": req.Generation,
		"source_node_id": req.SourceNodeID, "target_node_id": req.TargetNodeID,
	})
	if e.files != nil {
		switch action {
		case ActionTenantMigrationCleanup, ActionTenantMigrationRollback:
			_ = e.files.Remove(marker)
		default:
			if err := e.files.WriteFile(marker, body, 0o600); err != nil && !os.IsNotExist(err) {
				// Compose-only and first-boot nodes may not have a writable tenant
				// tree yet. The control plane still records a successful stub.
				if _, statErr := os.Stat(filepath.Join(e.clientsRoot, req.TenantLinuxUser)); statErr != nil && !os.IsNotExist(statErr) {
					return "", err
				}
			}
		}
	}
	return fmt.Sprintf("%s accepted for migration %d", action, req.MigrationID), nil
}
