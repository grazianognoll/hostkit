package repository

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"time"
)

const (
	CleanupExpired       = "expired"
	CleanupRecovered     = "under_quota"
	CleanupClosedByUser  = "closed_by_user"
	CleanupClosedByAdmin = "closed_by_admin"
)

type CleanupWindow struct {
	DatabaseID   int64      `json:"database_id"`
	TenantID     int64      `json:"tenant_id"`
	OpenedBy     int64      `json:"opened_by"`
	OpenedAt     time.Time  `json:"opened_at"`
	ExpiresAt    time.Time  `json:"expires_at"`
	ClosedAt     *time.Time `json:"closed_at"`
	ClosedReason string     `json:"closed_reason"`
}

type CleanupRepository interface {
	OpenWindow(context.Context, CleanupWindow, bool) error
	ActiveWindow(context.Context, int64, int64) (CleanupWindow, error)
	CountCustomerOpens(context.Context, int64, time.Time) (int, error)
	DueWindows(context.Context, time.Time) ([]CleanupWindow, error)
	CloseWindow(context.Context, CleanupWindow, time.Time, string) (bool, error)
}

type SQLCleanup struct{ DB *sql.DB }

const cleanupWindowColumns = "database_id, tenant_id, opened_by, opened_at, expires_at"

func scanCleanupWindow(row interface{ Scan(...any) error }) (CleanupWindow, error) {
	var w CleanupWindow
	var opened, expires int64
	err := row.Scan(&w.DatabaseID, &w.TenantID, &w.OpenedBy, &opened, &expires)
	w.OpenedAt, w.ExpiresAt = time.UnixMicro(opened).UTC(), time.UnixMicro(expires).UTC()
	return w, err
}

func (r SQLCleanup) OpenWindow(ctx context.Context, w CleanupWindow, customer bool) error {
	customerFlag := 0
	if customer {
		customerFlag = 1
	}
	result, err := DatabaseConn(ctx, r.DB).ExecContext(ctx, `INSERT INTO postgres_cleanup_windows
		(database_id, tenant_id, opened_by, opened_by_customer, opened_at, expires_at)
		SELECT $1, $2, $3, $4, $5, $6
		FROM managed_databases WHERE id=$1 AND tenant_id=$2 AND engine='postgres' AND status='over_quota'`,
		w.DatabaseID, w.TenantID, w.OpenedBy, customerFlag, w.OpenedAt.UnixMicro(), w.ExpiresAt.UnixMicro())
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err == nil && n != 1 {
		return sql.ErrNoRows
	}
	return err
}

func (r SQLCleanup) ActiveWindow(ctx context.Context, tenantID, dbID int64) (CleanupWindow, error) {
	return scanCleanupWindow(DatabaseConn(ctx, r.DB).QueryRowContext(ctx,
		"SELECT "+cleanupWindowColumns+" FROM postgres_cleanup_windows WHERE tenant_id=$1 AND database_id=$2 AND closed_at IS NULL", tenantID, dbID))
}

func (r SQLCleanup) CountCustomerOpens(ctx context.Context, tenantID int64, since time.Time) (int, error) {
	var count int
	err := DatabaseConn(ctx, r.DB).QueryRowContext(ctx, `SELECT COUNT(*) FROM postgres_cleanup_windows
		WHERE tenant_id=$1 AND opened_by_customer=1 AND opened_at>$2`, tenantID, since.UnixMicro()).Scan(&count)
	return count, err
}

func (r SQLCleanup) DueWindows(ctx context.Context, now time.Time) ([]CleanupWindow, error) {
	rows, err := DatabaseConn(ctx, r.DB).QueryContext(ctx, "SELECT "+cleanupWindowColumns+
		" FROM postgres_cleanup_windows WHERE closed_at IS NULL AND expires_at<=$1 ORDER BY expires_at", now.UnixMicro())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var windows []CleanupWindow
	for rows.Next() {
		w, err := scanCleanupWindow(rows)
		if err != nil {
			return nil, err
		}
		windows = append(windows, w)
	}
	return windows, rows.Err()
}

func (r SQLCleanup) CloseWindow(ctx context.Context, w CleanupWindow, at time.Time, reason string) (bool, error) {
	result, err := DatabaseConn(ctx, r.DB).ExecContext(ctx, `UPDATE postgres_cleanup_windows SET closed_at=$1, closed_reason=$2
		WHERE tenant_id=$3 AND database_id=$4 AND opened_at=$5 AND closed_at IS NULL`,
		at.UnixMicro(), reason, w.TenantID, w.DatabaseID, w.OpenedAt.UnixMicro())
	if err != nil {
		return false, err
	}
	n, err := result.RowsAffected()
	return n == 1, err
}

func (w CleanupWindow) AuditTarget() string {
	return fmt.Sprintf("database:%d", w.DatabaseID)
}

func (w CleanupWindow) AuditMetadata() string {
	data, _ := json.Marshal(w)
	return string(data)
}

// CloseCleanupWindow records a system close in the same control database transaction.
func CloseCleanupWindow(ctx context.Context, store Store, w CleanupWindow, at time.Time, reason string) error {
	closed, err := store.PostgresCleanup().CloseWindow(ctx, w, at, reason)
	if err != nil || !closed {
		return err
	}
	w.ClosedAt, w.ClosedReason = &at, reason
	_, err = store.AuditLogs().Create(ctx, AuditLog{
		ActorRole: "system", TenantID: &w.TenantID, Action: "database.cleanup.close",
		Target: w.AuditTarget(), Result: "success", Metadata: w.AuditMetadata(),
	})
	return err
}
