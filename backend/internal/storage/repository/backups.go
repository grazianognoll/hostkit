package repository

import (
	"context"
	"database/sql"
	"math"
	"time"
)

const BackupRunJob = "backup_run"
const BackupRestoreJob = "backup_restore"

type BackupRepository interface {
	Password(context.Context, int64) (string, error)
	SavePassword(context.Context, int64, string) error
	Recent(context.Context, int64, int) ([]BackupRun, error)
	RecentBefore(context.Context, int64, int64, int) ([]BackupRun, error)
	LastSuccessful(context.Context, int64) (time.Time, error)
	LastRequested(context.Context, int64) (time.Time, error)
	Active(context.Context, int64) (bool, error)
	ScheduleActor(context.Context, int64) (int64, error)
}

type BackupRun struct {
	ID         int64      `json:"id"`
	Type       string     `json:"type"`
	Status     JobStatus  `json:"status"`
	CreatedAt  time.Time  `json:"created_at"`
	StartedAt  *time.Time `json:"started_at"`
	FinishedAt *time.Time `json:"finished_at"`
	Detail     *string    `json:"-"`
}

type SQLBackups struct{ DB *sql.DB }

func (r SQLBackups) Password(ctx context.Context, tenantID int64) (string, error) {
	var value string
	err := DatabaseConn(ctx, r.DB).QueryRowContext(ctx, "SELECT password_envelope FROM tenant_backup_credentials WHERE tenant_id=$1", tenantID).Scan(&value)
	return value, err
}

func (r SQLBackups) SavePassword(ctx context.Context, tenantID int64, envelope string) error {
	_, err := DatabaseConn(ctx, r.DB).ExecContext(ctx, "INSERT INTO tenant_backup_credentials (tenant_id,password_envelope) VALUES ($1,$2) ON CONFLICT (tenant_id) DO NOTHING", tenantID, envelope)
	return err
}

func (r SQLBackups) Recent(ctx context.Context, tenantID int64, limit int) ([]BackupRun, error) {
	return r.RecentBefore(ctx, tenantID, math.MaxInt64, limit)
}

func (r SQLBackups) RecentBefore(ctx context.Context, tenantID, before int64, limit int) ([]BackupRun, error) {
	rows, err := DatabaseConn(ctx, r.DB).QueryContext(ctx, `SELECT id,type,status,created_at,started_at,finished_at,error
		FROM jobs WHERE tenant_id=$1 AND type IN ('backup_run','backup_restore') AND id < $2 ORDER BY id DESC LIMIT $3`, tenantID, before, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]BackupRun, 0)
	for rows.Next() {
		var run BackupRun
		if err := rows.Scan(&run.ID, &run.Type, &run.Status, &run.CreatedAt, &run.StartedAt, &run.FinishedAt, &run.Detail); err != nil {
			return nil, err
		}
		out = append(out, run)
	}
	return out, rows.Err()
}

func (r SQLBackups) Active(ctx context.Context, tenantID int64) (bool, error) {
	var busy bool
	err := DatabaseConn(ctx, r.DB).QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM jobs WHERE tenant_id=$1
  AND type IN ('backup_run','backup_restore') AND status IN ('pending','running'))`, tenantID).Scan(&busy)
	return busy, err
}

func (r SQLBackups) LastRequested(ctx context.Context, tenantID int64) (time.Time, error) {
	var last time.Time
	err := DatabaseConn(ctx, r.DB).QueryRowContext(ctx, `SELECT created_at FROM jobs WHERE tenant_id=$1 AND type='backup_run'
  ORDER BY id DESC LIMIT 1`, tenantID).Scan(&last)
	return last, err
}

func (r SQLBackups) LastSuccessful(ctx context.Context, tenantID int64) (time.Time, error) {
	var last time.Time
	err := DatabaseConn(ctx, r.DB).QueryRowContext(ctx, `SELECT finished_at FROM jobs WHERE tenant_id=$1
		AND type='backup_run' AND status='succeeded' ORDER BY id DESC LIMIT 1`, tenantID).Scan(&last)
	return last, err
}

func (r SQLBackups) ScheduleActor(ctx context.Context, tenantID int64) (int64, error) {
	var id int64
	err := DatabaseConn(ctx, r.DB).QueryRowContext(ctx, `SELECT id FROM users WHERE tenant_id=$1 OR role='admin'
		ORDER BY CASE WHEN role='admin' THEN 1 ELSE 0 END,id LIMIT 1`, tenantID).Scan(&id)
	return id, err
}
