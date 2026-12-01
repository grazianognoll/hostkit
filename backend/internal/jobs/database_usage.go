package jobs

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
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
		if tenant.Status != "active" && tenant.Status != "suspended" {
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
			if tenant.Status == "suspended" && db.Engine != "postgres" {
				continue
			}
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
	var quotaErr error
	err := w.store.WithDatabaseTransaction(ctx, tenant.ID, func(ctx context.Context) error {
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
		current.UsageBytes = *usage.Bytes
		switch current.Engine {
		case "mysql", "postgres":
			quotaErr = w.reconcileDatabaseQuota(ctx, client, tenant, &current, resumePercent)
		}
		_, err = w.store.ManagedDatabases().Update(ctx, current)
		return err
	})
	return errors.Join(err, quotaErr)
}

func (w *Worker) databaseQuotaDecision(ctx context.Context, db repository.ManagedDatabase, resumePercent int) (bool, int, error) {
	limits, err := repository.EffectiveLimits(ctx, w.store, db.TenantID)
	if err != nil {
		return false, 0, err
	}
	sizeMB := min(db.SizeLimitMB, int(limits["max_database_size_mb"]))
	limit := int64(sizeMB) * 1024 * 1024
	wasLocked := db.Status == "over_quota"
	locked := databaseOverQuota(db.UsageBytes, limit, wasLocked, resumePercent)
	if db.Engine == "postgres" && wasLocked && sizeMB > db.QuotaBlockLimitMB && db.UsageBytes <= limit {
		locked = false
	}
	return locked, sizeMB, nil
}

func (w *Worker) reconcileDatabaseQuota(ctx context.Context, client *agentclient.Client, tenant repository.Tenant, db *repository.ManagedDatabase, resumePercent int) error {
	locked, sizeMB, err := w.databaseQuotaDecision(ctx, *db, resumePercent)
	if err != nil {
		return err
	}
	wasLocked := db.Status == "over_quota"
	if db.Engine == "postgres" && !locked && wasLocked {
		if err := w.closeRecoveredCleanup(ctx, *db); err != nil {
			return err
		}
	}
	if db.Engine == "mysql" && !locked && !wasLocked {
		return nil
	}
	op, err := w.store.DatabaseOperation(ctx, "database", tenant.ID, db.ID)
	if err != nil {
		return err
	}
	var desired []mysqlQuotaGrant
	var roles []string
	if locked {
		// Commit the lock intent even if SQL fails so new grants fail closed.
		db.Status = "over_quota"
		if db.Engine == "postgres" {
			db.QuotaBlockLimitMB = sizeMB
		}
	} else {
		grants, err := w.store.ManagedDatabaseGrants().ListByDatabaseID(ctx, db.ID)
		if err != nil {
			return err
		}
		for _, grant := range grants {
			if grant.Status != "active" {
				continue
			}
			user, err := w.store.ManagedDatabaseUsers().ByID(ctx, grant.UserID)
			if err != nil || user.TenantID != tenant.ID || user.Engine != db.Engine {
				return fmt.Errorf("quota grant outside database scope")
			}
			if db.Engine == "postgres" {
				roles = append(roles, user.Username)
			} else {
				desired = append(desired, mysqlQuotaGrant{user.Username, grant.Privilege})
			}
		}
	}
	input := map[string]any{"db_name": db.DBName, "over_quota": locked}
	if db.Engine == "postgres" {
		sort.Strings(roles)
		input["roles"], input["restore"] = roles, wasLocked && !locked
	} else {
		input["grants"], input["disconnect"] = desired, locked && (!wasLocked || op.LastError != "")
	}
	_, callErr := executeDatabaseReconcile(ctx, client, tenant.SystemID, db.Engine+"_apply_quota", input)
	op.LastError = ""
	if callErr != nil {
		op.LastError = "Database quota permissions have not been confirmed. HostKit will retry."
	}
	if err := w.store.SetDatabaseOperation(ctx, "database", tenant.ID, db.ID, op); err != nil {
		return errors.Join(callErr, err)
	}
	if callErr == nil && !locked {
		db.Status = "active"
		db.QuotaBlockLimitMB = 0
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
