package actions

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"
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

func TestTenantMigrationExportImportCutoverAndRollback(t *testing.T) {
	t.Setenv("AGENT_SIGNING_KEY", "migration-signing-key-for-tests")
	sourceRoot := t.TempDir()
	targetRoot := t.TempDir()
	tenant := "t0000000000000001"
	other := "t0000000000000002"
	writeTenantFile(t, sourceRoot, tenant, "public/www/index.html", "hello-source")
	writeTenantFile(t, sourceRoot, tenant, "compose.yml", "services: {}\n")
	writeTenantFile(t, sourceRoot, other, "public/www/secret.txt", "other-tenant")

	source := NewExecutor(NewRegistry(), sourceRoot, nil)
	target := NewExecutor(NewRegistry(), targetRoot, nil)
	payload, _ := json.Marshal(map[string]any{
		"tenant_linux_user": tenant, "migration_id": 11, "source_node_id": 1, "target_node_id": 2, "generation": 1,
		"cron_jobs": []map[string]any{{"id": 1, "schedule": "* * * * *", "command": "true"}},
	})
	staged, err := source.Execute(ActionTenantMigrationStage, tenant, payload)
	if err != nil {
		t.Fatal(err)
	}
	var stageResult migrationResult
	if err := json.Unmarshal([]byte(staged), &stageResult); err != nil || stageResult.BundleSHA256 == "" {
		t.Fatalf("stage result %s", staged)
	}

	bundlePath, sum, size, err := source.OpenMigrationBundle(tenant, 11)
	if err != nil || sum != stageResult.BundleSHA256 {
		t.Fatalf("bundle %s %v", sum, err)
	}
	file, err := os.Open(bundlePath)
	if err != nil {
		t.Fatal(err)
	}
	got, written, err := target.ReceiveMigrationBundle(tenant, 11, file, sum, size)
	_ = file.Close()
	if err != nil || got != sum || written != size {
		t.Fatalf("receive %s %d %v", got, written, err)
	}
	manifest, sig, err := source.ReadMigrationManifest(tenant, 11)
	if err != nil {
		t.Fatal(err)
	}
	if err := target.StoreInboundManifest(tenant, 11, manifest, sig); err != nil {
		t.Fatal(err)
	}

	syncPayload, _ := json.Marshal(map[string]any{
		"tenant_linux_user": tenant, "migration_id": 11, "target_node_id": 2, "generation": 1, "bundle_sha256": sum,
	})
	if _, err := target.Execute(ActionTenantMigrationSync, tenant, syncPayload); err != nil {
		t.Fatal(err)
	}
	if _, err := target.Execute(ActionTenantMigrationVerify, tenant, syncPayload); err != nil {
		t.Fatal(err)
	}
	if _, err := source.Execute(ActionTenantMigrationCutover, tenant, payload); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(filepath.Join(sourceRoot, tenant, ".hostkit-migration-freeze")); err != nil {
		t.Fatal("source was not frozen")
	}
	if _, err := target.Execute(ActionTenantMigrationCutover, tenant, payload); err != nil {
		t.Fatal(err)
	}
	body, err := os.ReadFile(filepath.Join(targetRoot, tenant, "public/www/index.html"))
	if err != nil || string(body) != "hello-source" {
		t.Fatalf("promoted file %q %v", body, err)
	}
	if _, err := os.Lstat(filepath.Join(targetRoot, other)); err == nil {
		t.Fatal("cross-tenant files appeared on the target")
	}

	if _, err := target.Execute(ActionTenantMigrationRollback, tenant, payload); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(filepath.Join(targetRoot, tenant, "public/www/index.html")); err == nil {
		t.Fatal("rollback left promoted target files")
	}
	if _, err := source.Execute(ActionTenantMigrationRollback, tenant, payload); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(filepath.Join(sourceRoot, tenant, ".hostkit-migration-freeze")); err == nil {
		t.Fatal("rollback left the source frozen")
	}
	live, err := os.ReadFile(filepath.Join(sourceRoot, tenant, "public/www/index.html"))
	if err != nil || string(live) != "hello-source" {
		t.Fatalf("source file after rollback %q %v", live, err)
	}
}

func TestTenantMigrationRejectsSymlinkAndTamperedChecksum(t *testing.T) {
	t.Setenv("AGENT_SIGNING_KEY", "migration-signing-key-for-tests")
	root := t.TempDir()
	tenant := "t0000000000000001"
	writeTenantFile(t, root, tenant, "ok.txt", "ok")
	if err := os.Symlink("/etc/passwd", filepath.Join(root, tenant, "escape")); err != nil {
		t.Fatal(err)
	}
	executor := NewExecutor(NewRegistry(), root, nil)
	payload, _ := json.Marshal(map[string]any{
		"tenant_linux_user": tenant, "migration_id": 4, "target_node_id": 2, "generation": 1,
	})
	if _, err := executor.Execute(ActionTenantMigrationStage, tenant, payload); err == nil {
		t.Fatal("expected symlink rejection")
	}

	_ = os.Remove(filepath.Join(root, tenant, "escape"))
	if _, err := executor.Execute(ActionTenantMigrationStage, tenant, payload); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(root, ".hostkit-migrations", tenant, "4")
	if err := os.WriteFile(filepath.Join(dir, migrationBundleName), []byte("tampered"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := executor.Execute(ActionTenantMigrationVerify, tenant, payload); err == nil {
		t.Fatal("expected tampered checksum rejection")
	}
}

func TestTransferTokenExpiryForgeryAndReplay(t *testing.T) {
	secret := "migration-signing-key-for-tests"
	claims := TransferClaims{
		MigrationID: 8, Tenant: "t0000000000000001", SourceNode: 1, TargetNode: 2,
		Direction: "export", Expires: time.Now().UTC().Add(time.Minute),
	}
	token, err := IssueTransferToken(secret, claims)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := VerifyTransferToken(secret, token, claims.Tenant, "export", 8, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	if _, err := VerifyTransferToken(secret, token, claims.Tenant, "export", 8, time.Now().UTC()); err == nil {
		t.Fatal("expected replay rejection")
	}
	forged := token[:len(token)-2] + "00"
	if _, err := PeekTransferToken(secret, forged, claims.Tenant, "export", 8, time.Now().UTC()); err == nil {
		t.Fatal("expected forged token rejection")
	}
	expired, err := IssueTransferToken(secret, TransferClaims{
		MigrationID: 8, Tenant: claims.Tenant, SourceNode: 1, TargetNode: 2,
		Direction: "import", Expires: time.Now().UTC().Add(-time.Minute), Nonce: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := PeekTransferToken(secret, expired, claims.Tenant, "import", 8, time.Now().UTC()); err == nil {
		t.Fatal("expected expired token rejection")
	}
	if _, err := PeekTransferToken(secret, token, "t0000000000000002", "export", 8, time.Now().UTC()); err == nil {
		t.Fatal("expected cross-tenant token rejection")
	}
}

func writeTenantFile(t *testing.T, root, tenant, rel, body string) {
	t.Helper()
	path := filepath.Join(root, tenant, rel)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}
