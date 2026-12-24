package repository

import (
	"context"
	"database/sql"
)

type SQLMigrations struct {
	DB       *sql.DB
	Postgres bool
}

const migrationColumns = `id,tenant_id,source_node_id,target_node_id,status,placement_generation,
	reserved_cpu_millicores,reserved_ram_mb,reserved_disk_mb,reserved_tenants,current_job_id,bundle_sha256,bundle_bytes,error,actor_id,idempotency_key,
	created_at,updated_at,completed_at`

func scanMigration(row interface{ Scan(...any) error }) (TenantMigration, error) {
	var m TenantMigration
	var source, job, actor sql.NullInt64
	var key sql.NullString
	var completed sql.NullTime
	err := row.Scan(&m.ID, &m.TenantID, &source, &m.TargetNodeID, &m.Status, &m.PlacementGeneration,
		&m.ReservedCPUMillicores, &m.ReservedRAMMB, &m.ReservedDiskMB, &m.ReservedTenants, &job, &m.BundleSHA256, &m.BundleBytes, &m.Error, &actor, &key,
		&m.CreatedAt, &m.UpdatedAt, &completed)
	if source.Valid {
		m.SourceNodeID = &source.Int64
	}
	if job.Valid {
		m.CurrentJobID = &job.Int64
	}
	if actor.Valid {
		m.ActorID = &actor.Int64
	}
	if key.Valid {
		m.IdempotencyKey = &key.String
	}
	if completed.Valid {
		m.CompletedAt = &completed.Time
	}
	return m, err
}

func (r SQLMigrations) Create(ctx context.Context, m TenantMigration) (TenantMigration, error) {
	db := DatabaseConn(ctx, r.DB)
	if r.Postgres {
		return scanMigration(db.QueryRowContext(ctx, `INSERT INTO tenant_migrations
			(tenant_id,source_node_id,target_node_id,status,placement_generation,reserved_cpu_millicores,reserved_ram_mb,reserved_disk_mb,reserved_tenants,current_job_id,bundle_sha256,bundle_bytes,error,actor_id,idempotency_key)
			VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15) RETURNING `+migrationColumns,
			m.TenantID, m.SourceNodeID, m.TargetNodeID, m.Status, m.PlacementGeneration, m.ReservedCPUMillicores, m.ReservedRAMMB, m.ReservedDiskMB, m.ReservedTenants, m.CurrentJobID, m.BundleSHA256, m.BundleBytes, m.Error, m.ActorID, m.IdempotencyKey))
	}
	res, err := db.ExecContext(ctx, `INSERT INTO tenant_migrations
		(tenant_id,source_node_id,target_node_id,status,placement_generation,reserved_cpu_millicores,reserved_ram_mb,reserved_disk_mb,reserved_tenants,current_job_id,bundle_sha256,bundle_bytes,error,actor_id,idempotency_key,created_at,updated_at)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,CURRENT_TIMESTAMP,CURRENT_TIMESTAMP)`,
		m.TenantID, m.SourceNodeID, m.TargetNodeID, m.Status, m.PlacementGeneration, m.ReservedCPUMillicores, m.ReservedRAMMB, m.ReservedDiskMB, m.ReservedTenants, m.CurrentJobID, m.BundleSHA256, m.BundleBytes, m.Error, m.ActorID, m.IdempotencyKey)
	if err != nil {
		return TenantMigration{}, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return TenantMigration{}, err
	}
	return r.ByID(ctx, id)
}

func (r SQLMigrations) Update(ctx context.Context, m TenantMigration) (TenantMigration, error) {
	_, err := DatabaseConn(ctx, r.DB).ExecContext(ctx, `UPDATE tenant_migrations SET status=$1,placement_generation=$2,current_job_id=$3,bundle_sha256=$4,bundle_bytes=$5,error=$6,updated_at=CURRENT_TIMESTAMP,completed_at=$7 WHERE id=$8`,
		m.Status, m.PlacementGeneration, m.CurrentJobID, m.BundleSHA256, m.BundleBytes, m.Error, m.CompletedAt, m.ID)
	if err != nil {
		return TenantMigration{}, err
	}
	return r.ByID(ctx, m.ID)
}

func (r SQLMigrations) ByID(ctx context.Context, id int64) (TenantMigration, error) {
	return scanMigration(DatabaseConn(ctx, r.DB).QueryRowContext(ctx, "SELECT "+migrationColumns+" FROM tenant_migrations WHERE id=$1", id))
}

func (r SQLMigrations) ByIdempotencyKey(ctx context.Context, key string) (TenantMigration, error) {
	return scanMigration(DatabaseConn(ctx, r.DB).QueryRowContext(ctx, "SELECT "+migrationColumns+" FROM tenant_migrations WHERE idempotency_key=$1", key))
}

func (r SQLMigrations) ActiveByTenantID(ctx context.Context, tenantID int64) (TenantMigration, error) {
	return scanMigration(DatabaseConn(ctx, r.DB).QueryRowContext(ctx, `SELECT `+migrationColumns+` FROM tenant_migrations
		WHERE tenant_id=$1 AND status NOT IN ('completed','rolled_back','failed','canceled') ORDER BY id DESC LIMIT 1`, tenantID))
}

func (r SQLMigrations) List(ctx context.Context, limit int) ([]TenantMigration, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	rows, err := DatabaseConn(ctx, r.DB).QueryContext(ctx, "SELECT "+migrationColumns+" FROM tenant_migrations ORDER BY id DESC LIMIT $1", limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []TenantMigration
	for rows.Next() {
		m, err := scanMigration(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}
