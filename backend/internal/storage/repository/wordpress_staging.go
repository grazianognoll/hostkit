package repository

import "context"

type WordPressStaging struct {
	LiveID    int64  `json:"live_site_id"`
	SiteID    int64  `json:"staging_site_id"`
	TenantID  int64  `json:"-"`
	DomainID  int64  `json:"-"`
	ProofID   int64  `json:"-"`
	JobID     int64  `json:"job_id"`
	Operation string `json:"operation"`
	Phase     int    `json:"phase"`
	Ready     bool   `json:"ready"`
	AuthHash  string `json:"-"`
}

func (r SQLWordPress) Staging(ctx context.Context, tenant, site int64) (WordPressStaging, error) {
	var v WordPressStaging
	err := DatabaseConn(ctx, r.DB).QueryRowContext(ctx, `SELECT live_site_id, staging_site_id, tenant_id, domain_id, proof_domain_id, job_id, operation, phase, ready, auth_hash
		FROM wordpress_staging WHERE tenant_id=$1 AND (live_site_id=$2 OR staging_site_id=$2)`, tenant, site).
		Scan(&v.LiveID, &v.SiteID, &v.TenantID, &v.DomainID, &v.ProofID, &v.JobID, &v.Operation, &v.Phase, &v.Ready, &v.AuthHash)
	return v, err
}

func (r SQLWordPress) CreateStaging(ctx context.Context, v WordPressStaging) error {
	return jobUpdated(DatabaseConn(ctx, r.DB).ExecContext(ctx, `INSERT INTO wordpress_staging
		(live_site_id,staging_site_id,tenant_id,domain_id,proof_domain_id,job_id,operation,auth_hash)
		SELECT l.site_id,s.site_id,l.tenant_id,$4,$5,j.id,'create',$7
		FROM wordpress_installs l, wordpress_installs s, jobs j
		WHERE l.site_id=$1 AND s.site_id=$2 AND j.id=$6 AND j.tenant_id=$3
		AND l.tenant_id=$3 AND s.tenant_id=$3 AND l.status='installed'
		AND NOT EXISTS (SELECT 1 FROM wordpress_staging WHERE staging_site_id=l.site_id OR live_site_id=s.site_id)`,
		v.LiveID, v.SiteID, v.TenantID, v.DomainID, v.ProofID, v.JobID, v.AuthHash))
}

func (r SQLWordPress) QueueStaging(ctx context.Context, v WordPressStaging, id int64, operation string) error {
	return jobUpdated(DatabaseConn(ctx, r.DB).ExecContext(ctx, `UPDATE wordpress_staging SET job_id=$1,operation=$2,phase=0
		WHERE tenant_id=$3 AND live_site_id=$4 AND job_id=$5`, id, operation, v.TenantID, v.LiveID, v.JobID))
}

func (r SQLWordPress) CheckpointStaging(ctx context.Context, v WordPressStaging, phase int, ready bool, result string) error {
	conn := DatabaseConn(ctx, r.DB)
	if err := jobUpdated(conn.ExecContext(ctx, `UPDATE jobs SET worker_id=worker_id
		WHERE id=$1 AND tenant_id=$2 AND status='running' AND worker_id=$3`, v.JobID, v.TenantID, jobOwner(ctx))); err != nil {
		return err
	}
	return jobUpdated(conn.ExecContext(ctx, `UPDATE wordpress_staging SET phase=$1,ready=$2,
		encrypted_result=COALESCE(NULLIF($3,''),encrypted_result)
		WHERE tenant_id=$4 AND live_site_id=$5 AND job_id=$6 AND phase=$7`, phase, ready, result, v.TenantID, v.LiveID, v.JobID, v.Phase))
}

func (r SQLWordPress) ConsumeStagingResult(ctx context.Context, tenant, live int64) (string, error) {
	conn := DatabaseConn(ctx, r.DB)
	var value string
	err := conn.QueryRowContext(ctx, `SELECT encrypted_result FROM wordpress_staging 
		WHERE tenant_id=$1 AND live_site_id=$2 AND ready AND encrypted_result<>''`, tenant, live).Scan(&value)
	if err != nil {
		return "", err
	}
	err = jobUpdated(conn.ExecContext(ctx, `UPDATE wordpress_staging SET encrypted_result='' WHERE tenant_id=$1 AND live_site_id=$2 AND encrypted_result=$3`, tenant, live, value))
	return value, err
}

func (r SQLWordPress) PublishStaging(ctx context.Context, v WordPressInstall, phase int) error {
	return jobUpdated(DatabaseConn(ctx, r.DB).ExecContext(ctx, `UPDATE wordpress_installs SET phase=$1,status='installed',updated_at=CURRENT_TIMESTAMP
		WHERE site_id=$2 AND tenant_id=$3 AND job_id=$4 AND status='installing'`, phase, v.SiteID, v.TenantID, v.JobID))
}

func (r SQLWordPress) StagingUsesDatabase(ctx context.Context, tenant int64, kind string, id int64) (bool, error) {
	var used bool
	err := DatabaseConn(ctx, r.DB).QueryRowContext(ctx, `SELECT EXISTS(
		SELECT 1 FROM wordpress_installs w JOIN wordpress_staging s ON w.tenant_id=s.tenant_id AND w.site_id IN (s.live_site_id,s.staging_site_id)
		WHERE s.tenant_id=$1 AND (($2='database' AND w.database_id=$3) OR ($2='user' AND w.database_user_id=$3) OR ($2='grant' AND w.grant_id=$3))
	)`, tenant, kind, id).Scan(&used)
	return used, err
}
