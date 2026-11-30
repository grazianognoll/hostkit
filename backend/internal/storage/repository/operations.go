package repository

import (
	"context"
	"database/sql"
	"time"
)

type OperationsRepository interface {
	JobCounts(context.Context) ([]JobCount, error)
	TerminalCounts(context.Context, time.Time) ([]JobCount, error)
	DeadJobs(context.Context, int64, int) ([]Job, error)
	BackupFailures(context.Context, int64, time.Time) (int64, error)
	OpenDrift(context.Context, int64, int) ([]Drift, error)
	DriftCounts(context.Context) ([]DriftCount, error)
}

type JobCount struct {
	Status JobStatus `json:"state"`
	Action string    `json:"action"`
	Count  int64     `json:"count"`
	Oldest time.Time `json:"-"`
}

type DriftCount struct {
	Kind   string
	Count  int64
	Oldest time.Time
}

type SQLOperations struct {
	DB       *sql.DB
	Postgres bool
}

func (r SQLOperations) JobCounts(ctx context.Context) ([]JobCount, error) {
	return r.jobCounts(ctx, "status IN ('pending','running','dead')")
}

func (r SQLOperations) TerminalCounts(ctx context.Context, since time.Time) ([]JobCount, error) {
	return r.jobCounts(ctx, "finished_at >= $1 AND status IN ('succeeded','failed','dead')", (SQLJobs{Postgres: r.Postgres}).timestamp(since))
}

func (r SQLOperations) jobCounts(ctx context.Context, where string, args ...any) ([]JobCount, error) {
	action := "CASE WHEN type='agent_action' AND json_valid(payload) THEN json_extract(payload,'$.action') ELSE type END"
	if r.Postgres {
		action = "CASE WHEN type='agent_action' THEN payload->>'action' ELSE type END"
	}
	rows, err := r.DB.QueryContext(ctx, `SELECT grouped.status, COALESCE(grouped.action,''), grouped.n, jobs.created_at FROM (
		SELECT id,status,action,COUNT(*) OVER (PARTITION BY status,action) AS n,
		ROW_NUMBER() OVER (PARTITION BY status,action ORDER BY created_at,id) AS position
		FROM (SELECT id,status,created_at,`+action+` AS action FROM jobs WHERE `+where+`) matched
	) grouped JOIN jobs ON jobs.id=grouped.id WHERE grouped.position=1`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []JobCount
	for rows.Next() {
		var row JobCount
		if err := rows.Scan(&row.Status, &row.Action, &row.Count, &row.Oldest); err != nil {
			return nil, err
		}
		result = append(result, row)
	}
	return result, rows.Err()
}

func (r SQLOperations) DeadJobs(ctx context.Context, before int64, limit int) ([]Job, error) {
	rows, err := r.DB.QueryContext(ctx, "SELECT "+jobColumns+" FROM jobs WHERE status='dead' AND id<$1 ORDER BY id DESC LIMIT $2", before, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]Job, 0)
	for rows.Next() {
		job, err := scanJob(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, job)
	}
	return out, rows.Err()
}

func (r SQLOperations) BackupFailures(ctx context.Context, tenant int64, since time.Time) (int64, error) {
	var count int64
	err := r.DB.QueryRowContext(ctx, "SELECT COUNT(*) FROM jobs WHERE tenant_id=$1 AND type='backup_run' AND status IN ('failed','dead') AND finished_at >= $2", tenant, (SQLJobs{Postgres: r.Postgres}).timestamp(since)).Scan(&count)
	return count, err
}

func (r SQLOperations) OpenDrift(ctx context.Context, before int64, limit int) ([]Drift, error) {
	return (SQLDrift{DB: r.DB}).list(ctx, "SELECT "+driftColumns+" FROM tenant_drift WHERE resolved_at IS NULL AND id<$1 ORDER BY id DESC LIMIT $2", before, limit)
}

func (r SQLOperations) DriftCounts(ctx context.Context) ([]DriftCount, error) {
	rows, err := r.DB.QueryContext(ctx, `SELECT grouped.kind, grouped.n, d.detected_at FROM (
		SELECT id, kind, COUNT(*) OVER (PARTITION BY kind) AS n,
		ROW_NUMBER() OVER (PARTITION BY kind ORDER BY detected_at,id) AS position
		FROM tenant_drift WHERE resolved_at IS NULL
	) grouped JOIN tenant_drift d ON d.id=grouped.id WHERE grouped.position=1`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []DriftCount
	for rows.Next() {
		var row DriftCount
		if err := rows.Scan(&row.Kind, &row.Count, &row.Oldest); err != nil {
			return nil, err
		}
		result = append(result, row)
	}
	return result, rows.Err()
}
