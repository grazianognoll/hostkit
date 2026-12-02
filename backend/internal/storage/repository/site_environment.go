package repository

import (
	"context"
	"database/sql"
)

type SiteEnvironment struct {
	Name      string
	Envelope  string
	Secret    bool
	UpdatedAt int64
}

type SiteEnvironmentRepository interface {
	List(context.Context, int64, int64) ([]SiteEnvironment, error)
	Put(context.Context, int64, int64, SiteEnvironment) error
	Delete(context.Context, int64, int64, string) error
}

type SQLSiteEnvironment struct{ DB *sql.DB }

func (s SQLSiteEnvironment) List(ctx context.Context, tenantID, siteID int64) ([]SiteEnvironment, error) {
	rows, err := DatabaseConn(ctx, s.DB).QueryContext(ctx, `SELECT e.name,e.envelope,e.secret,e.updated_at
		FROM site_environment e JOIN sites s ON s.id=e.site_id WHERE s.tenant_id=$1 AND s.id=$2 ORDER BY e.name`, tenantID, siteID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var entries []SiteEnvironment
	for rows.Next() {
		var item SiteEnvironment
		if err := rows.Scan(&item.Name, &item.Envelope, &item.Secret, &item.UpdatedAt); err != nil {
			return nil, err
		}
		entries = append(entries, item)
	}
	return entries, rows.Err()
}

func (s SQLSiteEnvironment) Put(ctx context.Context, tenantID, siteID int64, item SiteEnvironment) error {
	result, err := DatabaseConn(ctx, s.DB).ExecContext(ctx, `INSERT INTO site_environment (site_id,name,envelope,secret,updated_at)
		SELECT id,$3,$4,$5,$6 FROM sites WHERE tenant_id=$1 AND id=$2
		ON CONFLICT(site_id,name) DO UPDATE SET envelope=excluded.envelope,secret=excluded.secret,updated_at=excluded.updated_at`,
		tenantID, siteID, item.Name, item.Envelope, item.Secret, item.UpdatedAt)
	return environmentAffected(result, err)
}

func (s SQLSiteEnvironment) Delete(ctx context.Context, tenantID, siteID int64, name string) error {
	result, err := DatabaseConn(ctx, s.DB).ExecContext(ctx, `DELETE FROM site_environment WHERE site_id=$2 AND name=$3
		AND EXISTS (SELECT 1 FROM sites WHERE tenant_id=$1 AND id=$2)`, tenantID, siteID, name)
	return environmentAffected(result, err)
}

func environmentAffected(result sql.Result, err error) error {
	if err != nil {
		return err
	}
	count, err := result.RowsAffected()
	if err == nil && count == 0 {
		return sql.ErrNoRows
	}
	return err
}
