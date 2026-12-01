package repository

import (
	"context"
	"database/sql"
	"time"
)

type Drift struct {
	ID         int64      `json:"id"`
	TenantID   int64      `json:"tenant_id"`
	Kind       string     `json:"kind"`
	Resource   string     `json:"resource"`
	Expected   string     `json:"expected"`
	Actual     string     `json:"actual"`
	DetectedAt time.Time  `json:"detected_at"`
	ResolvedAt *time.Time `json:"resolved_at"`
}

type DriftRepository interface {
	Open(context.Context, int64) ([]Drift, error)
	History(context.Context, int64, int64, int) ([]Drift, error)
	Create(context.Context, Drift) (Drift, error)
	Resolve(context.Context, int64, int64) error
	ByID(context.Context, int64, int64) (Drift, error)
}

type SQLDrift struct{ DB *sql.DB }

const driftColumns = "id,tenant_id,kind,resource,expected,actual,detected_at,resolved_at"

func scanDrift(row interface{ Scan(...any) error }) (Drift, error) {
	var d Drift
	err := row.Scan(&d.ID, &d.TenantID, &d.Kind, &d.Resource, &d.Expected, &d.Actual, &d.DetectedAt, &d.ResolvedAt)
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
	_, err := DatabaseConn(ctx, r.DB).ExecContext(ctx, "UPDATE tenant_drift SET resolved_at=CURRENT_TIMESTAMP WHERE tenant_id=$1 AND id=$2 AND resolved_at IS NULL", tenant, id)
	return err
}

func (r SQLDrift) ByID(ctx context.Context, tenant, id int64) (Drift, error) {
	return scanDrift(DatabaseConn(ctx, r.DB).QueryRowContext(ctx, "SELECT "+driftColumns+" FROM tenant_drift WHERE tenant_id=$1 AND id=$2", tenant, id))
}
