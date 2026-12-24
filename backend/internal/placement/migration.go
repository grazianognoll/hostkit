package placement

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/emanuele/hostkit/backend/internal/storage/repository"
)

const TenantMigrationJob = "tenant_migration"

var (
	ErrMigrationActive     = errors.New("tenant already has an active migration")
	ErrTargetUnavailable   = errors.New("target node is draining, offline, or quarantined")
	ErrSameNode            = errors.New("tenant is already placed on the target node")
	ErrMigrationState      = errors.New("migration cannot move from its current state")
	ErrMigrationNotFound   = errors.New("migration not found")
	errMigrationJobPending = errors.New("migration job is still running")
)

var terminalMigration = map[string]bool{
	"completed": true, "rolled_back": true, "failed": true, "canceled": true,
}

var nextMigration = map[string]string{
	"planned":      "staging",
	"staging":      "syncing",
	"syncing":      "verifying",
	"verifying":    "cutting_over",
	"cutting_over": "completed",
	"rolling_back": "rolled_back",
}

func migrationAction(status string) string {
	switch status {
	case "staging":
		return "tenant_migration_stage"
	case "syncing":
		return "tenant_migration_sync"
	case "verifying":
		return "tenant_migration_verify"
	case "cutting_over":
		return "tenant_migration_cutover"
	case "rolling_back":
		return "tenant_migration_rollback"
	case "completed":
		return "tenant_migration_cleanup"
	default:
		return ""
	}
}

func targetEligible(node repository.Agent, now time.Time) bool {
	if node.State != "enabled" || node.Status == "inactive" {
		return false
	}
	if node.LastSeenAt != nil && !repository.HeartbeatFresh(node.LastSeenAt, now, heartbeatWindow) {
		return false
	}
	return true
}

func PlanMigration(ctx context.Context, store repository.Store, tenantID, targetNodeID, actorID int64, idempotencyKey string) (repository.TenantMigration, error) {
	if idempotencyKey != "" {
		if existing, err := store.Migrations().ByIdempotencyKey(ctx, idempotencyKey); err == nil {
			return existing, nil
		} else if !errors.Is(err, sql.ErrNoRows) {
			return repository.TenantMigration{}, err
		}
	}
	if _, err := store.Migrations().ActiveByTenantID(ctx, tenantID); err == nil {
		return repository.TenantMigration{}, ErrMigrationActive
	} else if !errors.Is(err, sql.ErrNoRows) {
		return repository.TenantMigration{}, err
	}
	tenant, err := store.Tenants().ByID(ctx, tenantID)
	if err != nil {
		return repository.TenantMigration{}, err
	}
	target, err := store.Agents().LockByID(ctx, targetNodeID)
	if err != nil {
		return repository.TenantMigration{}, ErrTargetUnavailable
	}
	if !targetEligible(target, time.Now()) {
		return repository.TenantMigration{}, ErrTargetUnavailable
	}
	placement, err := store.Placements().ByTenantID(ctx, tenantID)
	if errors.Is(err, sql.ErrNoRows) {
		placement = repository.TenantPlacement{TenantID: tenantID, Generation: 1, WebNodeID: tenant.AgentID}
	} else if err != nil {
		return repository.TenantMigration{}, err
	}
	if placement.WebNodeID != nil && *placement.WebNodeID == targetNodeID {
		return repository.TenantMigration{}, ErrSameNode
	}
	req := requestFromPlan(ctx, store, tenantID, &targetNodeID)
	ok, err := store.Agents().ReserveCapacity(ctx, target.ID, req.CPUMillicores, req.RAMMB, req.DiskMB, req.Tenants)
	if err != nil {
		return repository.TenantMigration{}, err
	}
	if !ok {
		return repository.TenantMigration{}, ErrNoCapacity
	}
	var actor *int64
	if actorID > 0 {
		actor = &actorID
	}
	var key *string
	if idempotencyKey != "" {
		key = &idempotencyKey
	}
	created, err := store.Migrations().Create(ctx, repository.TenantMigration{
		TenantID: tenantID, SourceNodeID: placement.WebNodeID, TargetNodeID: targetNodeID, Status: "planned",
		PlacementGeneration: placement.Generation, ReservedCPUMillicores: req.CPUMillicores, ReservedRAMMB: req.RAMMB,
		ReservedDiskMB: req.DiskMB, ReservedTenants: req.Tenants, ActorID: actor, IdempotencyKey: key,
	})
	if err != nil {
		_ = store.Agents().ReleaseCapacity(ctx, target.ID, req.CPUMillicores, req.RAMMB, req.DiskMB, req.Tenants)
		if strings.Contains(strings.ToLower(err.Error()), "unique") {
			return repository.TenantMigration{}, ErrMigrationActive
		}
		return repository.TenantMigration{}, err
	}
	return created, nil
}

func AdvanceMigration(ctx context.Context, store repository.Store, id int64, cutover bool) (repository.TenantMigration, error) {
	migration, err := store.Migrations().ByID(ctx, id)
	if err != nil {
		return repository.TenantMigration{}, ErrMigrationNotFound
	}
	if terminalMigration[migration.Status] {
		return migration, nil
	}
	if err := waitOrFailJob(ctx, store, &migration); err != nil {
		if errors.Is(err, errMigrationJobPending) {
			return store.Migrations().ByID(ctx, id)
		}
		return failMigration(ctx, store, migration, err.Error())
	}
	if migration.Status == "verifying" && !cutover {
		return migration, nil
	}
	next, ok := nextMigration[migration.Status]
	if !ok {
		return migration, ErrMigrationState
	}
	if next == "cutting_over" {
		if err := cutoverTenant(ctx, store, &migration); err != nil {
			return failMigration(ctx, store, migration, err.Error())
		}
	}
	migration.Status = next
	if next == "completed" || next == "rolled_back" {
		now := time.Now().UTC()
		migration.CompletedAt = &now
		migration.CurrentJobID = nil
		if next == "completed" {
			if err := releaseSourceReservation(ctx, store, migration); err != nil {
				return repository.TenantMigration{}, err
			}
			if err := enqueueMigrationJob(ctx, store, &migration, "tenant_migration_cleanup", migration.SourceNodeID); err != nil {
				return repository.TenantMigration{}, err
			}
		}
		return store.Migrations().Update(ctx, migration)
	}
	if err := enqueueMigrationJob(ctx, store, &migration, migrationAction(next), migrationDispatchNode(next, migration)); err != nil {
		return failMigration(ctx, store, migration, err.Error())
	}
	return store.Migrations().Update(ctx, migration)
}

func migrationDispatchNode(status string, migration repository.TenantMigration) *int64 {
	switch status {
	case "staging", "syncing":
		return migration.SourceNodeID
	case "rolling_back":
		id := migration.TargetNodeID
		return &id
	case "completed":
		return migration.SourceNodeID
	default:
		id := migration.TargetNodeID
		return &id
	}
}

func RollbackMigration(ctx context.Context, store repository.Store, id int64) (repository.TenantMigration, error) {
	migration, err := store.Migrations().ByID(ctx, id)
	if err != nil {
		return repository.TenantMigration{}, ErrMigrationNotFound
	}
	if terminalMigration[migration.Status] {
		return migration, nil
	}
	if migration.Status == "cutting_over" || migration.Status == "completed" {
		return migration, fmt.Errorf("%w: rollback after cutover requires a reverse migration", ErrMigrationState)
	}
	if migration.CurrentJobID != nil {
		if job, jobErr := store.Jobs().ByID(ctx, *migration.CurrentJobID); jobErr == nil && (job.Status == repository.JobPending || job.Status == repository.JobRunning) {
			_ = store.Jobs().ChangeJob(ctx, job, repository.JobCanceled, job.Payload)
		}
	}
	if err := store.Agents().ReleaseCapacity(ctx, migration.TargetNodeID, migration.ReservedCPUMillicores, migration.ReservedRAMMB, migration.ReservedDiskMB, migration.ReservedTenants); err != nil {
		return repository.TenantMigration{}, err
	}
	migration.Status = "rolling_back"
	if err := enqueueMigrationJob(ctx, store, &migration, "tenant_migration_rollback", migrationDispatchNode("rolling_back", migration)); err != nil {
		now := time.Now().UTC()
		migration.Status = "rolled_back"
		migration.CompletedAt = &now
		migration.CurrentJobID = nil
		migration.Error = err.Error()
		return store.Migrations().Update(ctx, migration)
	}
	return store.Migrations().Update(ctx, migration)
}

func CancelMigration(ctx context.Context, store repository.Store, id int64) (repository.TenantMigration, error) {
	migration, err := store.Migrations().ByID(ctx, id)
	if err != nil {
		return repository.TenantMigration{}, ErrMigrationNotFound
	}
	if terminalMigration[migration.Status] {
		return migration, nil
	}
	if migration.Status != "planned" && migration.Status != "staging" {
		return RollbackMigration(ctx, store, id)
	}
	if migration.CurrentJobID != nil {
		if job, jobErr := store.Jobs().ByID(ctx, *migration.CurrentJobID); jobErr == nil && job.Status == repository.JobPending {
			_ = store.Jobs().ChangeJob(ctx, job, repository.JobCanceled, job.Payload)
		}
	}
	if err := store.Agents().ReleaseCapacity(ctx, migration.TargetNodeID, migration.ReservedCPUMillicores, migration.ReservedRAMMB, migration.ReservedDiskMB, migration.ReservedTenants); err != nil {
		return repository.TenantMigration{}, err
	}
	now := time.Now().UTC()
	migration.Status = "canceled"
	migration.CompletedAt = &now
	migration.CurrentJobID = nil
	return store.Migrations().Update(ctx, migration)
}

func OnMigrationJob(ctx context.Context, store repository.Store, job repository.Job) error {
	if job.TenantID == nil || job.Type != TenantMigrationJob {
		return nil
	}
	migration, err := store.Migrations().ActiveByTenantID(ctx, *job.TenantID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if migration.CurrentJobID == nil || *migration.CurrentJobID != job.ID {
		return nil
	}
	if job.Status != repository.JobSucceeded {
		_, err = failMigration(ctx, store, migration, "migration job failed")
		return err
	}
	if migration.Status == "rolling_back" {
		now := time.Now().UTC()
		migration.Status = "rolled_back"
		migration.CompletedAt = &now
		migration.CurrentJobID = nil
		_, err = store.Migrations().Update(ctx, migration)
		return err
	}
	if migration.Status == "verifying" {
		migration.CurrentJobID = nil
		_, err = store.Migrations().Update(ctx, migration)
		return err
	}
	_, err = AdvanceMigration(ctx, store, migration.ID, migration.Status == "cutting_over")
	return err
}

func waitOrFailJob(ctx context.Context, store repository.Store, migration *repository.TenantMigration) error {
	if migration.CurrentJobID == nil {
		return nil
	}
	job, err := store.Jobs().ByID(ctx, *migration.CurrentJobID)
	if err != nil {
		return err
	}
	switch job.Status {
	case repository.JobSucceeded:
		migration.CurrentJobID = nil
		return nil
	case repository.JobFailed, repository.JobDead, repository.JobCanceled:
		return fmt.Errorf("migration job %d ended as %s", job.ID, job.Status)
	default:
		return errMigrationJobPending
	}
}

func enqueueMigrationJob(ctx context.Context, store repository.Store, migration *repository.TenantMigration, action string, nodeID *int64) error {
	if action == "" {
		return nil
	}
	tenant, err := store.Tenants().ByID(ctx, migration.TenantID)
	if err != nil {
		return err
	}
	databases := []map[string]string{}
	if rows, err := store.ManagedDatabases().ListByTenantID(ctx, tenant.ID); err == nil {
		for _, db := range rows {
			engine := db.Engine
			if engine == "" {
				engine = "mysql"
			}
			databases = append(databases, map[string]string{"engine": engine, "name": db.DBName})
		}
	}
	cronJobs := []map[string]any{}
	if rows, err := store.Cron().List(ctx, tenant.ID); err == nil {
		for _, job := range rows {
			cronJobs = append(cronJobs, map[string]any{
				"id": job.ID, "site_id": job.SiteID, "schedule": job.Schedule, "command": job.Command,
				"timezone": job.Timezone, "timeout_seconds": job.Timeout, "enabled": job.Enabled,
			})
		}
	}
	input, _ := json.Marshal(map[string]any{
		"tenant_linux_user": tenant.SystemID,
		"migration_id":      migration.ID,
		"source_node_id":    migration.SourceNodeID,
		"target_node_id":    migration.TargetNodeID,
		"generation":        migration.PlacementGeneration,
		"bundle_sha256":     migration.BundleSHA256,
		"databases":         databases,
		"cron_jobs":         cronJobs,
	})
	payload, _ := json.Marshal(map[string]any{"action": action, "input": json.RawMessage(input)})
	actor := int64(1)
	if migration.ActorID != nil {
		actor = *migration.ActorID
	}
	generation := migration.PlacementGeneration
	job, err := store.Jobs().Create(ctx, repository.Job{
		Type: TenantMigrationJob, ActorID: actor, TenantID: &migration.TenantID, Payload: string(payload),
		Status: repository.JobPending, MaxAttempts: 3, NodeID: nodeID, PlacementGeneration: &generation,
	})
	if err != nil {
		return err
	}
	migration.CurrentJobID = &job.ID
	return nil
}

func cutoverTenant(ctx context.Context, store repository.Store, migration *repository.TenantMigration) error {
	placement, err := store.Placements().ByTenantID(ctx, migration.TenantID)
	if errors.Is(err, sql.ErrNoRows) {
		placement = repository.TenantPlacement{TenantID: migration.TenantID, Generation: migration.PlacementGeneration, State: "active"}
	} else if err != nil {
		return err
	}
	id := migration.TargetNodeID
	placement.WebNodeID, placement.DBNodeID, placement.MailNodeID = &id, &id, &id
	placement.Generation = placement.Generation + 1
	placement.State = "active"
	if _, err := store.Placements().Upsert(ctx, placement); err != nil {
		return err
	}
	tenant, err := store.Tenants().ByID(ctx, migration.TenantID)
	if err != nil {
		return err
	}
	tenant.AgentID = &id
	if _, err := store.Tenants().Update(ctx, tenant); err != nil {
		return err
	}
	migration.PlacementGeneration = placement.Generation
	return nil
}

func restoreSourcePlacement(ctx context.Context, store repository.Store, migration repository.TenantMigration) error {
	placement, err := store.Placements().ByTenantID(ctx, migration.TenantID)
	if err != nil {
		return err
	}
	placement.WebNodeID, placement.DBNodeID, placement.MailNodeID = migration.SourceNodeID, migration.SourceNodeID, migration.SourceNodeID
	placement.Generation = placement.Generation + 1
	placement.State = "active"
	if _, err := store.Placements().Upsert(ctx, placement); err != nil {
		return err
	}
	tenant, err := store.Tenants().ByID(ctx, migration.TenantID)
	if err != nil {
		return err
	}
	tenant.AgentID = migration.SourceNodeID
	_, err = store.Tenants().Update(ctx, tenant)
	return err
}

func releaseSourceReservation(ctx context.Context, store repository.Store, migration repository.TenantMigration) error {
	if migration.SourceNodeID == nil {
		return nil
	}
	return store.Agents().ReleaseCapacity(ctx, *migration.SourceNodeID, migration.ReservedCPUMillicores, migration.ReservedRAMMB, migration.ReservedDiskMB, migration.ReservedTenants)
}

func failMigration(ctx context.Context, store repository.Store, migration repository.TenantMigration, detail string) (repository.TenantMigration, error) {
	if migration.Status == "cutting_over" {
		_ = restoreSourcePlacement(ctx, store, migration)
	}
	if !terminalMigration[migration.Status] && migration.Status != "completed" {
		_ = store.Agents().ReleaseCapacity(ctx, migration.TargetNodeID, migration.ReservedCPUMillicores, migration.ReservedRAMMB, migration.ReservedDiskMB, migration.ReservedTenants)
	}
	now := time.Now().UTC()
	migration.Status = "failed"
	migration.Error = detail
	migration.CompletedAt = &now
	migration.CurrentJobID = nil
	return store.Migrations().Update(ctx, migration)
}

func IsMigrationAction(action string) bool {
	return strings.HasPrefix(action, "tenant_migration_")
}
