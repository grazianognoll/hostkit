package repository

import (
	"context"
	"database/sql"
)

type CronJob struct {
	ID           int64  `json:"id"`
	TenantID     int64  `json:"tenant_id"`
	SiteID       *int64 `json:"site_id"`
	Schedule     string `json:"schedule"`
	Command      string `json:"command"`
	Timezone     string `json:"timezone"`
	Timeout      int    `json:"timeout_seconds"`
	Enabled      bool   `json:"enabled"`
	NextAt       int64  `json:"next_at"`
	RequestedAt  int64  `json:"requested_at"`
	LeaseUntil   int64  `json:"-"`
	LastRunAt    *int64 `json:"last_run_at"`
	LastStatus   string `json:"last_status"`
	LastExitCode *int   `json:"last_exit_code"`
	LastOutput   string `json:"last_output"`
	CreatedAt    int64  `json:"created_at"`
	UpdatedAt    int64  `json:"updated_at"`
}

type CronRepository interface {
	List(context.Context, int64) ([]CronJob, error)
	Count(context.Context, int64) (int, error)
	Get(context.Context, int64, int64) (CronJob, error)
	Create(context.Context, CronJob) (CronJob, error)
	Update(context.Context, CronJob) (CronJob, error)
	Delete(context.Context, int64, int64) error
	Request(context.Context, int64, int64, int64) error
	Tick(context.Context, int64) (bool, error)
	Due(context.Context, int64) ([]CronJob, error)
	Advance(context.Context, CronJob, int64, int64, int64) error
	Pending(context.Context, int64) ([]CronJob, error)
	Claim(context.Context, int64, int64, int64) (CronJob, error)
	Finish(context.Context, CronJob) error
	Expire(context.Context, int64) error
}

const cronTenantAvailable = "EXISTS (SELECT 1 FROM tenants WHERE tenants.id=cron_jobs.tenant_id AND tenants.status NOT IN ('deleting','deletion_failed','deleted'))"

type SQLCron struct{ DB *sql.DB }

const cronFields = "id,tenant_id,site_id,schedule,command,timezone,timeout_seconds,enabled,next_at,requested_at,lease_until,last_run_at,last_status,last_exit_code,last_output,created_at,updated_at"
const cronListFields = "id,tenant_id,site_id,schedule,'',timezone,timeout_seconds,enabled,next_at,requested_at,lease_until,last_run_at,last_status,last_exit_code,'',created_at,updated_at"

func scanCron(row interface{ Scan(...any) error }) (CronJob, error) {
	var j CronJob
	err := row.Scan(&j.ID, &j.TenantID, &j.SiteID, &j.Schedule, &j.Command, &j.Timezone, &j.Timeout, &j.Enabled, &j.NextAt,
		&j.RequestedAt, &j.LeaseUntil, &j.LastRunAt, &j.LastStatus, &j.LastExitCode, &j.LastOutput, &j.CreatedAt, &j.UpdatedAt)
	return j, err
}

func (s SQLCron) list(ctx context.Context, where string, args ...any) ([]CronJob, error) {
	rows, err := DatabaseConn(ctx, s.DB).QueryContext(ctx, "SELECT "+cronListFields+" FROM cron_jobs WHERE "+where, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []CronJob{}
	for rows.Next() {
		item, err := scanCron(rows)
		if err != nil {
			return nil, err
		}
		items = append(items, item)
	}
	return items, rows.Err()
}

func (s SQLCron) List(ctx context.Context, tenant int64) ([]CronJob, error) {
	return s.list(ctx, "tenant_id=$1 ORDER BY id", tenant)
}

func (s SQLCron) Count(ctx context.Context, tenant int64) (int, error) {
	var n int
	err := DatabaseConn(ctx, s.DB).QueryRowContext(ctx, "SELECT COUNT(*) FROM cron_jobs WHERE tenant_id=$1", tenant).Scan(&n)
	return n, err
}

func (s SQLCron) Get(ctx context.Context, tenant, id int64) (CronJob, error) {
	return scanCron(DatabaseConn(ctx, s.DB).QueryRowContext(ctx, "SELECT "+cronFields+" FROM cron_jobs WHERE tenant_id=$1 AND id=$2", tenant, id))
}

func (s SQLCron) Create(ctx context.Context, j CronJob) (CronJob, error) {
	return scanCron(DatabaseConn(ctx, s.DB).QueryRowContext(ctx, `INSERT INTO cron_jobs
		(tenant_id,site_id,schedule,command,timezone,timeout_seconds,enabled,next_at,created_at,updated_at)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$9) RETURNING `+cronFields,
		j.TenantID, j.SiteID, j.Schedule, j.Command, j.Timezone, j.Timeout, j.Enabled, j.NextAt, j.CreatedAt))
}

func (s SQLCron) Update(ctx context.Context, j CronJob) (CronJob, error) {
	return scanCron(DatabaseConn(ctx, s.DB).QueryRowContext(ctx, `UPDATE cron_jobs SET site_id=$3,schedule=$4,command=$5,
		timezone=$6,timeout_seconds=$7,enabled=$8,next_at=$9,updated_at=$10,requested_at=0,request_deadline=0
		WHERE tenant_id=$1 AND id=$2 AND lease_until=0 RETURNING `+cronFields,
		j.TenantID, j.ID, j.SiteID, j.Schedule, j.Command, j.Timezone, j.Timeout, j.Enabled, j.NextAt, j.UpdatedAt))
}

func (s SQLCron) Delete(ctx context.Context, tenant, id int64) error {
	return environmentAffected(DatabaseConn(ctx, s.DB).ExecContext(ctx, "DELETE FROM cron_jobs WHERE tenant_id=$1 AND id=$2 AND lease_until=0", tenant, id))
}

func (s SQLCron) Request(ctx context.Context, tenant, id, now int64) error {
	return environmentAffected(DatabaseConn(ctx, s.DB).ExecContext(ctx, `UPDATE cron_jobs SET requested_at=$3,request_deadline=0
		WHERE tenant_id=$1 AND id=$2 AND requested_at=0 AND lease_until=0`, tenant, id, now))
}

func (s SQLCron) Tick(ctx context.Context, tick int64) (bool, error) {
	result, err := DatabaseConn(ctx, s.DB).ExecContext(ctx, "UPDATE cron_scheduler SET tick=$1 WHERE id=1 AND tick<$1", tick)
	if err != nil {
		return false, err
	}
	count, err := result.RowsAffected()
	return count == 1, err
}

func (s SQLCron) Due(ctx context.Context, now int64) ([]CronJob, error) {
	return s.list(ctx, "enabled AND next_at>0 AND next_at<=$1", now)
}

func (s SQLCron) Advance(ctx context.Context, j CronJob, next, request, now int64) error {
	_, err := DatabaseConn(ctx, s.DB).ExecContext(ctx, `UPDATE cron_jobs SET next_at=$4,
		requested_at=CASE WHEN (requested_at=0 OR (request_deadline>0 AND request_deadline<=$6)) AND lease_until=0 THEN $5 ELSE requested_at END,
		request_deadline=CASE WHEN (requested_at=0 OR (request_deadline>0 AND request_deadline<=$6)) AND lease_until=0 THEN $4 ELSE request_deadline END
		WHERE tenant_id=$1 AND id=$2 AND next_at=$3 AND enabled AND schedule=$7 AND timezone=$8`,
		j.TenantID, j.ID, j.NextAt, next, request, now, j.Schedule, j.Timezone)
	return err
}

func (s SQLCron) Pending(ctx context.Context, now int64) ([]CronJob, error) {
	return s.list(ctx, `requested_at>0 AND requested_at<=$1 AND (request_deadline=0 OR request_deadline>$1)
		AND enabled AND `+cronTenantAvailable+` AND lease_until=0 AND NOT EXISTS (
		SELECT 1 FROM cron_jobs active WHERE active.tenant_id=cron_jobs.tenant_id AND active.lease_until>0)
		ORDER BY requested_at,id LIMIT 16`, now)
}

func (s SQLCron) Claim(ctx context.Context, tenant, id, now int64) (CronJob, error) {
	return scanCron(DatabaseConn(ctx, s.DB).QueryRowContext(ctx, `UPDATE cron_jobs SET requested_at=0, request_deadline=0, lease_until=CAST($3 AS BIGINT)+timeout_seconds+180,
		last_run_at=$3,last_status='running',last_exit_code=NULL,last_output=''
		WHERE tenant_id=$1 AND id=$2 AND requested_at>0 AND requested_at<=$3 AND (request_deadline=0 OR request_deadline>$3)
		AND enabled AND `+cronTenantAvailable+` AND lease_until=0 AND NOT EXISTS (
		SELECT 1 FROM cron_jobs active WHERE active.tenant_id=$1 AND active.lease_until>0) RETURNING `+cronFields,
		tenant, id, now))
}

func (s SQLCron) Finish(ctx context.Context, j CronJob) error {
	return environmentAffected(DatabaseConn(ctx, s.DB).ExecContext(ctx, `UPDATE cron_jobs SET lease_until=0,last_status=$4,
		last_exit_code=$5,last_output=$6 WHERE tenant_id=$1 AND id=$2 AND lease_until=$3`,
		j.TenantID, j.ID, j.LeaseUntil, j.LastStatus, j.LastExitCode, j.LastOutput))
}

func (s SQLCron) Expire(ctx context.Context, now int64) error {
	conn := DatabaseConn(ctx, s.DB)
	if _, err := conn.ExecContext(ctx, `UPDATE cron_jobs SET requested_at=0,request_deadline=0
		WHERE requested_at>0 AND request_deadline>0 AND request_deadline<=$1`, now); err != nil {
		return err
	}
	_, err := conn.ExecContext(ctx, `UPDATE cron_jobs SET lease_until=0,last_status='interrupted'
		WHERE lease_until>0 AND lease_until<=$1`, now)
	return err
}
