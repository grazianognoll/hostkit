package jobs

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/emanuele/hostkit/backend/internal/agentclient"
	"github.com/emanuele/hostkit/backend/internal/storage/repository"
)

type mysqlQuotaGrant struct {
	Username  string `json:"username"`
	Privilege string `json:"privilege"`
}

func databaseOverQuota(usage, limit int64, locked bool, resumePercent int) bool {
	if limit <= 0 {
		return false
	}
	if !locked {
		return usage > limit
	}
	// Split the multiplication so the comparison cannot overflow.
	resume := (limit/100)*int64(resumePercent) + ((limit%100)*int64(resumePercent)+99)/100
	return usage >= resume
}

func (w *Worker) RunDatabaseUsage(ctx context.Context, interval time.Duration, resumePercent int) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			w.measureDatabases(ctx, resumePercent)
		}
	}
}

func (w *Worker) measureDatabases(ctx context.Context, resumePercent int) {
	tenants, err := w.store.Tenants().List(ctx)
	if err != nil {
		w.logger.Warn("list tenants for database usage failed", "error", err)
		return
	}
	for _, tenant := range tenants {
		if ctx.Err() != nil {
			return
		}
		if tenant.Status != "active" {
			continue
		}
		client, err := agentclient.ForTenant(ctx, w.store, w.defaultAgent, tenant)
		if err != nil {
			w.logger.Warn("resolve database usage agent failed", "tenant_id", tenant.ID, "error", err)
			continue
		}
		dbs, err := w.store.ManagedDatabases().ListByTenantID(ctx, tenant.ID)
		if err != nil {
			w.logger.Warn("list databases for usage failed", "tenant_id", tenant.ID, "error", err)
			continue
		}
		for _, db := range dbs {
			if db.Status != "active" && db.Status != "over_quota" {
				continue
			}
			if err := w.measureDatabase(ctx, client, tenant, db, resumePercent); err != nil {
				w.logger.Warn("database usage reconciliation failed", "database_id", db.ID, "error", err)
			}
		}
	}
}

func (w *Worker) measureDatabase(ctx context.Context, client *agentclient.Client, tenant repository.Tenant, db repository.ManagedDatabase, resumePercent int) error {
	measurement, err := executeDatabaseReconcile(ctx, client, tenant.SystemID, db.Engine+"_database_usage", map[string]any{"db_name": db.DBName})
	if err != nil {
		return err
	}
	var usage struct {
		Bytes *int64 `json:"usage_bytes"`
	}
	if err := json.Unmarshal([]byte(measurement), &usage); err != nil || usage.Bytes == nil || *usage.Bytes < 0 {
		return fmt.Errorf("invalid database size from agent")
	}
	var quotaErr error
	err = w.store.WithDatabaseTransaction(ctx, tenant.ID, func(ctx context.Context) error {
		current, err := w.store.ManagedDatabases().ByID(ctx, db.ID)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if current.TenantID != tenant.ID || current.DBName != db.DBName || current.Engine != db.Engine ||
			(current.Status != "active" && current.Status != "over_quota") {
			return nil
		}
		current.UsageBytes = *usage.Bytes
		if current.Engine == "mysql" {
			if err := w.reconcileMySQLQuota(ctx, client, tenant, &current, resumePercent); err != nil {
				quotaErr = err
			}
		}
		_, err = w.store.ManagedDatabases().Update(ctx, current)
		return err
	})
	return errors.Join(err, quotaErr)
}

func (w *Worker) reconcileMySQLQuota(ctx context.Context, client *agentclient.Client, tenant repository.Tenant, db *repository.ManagedDatabase, resumePercent int) error {
	if db.SizeLimitMB > (1<<63-1)/(1024*1024) {
		return fmt.Errorf("database size limit exceeds representable range")
	}
	limit := int64(db.SizeLimitMB) * 1024 * 1024
	wasLocked := db.Status == "over_quota"
	locked := databaseOverQuota(db.UsageBytes, limit, wasLocked, resumePercent)
	if !locked && !wasLocked {
		return nil
	}
	op, err := w.store.DatabaseOperation(ctx, "database", tenant.ID, db.ID)
	if err != nil {
		return err
	}
	var desired []mysqlQuotaGrant
	if locked {
		// Commit the lock intent even if SQL fails so new grants fail closed.
		db.Status = "over_quota"
	} else {
		grants, err := w.store.ManagedDatabaseGrants().ListByDatabaseID(ctx, db.ID)
		if err != nil {
			return err
		}
		for _, grant := range grants {
			op, err := w.store.DatabaseOperation(ctx, "grant", tenant.ID, grant.ID)
			if err != nil {
				return err
			}
			if op.Status != "active" {
				continue
			}
			user, err := w.store.ManagedDatabaseUsers().ByID(ctx, grant.UserID)
			if err != nil || user.TenantID != tenant.ID || user.Engine != "mysql" {
				return fmt.Errorf("quota grant outside database scope")
			}
			desired = append(desired, mysqlQuotaGrant{user.Username, grant.Privilege})
		}
	}
	_, callErr := executeDatabaseReconcile(ctx, client, tenant.SystemID, "mysql_apply_quota", map[string]any{
		"db_name": db.DBName, "over_quota": locked, "grants": desired, "disconnect": locked && (!wasLocked || op.LastError != ""),
	})
	op.LastError = ""
	if callErr != nil {
		op.LastError = "Database quota permissions have not been confirmed. HostKit will retry."
	}
	if err := w.store.SetDatabaseOperation(ctx, "database", tenant.ID, db.ID, op); err != nil {
		return errors.Join(callErr, err)
	}
	if callErr == nil && !locked {
		db.Status = "active"
	}
	return callErr
}

func executeDatabaseReconcile(ctx context.Context, client *agentclient.Client, tenant, action string, input map[string]any) (string, error) {
	raw, err := json.Marshal(input)
	if err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(ctx, 35*time.Second)
	defer cancel()
	result, err := client.Execute(ctx, agentclient.ExecuteRequest{Action: action, Tenant: tenant, Payload: raw})
	if err != nil {
		return "", err
	}
	if result.Status != "ok" {
		return "", fmt.Errorf("agent did not confirm %s", action)
	}
	return result.Output, nil
}
