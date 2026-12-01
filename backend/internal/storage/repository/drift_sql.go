package repository

import (
	"context"
	"database/sql"
	"time"
)

type Drift struct {
	ID                       int64      `json:"id"`
	TenantID                 int64      `json:"tenant_id"`
	Kind                     string     `json:"kind"`
	Resource                 string     `json:"resource"`
	Expected                 string     `json:"expected"`
	Actual                   string     `json:"actual"`
	DetectedAt               time.Time  `json:"detected_at"`
	ResolvedAt               *time.Time `json:"resolved_at"`
	RecreateStatus           string     `json:"recreate_status"`
	ResolutionReason         string     `json:"resolution_reason"`
	CredentialsResetRequired bool       `json:"credentials_reset_required"`
}

type DriftRepository interface {
	Open(context.Context, int64) ([]Drift, error)
	History(context.Context, int64, int64, int) ([]Drift, error)
	Create(context.Context, Drift) (Drift, error)
	Resolve(context.Context, int64, int64) error
	ByID(context.Context, int64, int64) (Drift, error)
	SetRecreation(context.Context, int64, int64, string, bool) error
	ReserveRecreation(context.Context, int64, int64, time.Time, int) (bool, error)
	ClearCredentialReset(context.Context, int64, string, string, bool) error
	CredentialResets(context.Context, int64, string) (map[string]bool, error)
}

type SQLDrift struct{ DB *sql.DB }

const driftColumns = "id,tenant_id,kind,resource,expected,actual,detected_at,resolved_at,recreate_status,resolution_reason,credentials_reset_required"

func scanDrift(row interface{ Scan(...any) error }) (Drift, error) {
	var d Drift
	err := row.Scan(&d.ID, &d.TenantID, &d.Kind, &d.Resource, &d.Expected, &d.Actual, &d.DetectedAt, &d.ResolvedAt, &d.RecreateStatus, &d.ResolutionReason, &d.CredentialsResetRequired)
	return d, err
}

func (r SQLDrift) Open(ctx context.Context, tenant int64) ([]Drift, error) {
	return r.list(ctx, "SELECT "+driftColumns+" FROM tenant_drift WHERE tenant_id=$1 AND resolved_at IS NULL", tenant)
}

func (r SQLDrift) History(ctx context.Context, tenant, before int64, limit int) ([]Drift, error) {
	return r.list(ctx, "SELECT "+driftColumns+" FROM tenant_drift WHERE tenant_id=$1 AND id<$2 ORDER BY id DESC LIMIT $3", tenant, before, limit)
}

func (r SQLDrift) list(ctx context.Context, query string, args ...any) ([]Drift, error) {
	rows, err := DatabaseConn(ctx, r.DB).QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := make([]Drift, 0)
	for rows.Next() {
		d, err := scanDrift(rows)
		if err != nil {
			return nil, err
		}
		items = append(items, d)
	}
	return items, rows.Err()
}

func (r SQLDrift) Create(ctx context.Context, d Drift) (Drift, error) {
	return scanDrift(DatabaseConn(ctx, r.DB).QueryRowContext(ctx, "INSERT INTO tenant_drift(tenant_id,kind,resource,expected,actual) VALUES($1,$2,$3,$4,$5) RETURNING "+driftColumns, d.TenantID, d.Kind, d.Resource, d.Expected, d.Actual))
}

func (r SQLDrift) Resolve(ctx context.Context, tenant, id int64) error {
	_, err := DatabaseConn(ctx, r.DB).ExecContext(ctx, "UPDATE tenant_drift SET resolved_at=CURRENT_TIMESTAMP, recreate_status=CASE WHEN recreate_status IN ('queued','attempting') THEN 'superseded' ELSE recreate_status END WHERE tenant_id=$1 AND id=$2 AND resolved_at IS NULL", tenant, id)
	return err
}

func (r SQLDrift) ByID(ctx context.Context, tenant, id int64) (Drift, error) {
	return scanDrift(DatabaseConn(ctx, r.DB).QueryRowContext(ctx, "SELECT "+driftColumns+" FROM tenant_drift WHERE tenant_id=$1 AND id=$2", tenant, id))
}

func (r SQLDrift) SetRecreation(ctx context.Context, tenant, id int64, status string, reset bool) error {
	_, err := DatabaseConn(ctx, r.DB).ExecContext(ctx, `UPDATE tenant_drift SET recreate_status=$1,
 resolution_reason=CASE WHEN $1='recreated' THEN 'recreated' ELSE resolution_reason END,
 resolved_at=CASE WHEN $1='recreated' THEN CURRENT_TIMESTAMP ELSE resolved_at END,
 credentials_reset_required=CASE WHEN $2 THEN TRUE ELSE credentials_reset_required END
 WHERE tenant_id=$3 AND id=$4 AND resolved_at IS NULL`, status, reset, tenant, id)
	return err
}

// ReserveRecreation is called with the tenant transaction held and commits
// before any host call. Failed and interrupted jobs still spend a slot.
func (r SQLDrift) ReserveRecreation(ctx context.Context, tenant, job int64, now time.Time, limit int) (bool, error) {
	conn := DatabaseConn(ctx, r.DB)
	cutoff := now.Add(-time.Hour).UnixNano()
	if _, err := conn.ExecContext(ctx, "DELETE FROM drift_recreation_attempts WHERE tenant_id=$1 AND attempted_at<=$2", tenant, cutoff); err != nil {
		return false, err
	}
	res, err := conn.ExecContext(ctx, `INSERT INTO drift_recreation_attempts(job_id,tenant_id,attempted_at)
 SELECT $1,$2,$3 WHERE (SELECT COUNT(*) FROM drift_recreation_attempts WHERE tenant_id=$2) < $4
 ON CONFLICT(job_id) DO NOTHING`, job, tenant, now.UnixNano(), limit)
	if err != nil {
		return false, err
	}
	count, err := res.RowsAffected()
	return count == 1, err
}

func (r SQLDrift) ClearCredentialReset(ctx context.Context, tenant int64, kind, resource string, includeHosts bool) error {
	_, err := DatabaseConn(ctx, r.DB).ExecContext(ctx, `UPDATE tenant_drift SET credentials_reset_required=FALSE
 WHERE tenant_id=$1 AND kind=$2 AND credentials_reset_required=TRUE
 AND (resource=$3 OR ($4 AND substr(resource,1,length($3)+1)=($3 || '@')))`, tenant, kind, resource, includeHosts)
	return err
}

func (r SQLDrift) CredentialResets(ctx context.Context, tenant int64, kind string) (map[string]bool, error) {
	rows, err := DatabaseConn(ctx, r.DB).QueryContext(ctx, `SELECT DISTINCT resource FROM tenant_drift
 WHERE tenant_id=$1 AND kind=$2 AND credentials_reset_required=TRUE`, tenant, kind)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := make(map[string]bool)
	for rows.Next() {
		var resource string
		if err := rows.Scan(&resource); err != nil {
			return nil, err
		}
		result[resource] = true
	}
	return result, rows.Err()
}
