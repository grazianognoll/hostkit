package jobs

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/emanuele/hostkit/backend/internal/agentclient"
	"github.com/emanuele/hostkit/backend/internal/storage/repository"
)

func (w *Worker) RunPostgresCleanupExpiry(ctx context.Context) {
	ticker := time.NewTicker(30 * time.Second)
	defer ticker.Stop()
	for {
		if err := w.expirePostgresCleanup(ctx, time.Now().UTC()); err != nil && ctx.Err() == nil {
			w.logger.Warn("expire PostgreSQL cleanup windows", "error", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (w *Worker) expirePostgresCleanup(ctx context.Context, now time.Time) error {
	windows, err := w.store.PostgresCleanup().DueWindows(ctx, now)
	if err != nil {
		return err
	}
	for _, window := range windows {
		err = errors.Join(err, w.store.WithDatabaseTransaction(ctx, window.TenantID, func(ctx context.Context) error {
			return repository.CloseCleanupWindow(ctx, w.store, window, now, repository.CleanupExpired)
		}))
	}
	return err
}

func (w *Worker) closeRecoveredCleanup(ctx context.Context, db repository.ManagedDatabase) error {
	window, err := w.store.PostgresCleanup().ActiveWindow(ctx, db.TenantID, db.ID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	now := time.Now().UTC()
	reason := repository.CleanupRecovered
	if !now.Before(window.ExpiresAt) {
		reason = repository.CleanupExpired
	}
	return repository.CloseCleanupWindow(ctx, w.store, window, now, reason)
}

// ApplyPostgresCleanupUsage runs under the caller's tenant transaction.
func (w *Worker) ApplyPostgresCleanupUsage(ctx context.Context, client *agentclient.Client, tenant repository.Tenant, db *repository.ManagedDatabase, bytes int64) error {
	db.UsageBytes = bytes
	if _, err := w.store.ManagedDatabases().Update(ctx, *db); err != nil {
		return err
	}
	locked, _, err := w.databaseQuotaDecision(ctx, *db, w.quotaResumePercent)
	if err != nil || locked {
		return err
	}
	quotaErr := w.reconcileDatabaseQuota(ctx, client, tenant, db, w.quotaResumePercent)
	_, err = w.store.ManagedDatabases().Update(ctx, *db)
	return errors.Join(err, quotaErr)
}
