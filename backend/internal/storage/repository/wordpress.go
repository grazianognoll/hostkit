package repository

import (
	"context"
	"database/sql"
	"time"
)

type WordPressInstall struct {
	UpdateJobID    *int64    `json:"update_job_id,omitempty"`
	UpdatePhase    int       `json:"update_phase"`
	UpdateStatus   string    `json:"update_status,omitempty"`
	UpdateReason   string    `json:"update_reason,omitempty"`
	SiteID         int64     `json:"site_id"`
	TenantID       int64     `json:"-"`
	JobID          int64     `json:"job_id"`
	DatabaseID     int64     `json:"database_id"`
	DatabaseUserID int64     `json:"database_user_id"`
	GrantID        int64     `json:"-"`
	Version        string    `json:"version"`
	Hostname       string    `json:"hostname"`
	AdminUser      string    `json:"admin_user"`
	Status         string    `json:"status"`
	Phase          int       `json:"phase"`
	CreatedAt      time.Time `json:"created_at"`
	UpdatedAt      time.Time `json:"updated_at"`
}

type WordPressRepository interface {
	StagingUsesDatabase(context.Context, int64, string, int64) (bool, error)
	PublishStaging(context.Context, WordPressInstall, int) error
	Staging(context.Context, int64, int64) (WordPressStaging, error)
	CreateStaging(context.Context, WordPressStaging) error
	QueueStaging(context.Context, WordPressStaging, int64, string) error
	CheckpointStaging(context.Context, WordPressStaging, int, bool, string) error
	ConsumeStagingResult(context.Context, int64, int64) (string, error)
	Create(context.Context, WordPressInstall) error
	BySite(context.Context, int64, int64) (WordPressInstall, error)
	Advance(context.Context, WordPressInstall, int, string) error
	RemoveUnstarted(context.Context, WordPressInstall) error
	ConsumeResult(context.Context, int64, int64) (string, error)
	QueueUpdate(context.Context, WordPressInstall, int64) error
	ResumeUpdateRollback(context.Context, WordPressInstall) error
	CheckpointUpdate(context.Context, WordPressInstall, int, string, string, string) error
}

type SQLWordPress struct{ DB *sql.DB }

func (r SQLWordPress) Create(ctx context.Context, v WordPressInstall) error {
	_, err := DatabaseConn(ctx, r.DB).ExecContext(ctx, `INSERT INTO wordpress_installs
		(site_id, tenant_id, job_id, database_id, database_user_id, grant_id, version, admin_user, hostname, status)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,'installing')`,
		v.SiteID, v.TenantID, v.JobID, v.DatabaseID, v.DatabaseUserID, v.GrantID, v.Version, v.AdminUser, v.Hostname)
	return err
}

func (r SQLWordPress) BySite(ctx context.Context, tenantID, siteID int64) (WordPressInstall, error) {
	var v WordPressInstall
	err := DatabaseConn(ctx, r.DB).QueryRowContext(ctx, `SELECT site_id, tenant_id, job_id, database_id,
		database_user_id, grant_id, version, admin_user, hostname, status, phase, created_at, updated_at, update_job_id, update_phase, update_status, update_reason
		FROM wordpress_installs WHERE tenant_id=$1 AND site_id=$2`, tenantID, siteID).
		Scan(&v.SiteID, &v.TenantID, &v.JobID, &v.DatabaseID, &v.DatabaseUserID, &v.GrantID,
			&v.Version, &v.AdminUser, &v.Hostname, &v.Status, &v.Phase, &v.CreatedAt, &v.UpdatedAt, &v.UpdateJobID, &v.UpdatePhase, &v.UpdateStatus, &v.UpdateReason)
	return v, err
}

func (r SQLWordPress) RemoveUnstarted(ctx context.Context, v WordPressInstall) error {
	return jobUpdated(DatabaseConn(ctx, r.DB).ExecContext(ctx, `DELETE FROM wordpress_installs
		WHERE tenant_id=$1 AND site_id=$2 AND job_id=$3 AND phase=0
		AND EXISTS (SELECT 1 FROM jobs WHERE id=wordpress_installs.job_id AND status IN ('failed','dead','canceled'))`,
		v.TenantID, v.SiteID, v.JobID))
}

func (r SQLWordPress) Advance(ctx context.Context, v WordPressInstall, next int, result string) error {
	status := "installing"
	if result != "" {
		status = "installed"
	}
	conn := DatabaseConn(ctx, r.DB)
	// Lock the job row in the enclosing transaction so a competing lease
	// claim cannot overtake this checkpoint or its companion writes.
	if err := jobUpdated(conn.ExecContext(ctx, `UPDATE jobs SET worker_id=worker_id
		WHERE id=$1 AND status='running' AND worker_id=$2`, v.JobID, jobOwner(ctx))); err != nil {
		return err
	}
	return jobUpdated(conn.ExecContext(ctx, `UPDATE wordpress_installs
		SET phase=$1, status=$2, encrypted_result=$3, updated_at=CURRENT_TIMESTAMP
		WHERE tenant_id=$4 AND site_id=$5 AND phase=$6 AND job_id=$7 AND status='installing'
		AND EXISTS (SELECT 1 FROM jobs WHERE id=wordpress_installs.job_id AND status='running' AND worker_id=$8)`,
		next, status, result, v.TenantID, v.SiteID, v.Phase, v.JobID, jobOwner(ctx)))
}

func (r SQLWordPress) ConsumeResult(ctx context.Context, tenantID, siteID int64) (string, error) {
	// Call within the tenant transaction so concurrent consumers serialize.
	conn := DatabaseConn(ctx, r.DB)
	var result string
	err := conn.QueryRowContext(ctx, `SELECT encrypted_result FROM wordpress_installs
		WHERE tenant_id=$1 AND site_id=$2 AND status='installed' AND encrypted_result<>''`, tenantID, siteID).Scan(&result)
	if err != nil {
		return "", err
	}
	err = jobUpdated(conn.ExecContext(ctx, `UPDATE wordpress_installs SET encrypted_result=''
		WHERE tenant_id=$1 AND site_id=$2 AND encrypted_result=$3`, tenantID, siteID, result))
	return result, err
}

func (r SQLWordPress) QueueUpdate(ctx context.Context, v WordPressInstall, jobID int64) error {
	return jobUpdated(DatabaseConn(ctx, r.DB).ExecContext(ctx, `UPDATE wordpress_installs
		SET update_job_id=$1, update_phase=0, update_status='queued', update_reason='', updated_at=CURRENT_TIMESTAMP
		WHERE tenant_id=$2 AND site_id=$3 AND status='installed'
		AND update_status IN ('', 'succeeded', 'failed', 'rolled_back')
		AND EXISTS (SELECT 1 FROM jobs WHERE id=$1 AND tenant_id=$2 AND type='wordpress_update')`,
		jobID, v.TenantID, v.SiteID))
}

func (r SQLWordPress) CheckpointUpdate(ctx context.Context, v WordPressInstall, phase int, status, reason, version string) error {
	if v.UpdateJobID == nil {
		return ErrJobChanged
	}
	conn := DatabaseConn(ctx, r.DB)
	if err := jobUpdated(conn.ExecContext(ctx, `UPDATE jobs SET worker_id=worker_id
		WHERE id=$1 AND tenant_id=$2 AND status='running' AND worker_id=$3`, *v.UpdateJobID, v.TenantID, jobOwner(ctx))); err != nil {
		return err
	}
	return jobUpdated(conn.ExecContext(ctx, `UPDATE wordpress_installs
		SET update_phase=$1, update_status=$2, update_reason=$3, version=COALESCE(NULLIF($4,''), version), updated_at=CURRENT_TIMESTAMP
		WHERE tenant_id=$5 AND site_id=$6 AND update_job_id=$7 AND update_phase=$8
		AND update_status IN ('queued', 'running', 'rollback_failed')`,
		phase, status, reason, version, v.TenantID, v.SiteID, *v.UpdateJobID, v.UpdatePhase))
}

func (r SQLWordPress) ResumeUpdateRollback(ctx context.Context, v WordPressInstall) error {
	if v.UpdateJobID == nil {
		return ErrJobChanged
	}
	return jobUpdated(DatabaseConn(ctx, r.DB).ExecContext(ctx, `UPDATE wordpress_installs
		SET update_status='running', updated_at=CURRENT_TIMESTAMP
		WHERE tenant_id=$1 AND site_id=$2 AND update_job_id=$3 AND update_status='rollback_failed'`,
		v.TenantID, v.SiteID, *v.UpdateJobID))
}
