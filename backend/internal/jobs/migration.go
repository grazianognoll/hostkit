package jobs

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"time"

	"github.com/emanuele/hostkit/backend/internal/agentclient"
	"github.com/emanuele/hostkit/backend/internal/placement"
	"github.com/emanuele/hostkit/backend/internal/storage/repository"
)

const migrationCallTimeout = 30 * time.Minute

func isTenantMigrationAction(action string) bool {
	return placement.IsMigrationAction(action)
}

func (w *Worker) runTenantMigration(ctx context.Context, job repository.Job, tenant repository.Tenant, payload JobPayload) error {
	if job.TenantID == nil {
		return w.finish(ctx, job, repository.JobFailed, "migration job requires a tenant")
	}
	migration, err := w.store.Migrations().ActiveByTenantID(ctx, tenant.ID)
	if err != nil {
		return w.finish(ctx, job, repository.JobFailed, "active migration not found")
	}
	callCtx, cancel := context.WithTimeout(ctx, migrationCallTimeout)
	defer cancel()

	input, _, err := payload.openSecrets(w.secrets, job.TenantID)
	if err != nil {
		return w.finish(ctx, job, repository.JobFailed, "unable to decrypt job payload")
	}

	switch payload.Action {
	case "tenant_migration_sync":
		if err := w.transferMigrationBundle(callCtx, tenant, migration); err != nil {
			_, failErr := w.handleFailure(ctx, job, err.Error())
			return failErr
		}
		if err := w.executeMigrationAction(callCtx, job, tenant, migration, payload.Action, input, &migration.TargetNodeID); err != nil {
			_, failErr := w.handleFailure(ctx, job, err.Error())
			return failErr
		}
	case "tenant_migration_cutover":
		if migration.SourceNodeID != nil {
			if err := w.executeMigrationAction(callCtx, job, tenant, migration, payload.Action, input, migration.SourceNodeID); err != nil {
				_, failErr := w.handleFailure(ctx, job, err.Error())
				return failErr
			}
		} else if err := w.executeMigrationAction(callCtx, job, tenant, migration, payload.Action, input, nil); err != nil {
			_, failErr := w.handleFailure(ctx, job, err.Error())
			return failErr
		}
		if err := w.executeMigrationAction(callCtx, job, tenant, migration, payload.Action, input, &migration.TargetNodeID); err != nil {
			_ = w.executeMigrationAction(callCtx, job, tenant, migration, "tenant_migration_rollback", input, migration.SourceNodeID)
			_ = w.executeMigrationAction(callCtx, job, tenant, migration, "tenant_migration_rollback", input, &migration.TargetNodeID)
			_, failErr := w.handleFailure(ctx, job, err.Error())
			return failErr
		}
	case "tenant_migration_rollback":
		_ = w.executeMigrationAction(callCtx, job, tenant, migration, payload.Action, input, &migration.TargetNodeID)
		if err := w.executeMigrationAction(callCtx, job, tenant, migration, payload.Action, input, migration.SourceNodeID); err != nil {
			_, failErr := w.handleFailure(ctx, job, err.Error())
			return failErr
		}
	default:
		nodeID := job.NodeID
		if err := w.executeMigrationAction(callCtx, job, tenant, migration, payload.Action, input, nodeID); err != nil {
			_, failErr := w.handleFailure(ctx, job, err.Error())
			return failErr
		}
	}

	outputRaw, _ := json.Marshal(map[string]string{"result": "ok"})
	return w.finish(ctx, job, repository.JobSucceeded, string(outputRaw))
}

func (w *Worker) executeMigrationAction(ctx context.Context, job repository.Job, tenant repository.Tenant, migration repository.TenantMigration, action string, input json.RawMessage, nodeID *int64) error {
	client, err := w.migrationClient(ctx, tenant, job, nodeID)
	if err != nil {
		return err
	}
	result, err := client.Execute(ctx, agentclient.ExecuteRequest{
		Action: action, Tenant: tenant.SystemID, JobID: job.ID, Payload: input,
	})
	if err != nil {
		return err
	}
	if result.Status != "ok" {
		return fmt.Errorf("agent did not confirm the operation")
	}
	if action == "tenant_migration_stage" || action == "tenant_migration_sync" || action == "tenant_migration_verify" {
		var parsed struct {
			BundleSHA256 string `json:"bundle_sha256"`
			BundleBytes  int64  `json:"bundle_bytes"`
		}
		if json.Unmarshal([]byte(result.Output), &parsed) == nil && parsed.BundleSHA256 != "" {
			migration.BundleSHA256 = parsed.BundleSHA256
			migration.BundleBytes = parsed.BundleBytes
			_, _ = w.store.Migrations().Update(ctx, migration)
		}
	}
	return nil
}

func (w *Worker) transferMigrationBundle(ctx context.Context, tenant repository.Tenant, migration repository.TenantMigration) error {
	source, err := w.migrationClient(ctx, tenant, repository.Job{PlacementGeneration: &migration.PlacementGeneration}, migration.SourceNodeID)
	if err != nil {
		return err
	}
	targetID := migration.TargetNodeID
	target, err := w.migrationClient(ctx, tenant, repository.Job{PlacementGeneration: &migration.PlacementGeneration}, &targetID)
	if err != nil {
		return err
	}
	sourceNode := int64(0)
	if migration.SourceNodeID != nil {
		sourceNode = *migration.SourceNodeID
	}
	secret := placement.TransferSecret()
	exportToken, err := placement.IssueTransferToken(secret, placement.TransferClaims{
		MigrationID: migration.ID, Tenant: tenant.SystemID, SourceNode: sourceNode, TargetNode: migration.TargetNodeID, Direction: "export",
	})
	if err != nil {
		return err
	}
	importToken, err := placement.IssueTransferToken(secret, placement.TransferClaims{
		MigrationID: migration.ID, Tenant: tenant.SystemID, SourceNode: sourceNode, TargetNode: migration.TargetNodeID, Direction: "import",
	})
	if err != nil {
		return err
	}
	manifest, err := source.FetchMigrationManifest(ctx, tenant.SystemID, migration.ID, exportToken)
	if err != nil {
		return err
	}
	if err := target.AcceptMigrationManifest(ctx, tenant.SystemID, migration.ID, importToken, manifest); err != nil {
		return err
	}
	body, checksum, size, err := source.ExportMigrationBundle(ctx, tenant.SystemID, migration.ID, exportToken)
	if err != nil {
		return err
	}
	defer body.Close()
	hasher := sha256.New()
	reader := io.TeeReader(body, hasher)
	if _, err := target.ImportMigrationBundle(ctx, tenant.SystemID, migration.ID, importToken, checksum, size, reader); err != nil {
		return err
	}
	if hex.EncodeToString(hasher.Sum(nil)) != checksum {
		return fmt.Errorf("transferred bundle checksum mismatch")
	}
	if migration.BundleSHA256 != "" && migration.BundleSHA256 != checksum {
		return fmt.Errorf("staged bundle checksum mismatch")
	}
	migration.BundleSHA256 = checksum
	migration.BundleBytes = size
	_, err = w.store.Migrations().Update(ctx, migration)
	return err
}

func (w *Worker) migrationClient(ctx context.Context, tenant repository.Tenant, job repository.Job, nodeID *int64) (*agentclient.Client, error) {
	if nodeID != nil {
		routed := job
		routed.NodeID = nodeID
		return agentclient.ForJob(ctx, w.store, w.defaultAgent, tenant, routed)
	}
	return agentclient.ForTenant(ctx, w.store, w.defaultAgent, tenant)
}
