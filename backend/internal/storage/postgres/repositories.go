package postgres

import (
	"context"
	"database/sql"
	"time"

	"github.com/emanuele/hostkit/backend/internal/storage/repository"
)

// --- User ---

func (r *userRepo) Create(ctx context.Context, u repository.User) (repository.User, error) {
	row := r.db.QueryRowContext(ctx, `INSERT INTO users (tenant_id, role, username, password_hash, status) VALUES ($1,$2,$3,$4,$5) RETURNING id, tenant_id, role, username, password_hash, status, created_at, updated_at`, u.TenantID, u.Role, u.Username, u.PasswordHash, u.Status)
	return scanUser(row)
}
func (r *userRepo) Update(ctx context.Context, u repository.User) (repository.User, error) {
	row := r.db.QueryRowContext(ctx, `UPDATE users SET tenant_id=$1,role=$2,username=$3,password_hash=$4,status=$5,updated_at=NOW() WHERE id=$6 RETURNING id,tenant_id,role,username,password_hash,status,created_at,updated_at`, u.TenantID, u.Role, u.Username, u.PasswordHash, u.Status, u.ID)
	return scanUser(row)
}
func (r *userRepo) UpdatePasswordHash(ctx context.Context, userID int64, previousHash, newHash string) (bool, error) {
	result, err := r.db.ExecContext(ctx, `UPDATE users SET password_hash = $1, updated_at = NOW()
 WHERE id = $2 AND password_hash = $3`, newHash, userID, previousHash)
	if err != nil {
		return false, err
	}
	count, err := result.RowsAffected()
	return count == 1, err
}

func (r *userRepo) ByID(ctx context.Context, id int64) (repository.User, error) {
	row := r.db.QueryRowContext(ctx, `SELECT id,tenant_id,role,username,password_hash,status,created_at,updated_at FROM users WHERE id=$1`, id)
	return scanUser(row)
}
func (r *userRepo) ByUsername(ctx context.Context, username string) (repository.User, error) {
	row := r.db.QueryRowContext(ctx, `SELECT id,tenant_id,role,username,password_hash,status,created_at,updated_at FROM users WHERE username=$1`, username)
	return scanUser(row)
}
func (r *userRepo) ListByTenantID(ctx context.Context, tenantID int64) ([]repository.User, error) {
	rows, err := r.db.QueryContext(ctx, `SELECT id,tenant_id,role,username,password_hash,status,created_at,updated_at FROM users WHERE tenant_id=$1 ORDER BY id`, tenantID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []repository.User
	for rows.Next() {
		u, err := scanUser(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, u)
	}
	return out, rows.Err()
}

func scanUser(row interface{ Scan(dest ...any) error }) (repository.User, error) {
	var u repository.User
	var tenantID sql.NullInt64
	var role string
	if err := row.Scan(&u.ID, &tenantID, &role, &u.Username, &u.PasswordHash, &u.Status, &u.CreatedAt, &u.UpdatedAt); err != nil {
		return u, err
	}
	u.Role = repository.Role(role)
	if tenantID.Valid {
		u.TenantID = &tenantID.Int64
	}
	return u, nil
}

// --- Tenant ---

func (r *tenantRepo) Create(ctx context.Context, t repository.Tenant) (repository.Tenant, error) {
	systemID, minUID, maxUID, err := repository.NewTenantIdentity()
	if err != nil {
		return repository.Tenant{}, err
	}
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return repository.Tenant{}, err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `LOCK TABLE tenants IN SHARE ROW EXCLUSIVE MODE`); err != nil {
		return repository.Tenant{}, err
	}
	row := tx.QueryRowContext(ctx, `
 INSERT INTO tenants (client_name,linux_user,base_path,status,agent_id,system_id,unix_uid)
 SELECT $1,$2,$3,$4,$5,$2,COALESCE(MAX(unix_uid)+1,$6)
 FROM tenants WHERE unix_uid BETWEEN $6 AND $7
 HAVING COALESCE(MAX(unix_uid)+1,$6) <= $7
 RETURNING id,client_name,system_id,unix_uid,status,service_status_job_id,agent_id,created_at,updated_at
 `, t.ClientName, systemID, repository.TenantBasePath(systemID), t.Status, t.AgentID, minUID, maxUID)
	created, err := scanTenant(row)
	if err != nil {
		return repository.Tenant{}, err
	}
	return created, tx.Commit()
}
func (r *tenantRepo) Update(ctx context.Context, t repository.Tenant) (repository.Tenant, error) {
	row := r.db.QueryRowContext(ctx, `UPDATE tenants SET client_name=$1,agent_id=$2,updated_at=NOW() WHERE id=$3 RETURNING id,client_name,system_id,unix_uid,status,service_status_job_id,agent_id,created_at,updated_at`, t.ClientName, t.AgentID, t.ID)
	return scanTenant(row)
}
func (r *tenantRepo) ConfirmServiceStatus(ctx context.Context, tenantID, jobID int64, status string) error {
	_, err := r.db.ExecContext(ctx, `UPDATE tenants SET status = $1, service_status_job_id = $2, updated_at = NOW() WHERE id = $3 AND service_status_job_id <= $2`, status, jobID, tenantID)
	return err
}

func (r *tenantRepo) ByID(ctx context.Context, id int64) (repository.Tenant, error) {
	row := repository.DatabaseConn(ctx, r.db).QueryRowContext(ctx, `SELECT id,client_name,system_id,unix_uid,status,service_status_job_id,agent_id,created_at,updated_at FROM tenants WHERE id=$1`, id)
	return scanTenant(row)
}
func (r *tenantRepo) ByClientName(ctx context.Context, cn string) (repository.Tenant, error) {
	row := r.db.QueryRowContext(ctx, `SELECT id,client_name,system_id,unix_uid,status,service_status_job_id,agent_id,created_at,updated_at FROM tenants WHERE client_name=$1`, cn)
	return scanTenant(row)
}
func (r *tenantRepo) List(ctx context.Context) ([]repository.Tenant, error) {
	rows, err := r.db.QueryContext(ctx, `SELECT id,client_name,system_id,unix_uid,status,service_status_job_id,agent_id,created_at,updated_at FROM tenants ORDER BY id DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []repository.Tenant
	for rows.Next() {
		t, err := scanTenant(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}
func scanTenant(s interface{ Scan(dest ...any) error }) (repository.Tenant, error) {
	var t repository.Tenant
	var agentID sql.NullInt64
	err := s.Scan(&t.ID, &t.ClientName, &t.SystemID, &t.UnixUID, &t.Status, &t.ServiceStatusJobID, &agentID, &t.CreatedAt, &t.UpdatedAt)
	if agentID.Valid {
		t.AgentID = &agentID.Int64
	}
	t.LinuxUser = t.SystemID
	t.BasePath = repository.TenantBasePath(t.SystemID)
	return t, err
}

// --- Session ---

func (r *sessionRepo) Create(ctx context.Context, s repository.Session) (repository.Session, error) {
	row := r.db.QueryRowContext(ctx, `INSERT INTO sessions (user_id,token_id,csrf_token,expires_at,last_seen_at,remote_addr,user_agent,impersonate) VALUES ($1,$2,$3,$4,$5,$6,$7,$8) RETURNING id,user_id,token_id,csrf_token,expires_at,last_seen_at,created_at,remote_addr,user_agent,impersonate`, s.UserID, s.TokenID, s.CSRFToken, s.ExpiresAt, s.LastSeenAt, s.RemoteAddr, s.UserAgent, s.Impersonate)
	return scanSession(row)
}
func (r *sessionRepo) ByTokenID(ctx context.Context, tokenID string) (repository.Session, error) {
	row := r.db.QueryRowContext(ctx, `SELECT id,user_id,token_id,csrf_token,expires_at,last_seen_at,created_at,remote_addr,user_agent,impersonate FROM sessions WHERE token_id=$1`, tokenID)
	return scanSession(row)
}
func (r *sessionRepo) TouchByTokenID(ctx context.Context, tokenID string) error {
	_, err := r.db.ExecContext(ctx, `UPDATE sessions SET last_seen_at=NOW() WHERE token_id=$1`, tokenID)
	return err
}
func (r *sessionRepo) DeleteByTokenID(ctx context.Context, tokenID string) error {
	_, err := r.db.ExecContext(ctx, `DELETE FROM sessions WHERE token_id=$1`, tokenID)
	return err
}
func (r *sessionRepo) DeleteExpired(ctx context.Context) (int64, error) {
	res, err := r.db.ExecContext(ctx, `DELETE FROM sessions WHERE expires_at <= NOW()`)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}
func scanSession(s interface{ Scan(dest ...any) error }) (repository.Session, error) {
	var sess repository.Session
	err := s.Scan(&sess.ID, &sess.UserID, &sess.TokenID, &sess.CSRFToken, &sess.ExpiresAt, &sess.LastSeenAt, &sess.CreatedAt, &sess.RemoteAddr, &sess.UserAgent, &sess.Impersonate)
	return sess, err
}

// --- AuthFactor ---

func (r *authFactorRepo) Create(ctx context.Context, f repository.AuthFactor) (repository.AuthFactor, error) {
	row := r.db.QueryRowContext(ctx, `INSERT INTO auth_factors (user_id,type,secret,public_key,enabled) VALUES ($1,$2,$3,$4,$5) RETURNING id,user_id,type,secret,public_key,enabled,created_at,updated_at`, f.UserID, f.Type, f.Secret, f.PublicKey, f.Enabled)
	return scanAuthFactor(row)
}
func (r *authFactorRepo) ByID(ctx context.Context, id int64) (repository.AuthFactor, error) {
	row := r.db.QueryRowContext(ctx, `SELECT id,user_id,type,secret,public_key,enabled,created_at,updated_at FROM auth_factors WHERE id=$1`, id)
	return scanAuthFactor(row)
}
func (r *authFactorRepo) ListByUserID(ctx context.Context, userID int64) ([]repository.AuthFactor, error) {
	rows, err := r.db.QueryContext(ctx, `SELECT id,user_id,type,secret,public_key,enabled,created_at,updated_at FROM auth_factors WHERE user_id=$1 ORDER BY id DESC`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []repository.AuthFactor
	for rows.Next() {
		f, err := scanAuthFactor(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, f)
	}
	return out, rows.Err()
}
func (r *authFactorRepo) EnableFirstTOTP(ctx context.Context, userID, factorID int64) (bool, error) {
	tx, err := r.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	// Serialize bootstrap attempts for this user, then check factors in a fresh statement.
	var lockedID int64
	if err := tx.QueryRowContext(ctx, `SELECT id FROM users WHERE id = $1 FOR NO KEY UPDATE`, userID).Scan(&lockedID); err != nil {
		return false, err
	}
	result, err := tx.ExecContext(ctx, `UPDATE auth_factors SET enabled = TRUE, updated_at = NOW()
 WHERE id = $1 AND user_id = $2 AND type = 'totp'
 AND NOT EXISTS (SELECT 1 FROM auth_factors WHERE user_id = $2 AND enabled AND type IN ('totp', 'webauthn'))`,
		factorID, userID)
	if err != nil {
		return false, err
	}
	count, err := result.RowsAffected()
	if err != nil {
		return false, err
	}
	return count == 1, tx.Commit()
}

func (r *authFactorRepo) SetEnabled(ctx context.Context, id int64, enabled bool) error {
	_, err := r.db.ExecContext(ctx, `UPDATE auth_factors SET enabled=$1,updated_at=NOW() WHERE id=$2`, enabled, id)
	return err
}
func scanAuthFactor(s interface{ Scan(dest ...any) error }) (repository.AuthFactor, error) {
	var f repository.AuthFactor
	err := s.Scan(&f.ID, &f.UserID, &f.Type, &f.Secret, &f.PublicKey, &f.Enabled, &f.CreatedAt, &f.UpdatedAt)
	return f, err
}

// --- SFTPSetting ---

func (r *sftpSettingRepo) ByTenantID(ctx context.Context, tenantID int64) (repository.SFTPSetting, error) {
	var s repository.SFTPSetting
	row := r.db.QueryRowContext(ctx, `SELECT id,tenant_id,password_auth_enabled,last_password_rotation_at,updated_at FROM sftp_settings WHERE tenant_id=$1`, tenantID)
	err := row.Scan(&s.ID, &s.TenantID, &s.PasswordAuthEnabled, &s.LastPasswordRotationAt, &s.UpdatedAt)
	return s, err
}
func (r *sftpSettingRepo) Upsert(ctx context.Context, s repository.SFTPSetting) (repository.SFTPSetting, error) {
	_, err := r.db.ExecContext(ctx, `INSERT INTO sftp_settings (tenant_id,password_auth_enabled,last_password_rotation_at) VALUES ($1,$2,$3) ON CONFLICT(tenant_id) DO UPDATE SET password_auth_enabled=EXCLUDED.password_auth_enabled,last_password_rotation_at=EXCLUDED.last_password_rotation_at,updated_at=NOW()`, s.TenantID, s.PasswordAuthEnabled, s.LastPasswordRotationAt)
	if err != nil {
		return repository.SFTPSetting{}, err
	}
	return r.ByTenantID(ctx, s.TenantID)
}

// --- SSHKey ---

func (r *sshKeyRepo) Create(ctx context.Context, k repository.SSHKey) (repository.SSHKey, error) {
	var out repository.SSHKey
	row := r.db.QueryRowContext(ctx, `INSERT INTO ssh_keys (tenant_id,label,key_body,fingerprint) VALUES ($1,$2,$3,$4) RETURNING id,tenant_id,label,key_body,fingerprint,created_at`, k.TenantID, k.Label, k.KeyBody, k.Fingerprint)
	err := row.Scan(&out.ID, &out.TenantID, &out.Label, &out.KeyBody, &out.Fingerprint, &out.CreatedAt)
	return out, err
}
func (r *sshKeyRepo) ByID(ctx context.Context, id int64) (repository.SSHKey, error) {
	var k repository.SSHKey
	row := r.db.QueryRowContext(ctx, `SELECT id,tenant_id,label,key_body,fingerprint,created_at FROM ssh_keys WHERE id=$1`, id)
	err := row.Scan(&k.ID, &k.TenantID, &k.Label, &k.KeyBody, &k.Fingerprint, &k.CreatedAt)
	return k, err
}
func (r *sshKeyRepo) DeleteByID(ctx context.Context, id int64) error {
	_, err := r.db.ExecContext(ctx, `DELETE FROM ssh_keys WHERE id=$1`, id)
	return err
}
func (r *sshKeyRepo) ListByTenantID(ctx context.Context, tenantID int64) ([]repository.SSHKey, error) {
	rows, err := r.db.QueryContext(ctx, `SELECT id,tenant_id,label,key_body,fingerprint,created_at FROM ssh_keys WHERE tenant_id=$1 ORDER BY id DESC`, tenantID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []repository.SSHKey
	for rows.Next() {
		var k repository.SSHKey
		if err := rows.Scan(&k.ID, &k.TenantID, &k.Label, &k.KeyBody, &k.Fingerprint, &k.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, k)
	}
	return out, rows.Err()
}

// --- Site ---

func (r *siteRepo) Create(ctx context.Context, s repository.Site) (repository.Site, error) {
	if s.Runtime == "" {
		s.Runtime = "static"
	}
	if s.Path == "" {
		s.Path = "/public/www"
	}
	if s.Metadata == "" {
		s.Metadata = "{}"
	}
	var out repository.Site
	row := r.db.QueryRowContext(ctx, `INSERT INTO sites (tenant_id,name,path,metadata,runtime,runtime_version) VALUES ($1,$2,$3,$4,$5,$6) RETURNING id,tenant_id,name,path,metadata,runtime,runtime_version,created_at,updated_at,deployment_status`, s.TenantID, s.Name, s.Path, s.Metadata, s.Runtime, s.RuntimeVersion)
	err := row.Scan(&out.ID, &out.TenantID, &out.Name, &out.Path, &out.Metadata, &out.Runtime, &out.RuntimeVersion, &out.CreatedAt, &out.UpdatedAt, &out.DeploymentStatus)
	return out, err
}
func (r *siteRepo) ByID(ctx context.Context, id int64) (repository.Site, error) {
	var s repository.Site
	row := r.db.QueryRowContext(ctx, `SELECT id,tenant_id,name,path,metadata,runtime,runtime_version,created_at,updated_at, deployment_status FROM sites WHERE id=$1`, id)
	err := row.Scan(&s.ID, &s.TenantID, &s.Name, &s.Path, &s.Metadata, &s.Runtime, &s.RuntimeVersion, &s.CreatedAt, &s.UpdatedAt, &s.DeploymentStatus)
	return s, err
}
func (r *siteRepo) ListByTenantID(ctx context.Context, tenantID int64) ([]repository.Site, error) {
	rows, err := r.db.QueryContext(ctx, `SELECT id,tenant_id,name,path,metadata,runtime,runtime_version,created_at,updated_at, deployment_status FROM sites WHERE tenant_id=$1 ORDER BY id DESC`, tenantID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []repository.Site
	for rows.Next() {
		var s repository.Site
		if err := rows.Scan(&s.ID, &s.TenantID, &s.Name, &s.Path, &s.Metadata, &s.Runtime, &s.RuntimeVersion, &s.CreatedAt, &s.UpdatedAt, &s.DeploymentStatus); err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

func (r *siteRepo) UpdateRuntime(ctx context.Context, tenantID, siteID int64, runtime, version string) error {
	return r.db.QueryRowContext(ctx, `UPDATE sites SET runtime=$1, runtime_version=$2, updated_at=CURRENT_TIMESTAMP WHERE tenant_id=$3 AND id=$4 RETURNING id`, runtime, version, tenantID, siteID).Scan(&siteID)
}

// --- Domain ---

func (r *domainRepo) Create(ctx context.Context, d repository.Domain) (repository.Domain, error) {
	var out repository.Domain
	row := r.db.QueryRowContext(ctx, `INSERT INTO domains (site_id,hostname,dns_status,active,verification_token,claim_expires_at) VALUES ($1,$2,$3,$4,$5,$6) RETURNING id,site_id,hostname,dns_status,active,verified,created_at, updated_at, verification_token, verification_status, checked_at, routing, claim_expires_at, routing_revision`, d.SiteID, d.Hostname, d.DNSStatus, d.Active, d.VerificationToken, d.ClaimExpiresAt)
	err := row.Scan(&out.ID, &out.SiteID, &out.Hostname, &out.DNSStatus, &out.Active, &out.Verified, &out.CreatedAt, &out.UpdatedAt, &out.VerificationToken, &out.VerificationStatus, &out.CheckedAt, &out.Routing, &out.ClaimExpiresAt, &out.RoutingRevision)
	err = out.DecodeRouting(err)
	return out, domainClaimError(err)
}
func (r *domainRepo) ByID(ctx context.Context, id int64) (repository.Domain, error) {
	var d repository.Domain
	row := r.db.QueryRowContext(ctx, `SELECT id,site_id,hostname,dns_status,active,verified,created_at, updated_at, verification_token, verification_status, checked_at, routing, claim_expires_at, routing_revision FROM domains WHERE id=$1`, id)
	err := row.Scan(&d.ID, &d.SiteID, &d.Hostname, &d.DNSStatus, &d.Active, &d.Verified, &d.CreatedAt, &d.UpdatedAt, &d.VerificationToken, &d.VerificationStatus, &d.CheckedAt, &d.Routing, &d.ClaimExpiresAt, &d.RoutingRevision)
	err = d.DecodeRouting(err)
	return d, err
}
func (r *domainRepo) ListBySiteID(ctx context.Context, siteID int64) ([]repository.Domain, error) {
	rows, err := r.db.QueryContext(ctx, `SELECT id,site_id,hostname,dns_status,active,verified,created_at, updated_at, verification_token, verification_status, checked_at, routing, claim_expires_at, routing_revision FROM domains WHERE site_id=$1 ORDER BY id DESC`, siteID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []repository.Domain
	for rows.Next() {
		var d repository.Domain
		if err := rows.Scan(&d.ID, &d.SiteID, &d.Hostname, &d.DNSStatus, &d.Active, &d.Verified, &d.CreatedAt, &d.UpdatedAt, &d.VerificationToken, &d.VerificationStatus, &d.CheckedAt, &d.Routing, &d.ClaimExpiresAt, &d.RoutingRevision); err != nil {
			return nil, err
		}
		if err := d.DecodeRouting(nil); err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}
func (r *domainRepo) DeleteByID(ctx context.Context, id int64) error {
	_, err := r.db.ExecContext(ctx, `DELETE FROM domains WHERE id=$1`, id)
	return err
}
func (r *domainRepo) UpdateDNSStatus(ctx context.Context, id int64, status string) error {
	_, err := r.db.ExecContext(ctx, `UPDATE domains SET dns_status=$1,updated_at=NOW() WHERE id=$2`, status, id)
	return err
}

func (r *emailForwardRuleRepo) Create(ctx context.Context, e repository.EmailForwardRule) (repository.EmailForwardRule, error) {
	var out repository.EmailForwardRule
	var domainID sql.NullInt64
	row := r.db.QueryRowContext(ctx, `INSERT INTO email_forward_rules (tenant_id,domain_id,source,destination,enabled) VALUES ($1,$2,$3,$4,$5) RETURNING id,tenant_id,domain_id,source,destination,enabled,created_at,updated_at`, e.TenantID, e.DomainID, e.Source, e.Destination, e.Enabled)
	err := row.Scan(&out.ID, &out.TenantID, &domainID, &out.Source, &out.Destination, &out.Enabled, &out.CreatedAt, &out.UpdatedAt)
	if domainID.Valid {
		out.DomainID = &domainID.Int64
	}
	return out, err
}
func (r *emailForwardRuleRepo) ByID(ctx context.Context, id int64) (repository.EmailForwardRule, error) {
	var e repository.EmailForwardRule
	var domainID sql.NullInt64
	row := r.db.QueryRowContext(ctx, `SELECT id,tenant_id,domain_id,source,destination,enabled,created_at,updated_at FROM email_forward_rules WHERE id=$1`, id)
	err := row.Scan(&e.ID, &e.TenantID, &domainID, &e.Source, &e.Destination, &e.Enabled, &e.CreatedAt, &e.UpdatedAt)
	if domainID.Valid {
		e.DomainID = &domainID.Int64
	}
	return e, err
}
func (r *emailForwardRuleRepo) Update(ctx context.Context, e repository.EmailForwardRule) (repository.EmailForwardRule, error) {
	_, err := r.db.ExecContext(ctx, `UPDATE email_forward_rules SET domain_id=$1,source=$2,destination=$3,enabled=$4,updated_at=NOW() WHERE id=$5`, e.DomainID, e.Source, e.Destination, e.Enabled, e.ID)
	if err != nil {
		return repository.EmailForwardRule{}, err
	}
	return r.ByID(ctx, e.ID)
}
func (r *emailForwardRuleRepo) DeleteByID(ctx context.Context, id int64) error {
	_, err := r.db.ExecContext(ctx, `DELETE FROM email_forward_rules WHERE id=$1`, id)
	return err
}
func (r *emailForwardRuleRepo) ListByTenantID(ctx context.Context, tenantID int64) ([]repository.EmailForwardRule, error) {
	rows, err := repository.DatabaseConn(ctx, r.db).QueryContext(ctx, `SELECT id,tenant_id,domain_id,source,destination,enabled,created_at,updated_at FROM email_forward_rules WHERE tenant_id=$1 ORDER BY id DESC`, tenantID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []repository.EmailForwardRule
	for rows.Next() {
		var e repository.EmailForwardRule
		var domainID sql.NullInt64
		if err := rows.Scan(&e.ID, &e.TenantID, &domainID, &e.Source, &e.Destination, &e.Enabled, &e.CreatedAt, &e.UpdatedAt); err != nil {
			return nil, err
		}
		if domainID.Valid {
			e.DomainID = &domainID.Int64
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// --- Job ---

func (r *jobRepo) Create(ctx context.Context, j repository.Job) (repository.Job, error) {
	if j.MaxAttempts < 1 {
		j.MaxAttempts = 3
	}
	var out repository.Job
	var tenantID sql.NullInt64
	var nextRunAt, startedAt, finishedAt sql.NullTime
	var errMsg sql.NullString
	row := repository.DatabaseConn(ctx, r.db).QueryRowContext(ctx, `INSERT INTO jobs (type,attempts,max_attempts,actor_id,tenant_id,payload,status,next_run_at,started_at,finished_at,error) VALUES ($1,$2,$3,$4,$5,$6,$7,COALESCE($8,NOW()),$9,$10,$11) RETURNING id,type,attempts,max_attempts,actor_id,tenant_id,payload,status,next_run_at,started_at,finished_at,error,created_at,updated_at`, j.Type, j.Attempts, j.MaxAttempts, j.ActorID, j.TenantID, j.Payload, j.Status, j.NextRunAt, j.StartedAt, j.FinishedAt, j.Error)
	err := row.Scan(&out.ID, &out.Type, &out.Attempts, &out.MaxAttempts, &out.ActorID, &tenantID, &out.Payload, &out.Status, &nextRunAt, &startedAt, &finishedAt, &errMsg, &out.CreatedAt, &out.UpdatedAt)
	if tenantID.Valid {
		out.TenantID = &tenantID.Int64
	}
	if nextRunAt.Valid {
		out.NextRunAt = &nextRunAt.Time
	}
	if startedAt.Valid {
		out.StartedAt = &startedAt.Time
	}
	if finishedAt.Valid {
		out.FinishedAt = &finishedAt.Time
	}
	if errMsg.Valid {
		out.Error = &errMsg.String
	}
	return out, err
}
func (r *jobRepo) ByID(ctx context.Context, id int64) (repository.Job, error) {
	var j repository.Job
	var tenantID sql.NullInt64
	var nextRunAt, startedAt, finishedAt sql.NullTime
	var errMsg sql.NullString
	row := repository.DatabaseConn(ctx, r.db).QueryRowContext(ctx, `SELECT id,type,attempts,max_attempts,actor_id,tenant_id,payload,status,next_run_at,started_at,finished_at,error,created_at,updated_at FROM jobs WHERE id=$1`, id)
	err := row.Scan(&j.ID, &j.Type, &j.Attempts, &j.MaxAttempts, &j.ActorID, &tenantID, &j.Payload, &j.Status, &nextRunAt, &startedAt, &finishedAt, &errMsg, &j.CreatedAt, &j.UpdatedAt)
	if tenantID.Valid {
		j.TenantID = &tenantID.Int64
	}
	if nextRunAt.Valid {
		j.NextRunAt = &nextRunAt.Time
	}
	if startedAt.Valid {
		j.StartedAt = &startedAt.Time
	}
	if finishedAt.Valid {
		j.FinishedAt = &finishedAt.Time
	}
	if errMsg.Valid {
		j.Error = &errMsg.String
	}
	return j, err
}
func (r *jobRepo) ClaimNextPending(ctx context.Context) (repository.Job, error) {
	return r.claim(ctx, false)
}

func (r *jobRepo) ClaimBackup(ctx context.Context) (repository.Job, error) {
	return r.claim(ctx, true)
}

func (r *jobRepo) claim(ctx context.Context, backup bool) (repository.Job, error) {

	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return repository.Job{}, err
	}
	defer tx.Rollback()
	var j repository.Job
	var tenantID sql.NullInt64
	var nextRunAt, startedAt, finishedAt sql.NullTime
	var errMsg sql.NullString
	row := tx.QueryRowContext(ctx, `SELECT id,type,attempts,max_attempts,actor_id,tenant_id,payload,status,next_run_at,started_at,finished_at,error,created_at,updated_at FROM jobs WHERE ((type IN ('backup_run','backup_restore')) = $1) AND ((status='pending' AND next_run_at<=NOW())
        OR (status='running' AND COALESCE(started_at,updated_at)<=NOW()-(CASE WHEN jobs.type IN ('backup_run','backup_restore') THEN INTERVAL '125 minutes' ELSE INTERVAL '10 minutes' END)))
    AND NOT EXISTS (SELECT 1 FROM jobs earlier WHERE earlier.tenant_id=jobs.tenant_id
        AND earlier.id<>jobs.id
        AND ((earlier.status='running' AND (earlier.id<jobs.id OR COALESCE(earlier.started_at,earlier.updated_at)>NOW()-(CASE WHEN earlier.type IN ('backup_run','backup_restore') THEN INTERVAL '125 minutes' ELSE INTERVAL '10 minutes' END)))
          OR (earlier.status='pending' AND earlier.id<jobs.id)))
    ORDER BY id ASC LIMIT 1 FOR UPDATE SKIP LOCKED`, backup)
	if err := row.Scan(&j.ID, &j.Type, &j.Attempts, &j.MaxAttempts, &j.ActorID, &tenantID, &j.Payload, &j.Status, &nextRunAt, &startedAt, &finishedAt, &errMsg, &j.CreatedAt, &j.UpdatedAt); err != nil {
		return repository.Job{}, err
	}
	if tenantID.Valid {
		j.TenantID = &tenantID.Int64
	}
	if nextRunAt.Valid {
		j.NextRunAt = &nextRunAt.Time
	}
	if startedAt.Valid {
		j.StartedAt = &startedAt.Time
	}
	if finishedAt.Valid {
		j.FinishedAt = &finishedAt.Time
	}
	if errMsg.Valid {
		j.Error = &errMsg.String
	}
	if _, err := tx.ExecContext(ctx, `UPDATE jobs SET status='running',attempts=attempts+CASE WHEN $2 THEN 1 ELSE 0 END,started_at=NOW(),updated_at=NOW() WHERE id=$1`, j.ID, backup); err != nil {
		return repository.Job{}, err
	}
	if err := tx.Commit(); err != nil {
		return repository.Job{}, err
	}
	if backup {
		j.Attempts++
	}
	j.Status = repository.JobRunning
	now := time.Now().UTC()
	j.StartedAt = &now
	return j, nil
}
func (r *jobRepo) Finish(ctx context.Context, id int64, status repository.JobStatus, payload string, errMsg *string) error {
	_, err := repository.DatabaseConn(ctx, r.db).ExecContext(ctx, `UPDATE jobs SET status=$1,payload=$2,error=$3,finished_at=NOW(),updated_at=NOW() WHERE id=$4`, status, payload, errMsg, id)
	return err
}
func (r *jobRepo) MarkRetry(ctx context.Context, id int64, attempt int, delay time.Duration, errMsg *string) error {
	next := time.Now().UTC().Add(delay)
	_, err := repository.DatabaseConn(ctx, r.db).ExecContext(ctx, `UPDATE jobs SET status='pending',attempts=$1,next_run_at=$2,error=$3,updated_at=NOW() WHERE id=$4`, attempt, next, errMsg, id)
	return err
}
func (r *jobRepo) ListRecent(ctx context.Context, limit int) ([]repository.Job, error) {
	rows, err := r.db.QueryContext(ctx, `SELECT id,type,attempts,max_attempts,actor_id,tenant_id,payload,status,next_run_at,started_at,finished_at,error,created_at,updated_at FROM jobs ORDER BY id DESC LIMIT $1`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []repository.Job
	for rows.Next() {
		var j repository.Job
		var tenantID sql.NullInt64
		var nextRunAt, startedAt, finishedAt sql.NullTime
		var errMsg sql.NullString
		if err := rows.Scan(&j.ID, &j.Type, &j.Attempts, &j.MaxAttempts, &j.ActorID, &tenantID, &j.Payload, &j.Status, &nextRunAt, &startedAt, &finishedAt, &errMsg, &j.CreatedAt, &j.UpdatedAt); err != nil {
			return nil, err
		}
		if tenantID.Valid {
			j.TenantID = &tenantID.Int64
		}
		if nextRunAt.Valid {
			j.NextRunAt = &nextRunAt.Time
		}
		if startedAt.Valid {
			j.StartedAt = &startedAt.Time
		}
		if finishedAt.Valid {
			j.FinishedAt = &finishedAt.Time
		}
		if errMsg.Valid {
			j.Error = &errMsg.String
		}
		out = append(out, j)
	}
	return out, rows.Err()
}

// --- AuditLog ---

func (r *auditLogRepo) Create(ctx context.Context, a repository.AuditLog) (repository.AuditLog, error) {
	var out repository.AuditLog
	var tenantID sql.NullInt64
	var role string
	row := r.db.QueryRowContext(ctx, `INSERT INTO audit_logs (actor_id,actor_role,tenant_id,action,target,result,metadata) VALUES ($1,$2,$3,$4,$5,$6,$7) RETURNING id,actor_id,actor_role,tenant_id,action,target,result,metadata,created_at`, a.ActorID, a.ActorRole, a.TenantID, a.Action, a.Target, a.Result, a.Metadata)
	err := row.Scan(&out.ID, &out.ActorID, &role, &tenantID, &out.Action, &out.Target, &out.Result, &out.Metadata, &out.CreatedAt)
	out.ActorRole = repository.Role(role)
	if tenantID.Valid {
		out.TenantID = &tenantID.Int64
	}
	return out, err
}
func (r *auditLogRepo) ListRecent(ctx context.Context, limit int) ([]repository.AuditLog, error) {
	rows, err := r.db.QueryContext(ctx, `SELECT id,actor_id,actor_role,tenant_id,action,target,result,metadata,created_at FROM audit_logs ORDER BY id DESC LIMIT $1`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []repository.AuditLog
	for rows.Next() {
		var a repository.AuditLog
		var role string
		var tenantID sql.NullInt64
		if err := rows.Scan(&a.ID, &a.ActorID, &role, &tenantID, &a.Action, &a.Target, &a.Result, &a.Metadata, &a.CreatedAt); err != nil {
			return nil, err
		}
		a.ActorRole = repository.Role(role)
		if tenantID.Valid {
			a.TenantID = &tenantID.Int64
		}
		out = append(out, a)
	}
	return out, rows.Err()
}
func (r *auditLogRepo) DeleteOlderThanDays(ctx context.Context, days int) (int64, error) {
	res, err := r.db.ExecContext(ctx, `DELETE FROM audit_logs WHERE created_at < NOW() - INTERVAL '1 day' * $1`, days)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// --- FeatureToggle ---

func (r *featureToggleRepo) ListByTenantID(ctx context.Context, tenantID int64) ([]repository.FeatureToggle, error) {
	rows, err := repository.DatabaseConn(ctx, r.db).QueryContext(ctx, `SELECT id,tenant_id,feature_name,enabled,limit_value,created_at,updated_at FROM feature_toggles WHERE tenant_id=$1 ORDER BY feature_name`, tenantID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []repository.FeatureToggle
	for rows.Next() {
		var f repository.FeatureToggle
		if err := rows.Scan(&f.ID, &f.TenantID, &f.FeatureName, &f.Enabled, &f.LimitValue, &f.CreatedAt, &f.UpdatedAt); err != nil {
			return nil, err
		}
		out = append(out, f)
	}
	return out, rows.Err()
}
func (r *featureToggleRepo) Upsert(ctx context.Context, f repository.FeatureToggle) (repository.FeatureToggle, error) {
	_, err := r.db.ExecContext(ctx, `INSERT INTO feature_toggles (tenant_id,feature_name,enabled,limit_value) VALUES ($1,$2,$3,$4) ON CONFLICT(tenant_id,feature_name) DO UPDATE SET enabled=EXCLUDED.enabled,limit_value=EXCLUDED.limit_value,updated_at=NOW()`, f.TenantID, f.FeatureName, f.Enabled, f.LimitValue)
	if err != nil {
		return repository.FeatureToggle{}, err
	}
	var out repository.FeatureToggle
	row := r.db.QueryRowContext(ctx, `SELECT id,tenant_id,feature_name,enabled,limit_value,created_at,updated_at FROM feature_toggles WHERE tenant_id=$1 AND feature_name=$2`, f.TenantID, f.FeatureName)
	err = row.Scan(&out.ID, &out.TenantID, &out.FeatureName, &out.Enabled, &out.LimitValue, &out.CreatedAt, &out.UpdatedAt)
	return out, err
}
func (r *featureToggleRepo) DeleteByTenantIDAndFeature(ctx context.Context, tenantID int64, name string) error {
	_, err := r.db.ExecContext(ctx, `DELETE FROM feature_toggles WHERE tenant_id=$1 AND feature_name=$2`, tenantID, name)
	return err
}

// --- Remaining repositories use same pattern (MailcowDomain, MailcowMailbox, etc.) ---
// For brevity, these delegate to the same SQL as SQLite but with $N placeholders.
// Full implementations would follow the same RETURNING pattern above.

// Stubs for compilation — full implementations follow the patterns above.

func (r *mailcowDomainRepo) Create(ctx context.Context, d repository.MailcowDomain) (repository.MailcowDomain, error) {
	if d.DNSProvider == "" {
		d.DNSProvider = "manual"
	}
	var out repository.MailcowDomain
	row := repository.DatabaseConn(ctx, r.db).QueryRowContext(ctx, `INSERT INTO mailcow_domains (tenant_id,domain_name,mailcow_active,max_mailboxes,max_aliases,quota_mb,dns_provider,dns_token,ownership_override) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9) RETURNING id,tenant_id,domain_name,mailcow_active,max_mailboxes,max_aliases,quota_mb,dns_provider,dns_token,ownership_override,created_at,updated_at`, d.TenantID, d.DomainName, d.MailcowActive, d.MaxMailboxes, d.MaxAliases, d.QuotaMB, d.DNSProvider, d.DNSToken, d.OwnershipOverride)
	err := row.Scan(&out.ID, &out.TenantID, &out.DomainName, &out.MailcowActive, &out.MaxMailboxes, &out.MaxAliases, &out.QuotaMB, &out.DNSProvider, &out.DNSToken, &out.OwnershipOverride, &out.CreatedAt, &out.UpdatedAt)
	return out, err
}
func (r *mailcowDomainRepo) Update(ctx context.Context, d repository.MailcowDomain) (repository.MailcowDomain, error) {
	_, err := repository.DatabaseConn(ctx, r.db).ExecContext(ctx, `UPDATE mailcow_domains SET domain_name=$1,mailcow_active=$2,max_mailboxes=$3,max_aliases=$4,quota_mb=$5,updated_at=NOW() WHERE id=$6`, d.DomainName, d.MailcowActive, d.MaxMailboxes, d.MaxAliases, d.QuotaMB, d.ID)
	if err != nil {
		return repository.MailcowDomain{}, err
	}
	return r.ByID(ctx, d.ID)
}
func (r *mailcowDomainRepo) ByID(ctx context.Context, id int64) (repository.MailcowDomain, error) {
	var d repository.MailcowDomain
	row := repository.DatabaseConn(ctx, r.db).QueryRowContext(ctx, `SELECT id,tenant_id,domain_name,mailcow_active,max_mailboxes,max_aliases,quota_mb,dns_provider,dns_token,ownership_override,created_at,updated_at FROM mailcow_domains WHERE id=$1`, id)
	err := row.Scan(&d.ID, &d.TenantID, &d.DomainName, &d.MailcowActive, &d.MaxMailboxes, &d.MaxAliases, &d.QuotaMB, &d.DNSProvider, &d.DNSToken, &d.OwnershipOverride, &d.CreatedAt, &d.UpdatedAt)
	return d, err
}
func (r *mailcowDomainRepo) ByDomainName(ctx context.Context, name string) (repository.MailcowDomain, error) {
	var d repository.MailcowDomain
	row := repository.DatabaseConn(ctx, r.db).QueryRowContext(ctx, `SELECT id,tenant_id,domain_name,mailcow_active,max_mailboxes,max_aliases,quota_mb,dns_provider,dns_token,ownership_override,created_at,updated_at FROM mailcow_domains WHERE domain_name=$1`, name)
	err := row.Scan(&d.ID, &d.TenantID, &d.DomainName, &d.MailcowActive, &d.MaxMailboxes, &d.MaxAliases, &d.QuotaMB, &d.DNSProvider, &d.DNSToken, &d.OwnershipOverride, &d.CreatedAt, &d.UpdatedAt)
	return d, err
}
func (r *mailcowDomainRepo) ListByTenantID(ctx context.Context, tid int64) ([]repository.MailcowDomain, error) {
	rows, err := repository.DatabaseConn(ctx, r.db).QueryContext(ctx, `SELECT id,tenant_id,domain_name,mailcow_active,max_mailboxes,max_aliases,quota_mb,dns_provider,dns_token,ownership_override,created_at,updated_at FROM mailcow_domains WHERE tenant_id=$1 ORDER BY domain_name`, tid)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []repository.MailcowDomain
	for rows.Next() {
		var d repository.MailcowDomain
		if err := rows.Scan(&d.ID, &d.TenantID, &d.DomainName, &d.MailcowActive, &d.MaxMailboxes, &d.MaxAliases, &d.QuotaMB, &d.DNSProvider, &d.DNSToken, &d.OwnershipOverride, &d.CreatedAt, &d.UpdatedAt); err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}
func (r *mailcowDomainRepo) DeleteByID(ctx context.Context, id int64) error {
	_, err := repository.DatabaseConn(ctx, r.db).ExecContext(ctx, `DELETE FROM mailcow_domains WHERE id=$1`, id)
	return err
}
func (r *mailcowMailboxRepo) Create(ctx context.Context, m repository.MailcowMailbox) (repository.MailcowMailbox, error) {
	var out repository.MailcowMailbox
	row := repository.DatabaseConn(ctx, r.db).QueryRowContext(ctx, `INSERT INTO mailcow_mailboxes (tenant_id,mailcow_domain_id,local_part,display_name,quota_mb,active) VALUES ($1,$2,$3,$4,$5,$6) RETURNING id,tenant_id,mailcow_domain_id,local_part,display_name,quota_mb,active,created_at,updated_at`, m.TenantID, m.MailcowDomainID, m.LocalPart, m.DisplayName, m.QuotaMB, m.Active)
	err := row.Scan(&out.ID, &out.TenantID, &out.MailcowDomainID, &out.LocalPart, &out.DisplayName, &out.QuotaMB, &out.Active, &out.CreatedAt, &out.UpdatedAt)
	return out, err
}
func (r *mailcowMailboxRepo) Update(ctx context.Context, m repository.MailcowMailbox) (repository.MailcowMailbox, error) {
	_, err := repository.DatabaseConn(ctx, r.db).ExecContext(ctx, `UPDATE mailcow_mailboxes SET display_name=$1,quota_mb=$2,active=$3,updated_at=NOW() WHERE id=$4`, m.DisplayName, m.QuotaMB, m.Active, m.ID)
	if err != nil {
		return repository.MailcowMailbox{}, err
	}
	return r.ByID(ctx, m.ID)
}
func (r *mailcowMailboxRepo) ByID(ctx context.Context, id int64) (repository.MailcowMailbox, error) {
	var m repository.MailcowMailbox
	row := repository.DatabaseConn(ctx, r.db).QueryRowContext(ctx, `SELECT id,tenant_id,mailcow_domain_id,local_part,display_name,quota_mb,active,created_at,updated_at FROM mailcow_mailboxes WHERE id=$1`, id)
	err := row.Scan(&m.ID, &m.TenantID, &m.MailcowDomainID, &m.LocalPart, &m.DisplayName, &m.QuotaMB, &m.Active, &m.CreatedAt, &m.UpdatedAt)
	return m, err
}
func (r *mailcowMailboxRepo) ListByDomainID(ctx context.Context, did int64) ([]repository.MailcowMailbox, error) {
	rows, err := repository.DatabaseConn(ctx, r.db).QueryContext(ctx, `SELECT id,tenant_id,mailcow_domain_id,local_part,display_name,quota_mb,active,created_at,updated_at FROM mailcow_mailboxes WHERE mailcow_domain_id=$1 ORDER BY local_part`, did)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []repository.MailcowMailbox
	for rows.Next() {
		var m repository.MailcowMailbox
		if err := rows.Scan(&m.ID, &m.TenantID, &m.MailcowDomainID, &m.LocalPart, &m.DisplayName, &m.QuotaMB, &m.Active, &m.CreatedAt, &m.UpdatedAt); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}
func (r *mailcowMailboxRepo) ListByTenantID(ctx context.Context, tid int64) ([]repository.MailcowMailbox, error) {
	rows, err := repository.DatabaseConn(ctx, r.db).QueryContext(ctx, `SELECT id,tenant_id,mailcow_domain_id,local_part,display_name,quota_mb,active,created_at,updated_at FROM mailcow_mailboxes WHERE tenant_id=$1 ORDER BY local_part`, tid)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []repository.MailcowMailbox
	for rows.Next() {
		var m repository.MailcowMailbox
		if err := rows.Scan(&m.ID, &m.TenantID, &m.MailcowDomainID, &m.LocalPart, &m.DisplayName, &m.QuotaMB, &m.Active, &m.CreatedAt, &m.UpdatedAt); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}
func (r *mailcowMailboxRepo) DeleteByID(ctx context.Context, id int64) error {
	_, err := repository.DatabaseConn(ctx, r.db).ExecContext(ctx, `DELETE FROM mailcow_mailboxes WHERE id=$1`, id)
	return err
}

// --- PasswordResetToken ---
func (r *passwordResetTokenRepo) Create(ctx context.Context, t repository.PasswordResetToken) (repository.PasswordResetToken, error) {
	var out repository.PasswordResetToken
	row := r.db.QueryRowContext(ctx, `INSERT INTO password_reset_tokens (user_id,token,expires_at) VALUES ($1,$2,$3) RETURNING id,user_id,token,expires_at,used,created_at`, t.UserID, t.Token, t.ExpiresAt)
	err := row.Scan(&out.ID, &out.UserID, &out.Token, &out.ExpiresAt, &out.Used, &out.CreatedAt)
	return out, err
}
func (r *passwordResetTokenRepo) ByToken(ctx context.Context, token string) (repository.PasswordResetToken, error) {
	var t repository.PasswordResetToken
	row := r.db.QueryRowContext(ctx, `SELECT id,user_id,token,expires_at,used,created_at FROM password_reset_tokens WHERE token=$1`, token)
	err := row.Scan(&t.ID, &t.UserID, &t.Token, &t.ExpiresAt, &t.Used, &t.CreatedAt)
	return t, err
}
func (r *passwordResetTokenRepo) MarkUsed(ctx context.Context, id int64) error {
	_, err := r.db.ExecContext(ctx, `UPDATE password_reset_tokens SET used=TRUE WHERE id=$1`, id)
	return err
}
func (r *passwordResetTokenRepo) DeleteExpired(ctx context.Context) (int64, error) {
	res, err := r.db.ExecContext(ctx, `DELETE FROM password_reset_tokens WHERE expires_at<=NOW() OR used=TRUE`)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// --- RecoveryCode ---
func (r *recoveryCodeRepo) CreateBatch(ctx context.Context, userID int64, hashes []string) error {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	_, _ = tx.ExecContext(ctx, `DELETE FROM recovery_codes WHERE user_id=$1`, userID)
	for _, h := range hashes {
		if _, err := tx.ExecContext(ctx, `INSERT INTO recovery_codes (user_id,code_hash) VALUES ($1,$2)`, userID, h); err != nil {
			return err
		}
	}
	return tx.Commit()
}
func (r *recoveryCodeRepo) ListUnusedByUserID(ctx context.Context, userID int64) ([]repository.RecoveryCode, error) {
	rows, err := r.db.QueryContext(ctx, `SELECT id,user_id,code_hash,used,created_at FROM recovery_codes WHERE user_id=$1 AND used=FALSE ORDER BY id`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []repository.RecoveryCode
	for rows.Next() {
		var c repository.RecoveryCode
		if err := rows.Scan(&c.ID, &c.UserID, &c.CodeHash, &c.Used, &c.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}
func (r *recoveryCodeRepo) MarkUsed(ctx context.Context, id int64) error {
	result, err := r.db.ExecContext(ctx, `UPDATE recovery_codes SET used = TRUE WHERE id = $1 AND NOT used`, id)
	if err != nil {
		return err
	}
	count, err := result.RowsAffected()
	if err == nil && count == 0 {
		return sql.ErrNoRows
	}
	return err
}
func (r *recoveryCodeRepo) DeleteByUserID(ctx context.Context, userID int64) error {
	_, err := r.db.ExecContext(ctx, `DELETE FROM recovery_codes WHERE user_id=$1`, userID)
	return err
}

// --- ManagedDatabase ---
func (r *managedDatabaseRepo) Create(ctx context.Context, d repository.ManagedDatabase) (repository.ManagedDatabase, error) {
	return r.CreateWithinLimit(ctx, d, 0)
}

func (r *managedDatabaseRepo) CreateWithinLimit(ctx context.Context, d repository.ManagedDatabase, limit int) (repository.ManagedDatabase, error) {
	if repository.DatabaseConn(ctx, r.db) == r.db {
		var err error
		txErr := repository.DatabaseTransaction(ctx, r.db, d.TenantID, true, func(ctx context.Context) error {
			d, err = r.CreateWithinLimit(ctx, d, limit)
			return err
		})
		return d, txErr
	}

	row := repository.DatabaseConn(ctx, r.db).QueryRowContext(ctx, `
 INSERT INTO managed_databases (tenant_id, db_name, size_limit_mb, status, engine)
 SELECT $1, $2, $3, $4, COALESCE(NULLIF($6, ''), 'mysql')
 WHERE $5::bigint <= 0 OR (SELECT COUNT(*) FROM managed_databases WHERE tenant_id = $1) < $5
 RETURNING id, engine, created_at, updated_at
 `, d.TenantID, d.DBName, d.SizeLimitMB, d.Status, limit, d.Engine)
	if err := row.Scan(&d.ID, &d.Engine, &d.CreatedAt, &d.UpdatedAt); err != nil {
		if err == sql.ErrNoRows {
			return repository.ManagedDatabase{}, repository.ErrDatabaseLimit
		}
		return repository.ManagedDatabase{}, err
	}
	return d, nil
}

func (r *managedDatabaseRepo) TenantIDByName(ctx context.Context, name string) (int64, error) {
	var tenantID int64
	err := repository.DatabaseConn(ctx, r.db).QueryRowContext(ctx, `SELECT tenant_id FROM managed_databases WHERE db_name=$1`, name).Scan(&tenantID)
	return tenantID, err
}

func (r *managedDatabaseRepo) ByID(ctx context.Context, id int64) (repository.ManagedDatabase, error) {
	var d repository.ManagedDatabase
	row := repository.DatabaseConn(ctx, r.db).QueryRowContext(ctx, `SELECT id,tenant_id,db_name,size_limit_mb,status,engine,usage_bytes,quota_block_limit_mb,last_job_id,last_error,created_at,updated_at FROM managed_databases WHERE id=$1`, id)
	err := row.Scan(&d.ID, &d.TenantID, &d.DBName, &d.SizeLimitMB, &d.Status, &d.Engine, &d.UsageBytes, &d.QuotaBlockLimitMB, &d.LastJobID, &d.LastError, &d.CreatedAt, &d.UpdatedAt)
	return d, err
}
func (r *managedDatabaseRepo) ListByTenantID(ctx context.Context, tid int64) ([]repository.ManagedDatabase, error) {
	rows, err := repository.DatabaseConn(ctx, r.db).QueryContext(ctx, `SELECT id,tenant_id,db_name,size_limit_mb,status,engine,usage_bytes,quota_block_limit_mb,last_job_id,last_error,created_at,updated_at FROM managed_databases WHERE tenant_id=$1 ORDER BY db_name`, tid)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []repository.ManagedDatabase
	for rows.Next() {
		var d repository.ManagedDatabase
		if err := rows.Scan(&d.ID, &d.TenantID, &d.DBName, &d.SizeLimitMB, &d.Status, &d.Engine, &d.UsageBytes, &d.QuotaBlockLimitMB, &d.LastJobID, &d.LastError, &d.CreatedAt, &d.UpdatedAt); err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}
func (r *managedDatabaseRepo) Update(ctx context.Context, d repository.ManagedDatabase) (repository.ManagedDatabase, error) {
	_, err := repository.DatabaseConn(ctx, r.db).ExecContext(ctx, `UPDATE managed_databases SET size_limit_mb=$1,status=$2,usage_bytes=$3,quota_block_limit_mb=$4,updated_at=NOW() WHERE id=$5`, d.SizeLimitMB, d.Status, d.UsageBytes, d.QuotaBlockLimitMB, d.ID)
	if err != nil {
		return repository.ManagedDatabase{}, err
	}
	return r.ByID(ctx, d.ID)
}
func (r *managedDatabaseRepo) DeleteByID(ctx context.Context, id int64) error {
	_, err := repository.DatabaseConn(ctx, r.db).ExecContext(ctx, `DELETE FROM managed_databases WHERE id=$1`, id)
	return err
}

// --- ManagedDatabaseUser ---
func (r *managedDatabaseUserRepo) Create(ctx context.Context, u repository.ManagedDatabaseUser) (repository.ManagedDatabaseUser, error) {
	var out repository.ManagedDatabaseUser
	row := repository.DatabaseConn(ctx, r.db).QueryRowContext(ctx, `INSERT INTO managed_database_users (tenant_id,username,status,engine,remote_cidrs) VALUES ($1,$2,$3,COALESCE(NULLIF($4, ''), 'mysql'),$5) RETURNING id,tenant_id,username,status,engine,remote_cidrs,last_job_id,last_error,created_at,updated_at`, u.TenantID, u.Username, u.Status, u.Engine, u.RemoteCIDRs)
	err := row.Scan(&out.ID, &out.TenantID, &out.Username, &out.Status, &out.Engine, &out.RemoteCIDRs, &out.LastJobID, &out.LastError, &out.CreatedAt, &out.UpdatedAt)
	return out, err
}
func (r *managedDatabaseUserRepo) TenantIDByName(ctx context.Context, name string) (int64, error) {
	var tenantID int64
	err := repository.DatabaseConn(ctx, r.db).QueryRowContext(ctx, `SELECT tenant_id FROM managed_database_users WHERE username=$1`, name).Scan(&tenantID)
	return tenantID, err
}

func (r *managedDatabaseUserRepo) ByID(ctx context.Context, id int64) (repository.ManagedDatabaseUser, error) {
	var u repository.ManagedDatabaseUser
	row := repository.DatabaseConn(ctx, r.db).QueryRowContext(ctx, `SELECT id,tenant_id,username,status,engine,remote_cidrs,last_job_id,last_error,created_at,updated_at FROM managed_database_users WHERE id=$1`, id)
	err := row.Scan(&u.ID, &u.TenantID, &u.Username, &u.Status, &u.Engine, &u.RemoteCIDRs, &u.LastJobID, &u.LastError, &u.CreatedAt, &u.UpdatedAt)
	return u, err
}
func (r *managedDatabaseUserRepo) ListByTenantID(ctx context.Context, tid int64) ([]repository.ManagedDatabaseUser, error) {
	rows, err := repository.DatabaseConn(ctx, r.db).QueryContext(ctx, `SELECT id,tenant_id,username,status,engine,remote_cidrs,last_job_id,last_error,created_at,updated_at FROM managed_database_users WHERE tenant_id=$1 ORDER BY username`, tid)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []repository.ManagedDatabaseUser
	for rows.Next() {
		var u repository.ManagedDatabaseUser
		if err := rows.Scan(&u.ID, &u.TenantID, &u.Username, &u.Status, &u.Engine, &u.RemoteCIDRs, &u.LastJobID, &u.LastError, &u.CreatedAt, &u.UpdatedAt); err != nil {
			return nil, err
		}
		out = append(out, u)
	}
	return out, rows.Err()
}
func (r *managedDatabaseUserRepo) DeleteByID(ctx context.Context, id int64) error {
	_, err := repository.DatabaseConn(ctx, r.db).ExecContext(ctx, `DELETE FROM managed_database_users WHERE id=$1`, id)
	return err
}

// --- ManagedDatabaseGrant ---
func (r *managedDatabaseGrantRepo) Create(ctx context.Context, g repository.ManagedDatabaseGrant) (repository.ManagedDatabaseGrant, error) {
	var out repository.ManagedDatabaseGrant
	row := repository.DatabaseConn(ctx, r.db).QueryRowContext(ctx, `INSERT INTO managed_database_grants (database_id,user_id,privilege,tenant_id,engine,status) VALUES ($1,$2,$3,(SELECT tenant_id FROM managed_databases WHERE id=$1),(SELECT engine FROM managed_databases WHERE id=$1),COALESCE(NULLIF($4,''),'active')) RETURNING id,database_id,user_id,privilege,status,last_job_id,last_error,created_at`, g.DatabaseID, g.UserID, g.Privilege, g.Status)
	err := row.Scan(&out.ID, &out.DatabaseID, &out.UserID, &out.Privilege, &out.Status, &out.LastJobID, &out.LastError, &out.CreatedAt)
	return out, err
}
func (r *managedDatabaseGrantRepo) ListByDatabaseID(ctx context.Context, dbID int64) ([]repository.ManagedDatabaseGrant, error) {
	rows, err := repository.DatabaseConn(ctx, r.db).QueryContext(ctx, `SELECT id,database_id,user_id,privilege,status,last_job_id,last_error,created_at FROM managed_database_grants WHERE database_id=$1`, dbID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []repository.ManagedDatabaseGrant
	for rows.Next() {
		var g repository.ManagedDatabaseGrant
		if err := rows.Scan(&g.ID, &g.DatabaseID, &g.UserID, &g.Privilege, &g.Status, &g.LastJobID, &g.LastError, &g.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, g)
	}
	return out, rows.Err()
}
func (r *managedDatabaseGrantRepo) ListByUserID(ctx context.Context, uid int64) ([]repository.ManagedDatabaseGrant, error) {
	rows, err := repository.DatabaseConn(ctx, r.db).QueryContext(ctx, `SELECT id,database_id,user_id,privilege,status,last_job_id,last_error,created_at FROM managed_database_grants WHERE user_id=$1`, uid)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []repository.ManagedDatabaseGrant
	for rows.Next() {
		var g repository.ManagedDatabaseGrant
		if err := rows.Scan(&g.ID, &g.DatabaseID, &g.UserID, &g.Privilege, &g.Status, &g.LastJobID, &g.LastError, &g.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, g)
	}
	return out, rows.Err()
}
func (r *managedDatabaseGrantRepo) DeleteByID(ctx context.Context, id int64) error {
	_, err := repository.DatabaseConn(ctx, r.db).ExecContext(ctx, `DELETE FROM managed_database_grants WHERE id=$1`, id)
	return err
}

// --- ResourceUsage ---
func (r *resourceUsageRepo) Create(ctx context.Context, u repository.ResourceUsage) (repository.ResourceUsage, error) {
	row := r.db.QueryRowContext(ctx, `INSERT INTO resource_usage (tenant_id,disk_bytes,disk_limit_bytes,container_count,measured_at) VALUES ($1,$2,$3,$4,$5) RETURNING id`, u.TenantID, u.DiskBytes, u.DiskLimitBytes, u.ContainerCount, u.MeasuredAt)
	err := row.Scan(&u.ID)
	return u, err
}
func (r *resourceUsageRepo) LatestByTenantID(ctx context.Context, tid int64) (repository.ResourceUsage, error) {
	var u repository.ResourceUsage
	row := r.db.QueryRowContext(ctx, `SELECT id,tenant_id,disk_bytes,disk_limit_bytes,container_count,measured_at FROM resource_usage WHERE tenant_id=$1 ORDER BY measured_at DESC LIMIT 1`, tid)
	err := row.Scan(&u.ID, &u.TenantID, &u.DiskBytes, &u.DiskLimitBytes, &u.ContainerCount, &u.MeasuredAt)
	return u, err
}
func (r *resourceUsageRepo) DeleteOlderThanDays(ctx context.Context, days int) (int64, error) {
	res, err := r.db.ExecContext(ctx, `DELETE FROM resource_usage WHERE measured_at < NOW() - INTERVAL '1 day' * $1`, days)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// --- Webhook ---
func (r *webhookRepo) Create(ctx context.Context, w repository.Webhook) (repository.Webhook, error) {
	var out repository.Webhook
	row := r.db.QueryRowContext(ctx, `INSERT INTO webhooks (tenant_id,url,events,secret,active) VALUES ($1,$2,$3,$4,$5) RETURNING id,tenant_id,url,events,secret,active,created_at,updated_at`, w.TenantID, w.URL, w.Events, w.Secret, w.Active)
	err := row.Scan(&out.ID, &out.TenantID, &out.URL, &out.Events, &out.Secret, &out.Active, &out.CreatedAt, &out.UpdatedAt)
	return out, err
}
func (r *webhookRepo) ByID(ctx context.Context, id int64) (repository.Webhook, error) {
	var w repository.Webhook
	row := r.db.QueryRowContext(ctx, `SELECT id,tenant_id,url,events,secret,active,created_at,updated_at FROM webhooks WHERE id=$1`, id)
	err := row.Scan(&w.ID, &w.TenantID, &w.URL, &w.Events, &w.Secret, &w.Active, &w.CreatedAt, &w.UpdatedAt)
	return w, err
}
func (r *webhookRepo) ListByTenantID(ctx context.Context, tid int64) ([]repository.Webhook, error) {
	rows, err := r.db.QueryContext(ctx, `SELECT id,tenant_id,url,events,secret,active,created_at,updated_at FROM webhooks WHERE tenant_id=$1 ORDER BY id DESC`, tid)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []repository.Webhook
	for rows.Next() {
		var w repository.Webhook
		if err := rows.Scan(&w.ID, &w.TenantID, &w.URL, &w.Events, &w.Secret, &w.Active, &w.CreatedAt, &w.UpdatedAt); err != nil {
			return nil, err
		}
		out = append(out, w)
	}
	return out, rows.Err()
}
func (r *webhookRepo) ListByEvent(ctx context.Context, event string) ([]repository.Webhook, error) {
	rows, err := r.db.QueryContext(ctx, `SELECT id,tenant_id,url,events,secret,active,created_at,updated_at FROM webhooks WHERE active=TRUE AND events LIKE '%' || $1 || '%'`, event)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []repository.Webhook
	for rows.Next() {
		var w repository.Webhook
		if err := rows.Scan(&w.ID, &w.TenantID, &w.URL, &w.Events, &w.Secret, &w.Active, &w.CreatedAt, &w.UpdatedAt); err != nil {
			return nil, err
		}
		out = append(out, w)
	}
	return out, rows.Err()
}
func (r *webhookRepo) Update(ctx context.Context, w repository.Webhook) (repository.Webhook, error) {
	_, err := r.db.ExecContext(ctx, `UPDATE webhooks SET url=$1,events=$2,active=$3,updated_at=NOW() WHERE id=$4`, w.URL, w.Events, w.Active, w.ID)
	if err != nil {
		return repository.Webhook{}, err
	}
	return r.ByID(ctx, w.ID)
}
func (r *webhookRepo) DeleteByID(ctx context.Context, id int64) error {
	_, err := r.db.ExecContext(ctx, `DELETE FROM webhooks WHERE id=$1`, id)
	return err
}

// --- BackupLog ---
func (r *backupLogRepo) Create(ctx context.Context, b repository.BackupLog) (repository.BackupLog, error) {
	row := r.db.QueryRowContext(ctx, `INSERT INTO backup_log (type,path,size_bytes,status) VALUES ($1,$2,$3,$4) RETURNING id`, b.Type, b.Path, b.SizeBytes, b.Status)
	err := row.Scan(&b.ID)
	return b, err
}
func (r *backupLogRepo) ListRecent(ctx context.Context, limit int) ([]repository.BackupLog, error) {
	rows, err := r.db.QueryContext(ctx, `SELECT id,type,path,size_bytes,status,created_at FROM backup_log ORDER BY id DESC LIMIT $1`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []repository.BackupLog
	for rows.Next() {
		var b repository.BackupLog
		if err := rows.Scan(&b.ID, &b.Type, &b.Path, &b.SizeBytes, &b.Status, &b.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, b)
	}
	return out, rows.Err()
}

// --- Agent ---

func (r *agentRepo) Create(ctx context.Context, a repository.Agent) (repository.Agent, error) {
	var out repository.Agent
	var lastSeen sql.NullTime
	row := r.db.QueryRowContext(ctx, `INSERT INTO agents (name,url,token,status) VALUES ($1,$2,$3,$4) RETURNING id,name,url,token,status,last_seen_at,created_at,updated_at`, a.Name, a.URL, a.Token, a.Status)
	err := row.Scan(&out.ID, &out.Name, &out.URL, &out.Token, &out.Status, &lastSeen, &out.CreatedAt, &out.UpdatedAt)
	if lastSeen.Valid {
		out.LastSeenAt = &lastSeen.Time
	}
	return out, err
}
func (r *agentRepo) Update(ctx context.Context, a repository.Agent) (repository.Agent, error) {
	_, err := r.db.ExecContext(ctx, `UPDATE agents SET name=$1,url=$2,token=$3,status=$4,updated_at=NOW() WHERE id=$5`, a.Name, a.URL, a.Token, a.Status, a.ID)
	if err != nil {
		return repository.Agent{}, err
	}
	return r.ByID(ctx, a.ID)
}
func (r *agentRepo) ByID(ctx context.Context, id int64) (repository.Agent, error) {
	var a repository.Agent
	var lastSeen sql.NullTime
	row := repository.DatabaseConn(ctx, r.db).QueryRowContext(ctx, `SELECT id,name,url,token,status,last_seen_at,created_at,updated_at FROM agents WHERE id=$1`, id)
	err := row.Scan(&a.ID, &a.Name, &a.URL, &a.Token, &a.Status, &lastSeen, &a.CreatedAt, &a.UpdatedAt)
	if lastSeen.Valid {
		a.LastSeenAt = &lastSeen.Time
	}
	return a, err
}
func (r *agentRepo) List(ctx context.Context) ([]repository.Agent, error) {
	rows, err := r.db.QueryContext(ctx, `SELECT id,name,url,token,status,last_seen_at,created_at,updated_at FROM agents ORDER BY name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []repository.Agent
	for rows.Next() {
		var a repository.Agent
		var lastSeen sql.NullTime
		if err := rows.Scan(&a.ID, &a.Name, &a.URL, &a.Token, &a.Status, &lastSeen, &a.CreatedAt, &a.UpdatedAt); err != nil {
			return nil, err
		}
		if lastSeen.Valid {
			a.LastSeenAt = &lastSeen.Time
		}
		out = append(out, a)
	}
	return out, rows.Err()
}
func (r *agentRepo) DeleteByID(ctx context.Context, id int64) error {
	_, err := r.db.ExecContext(ctx, `DELETE FROM agents WHERE id=$1`, id)
	return err
}
func (r *agentRepo) TouchLastSeen(ctx context.Context, id int64) error {
	_, err := r.db.ExecContext(ctx, `UPDATE agents SET last_seen_at=NOW(),updated_at=NOW() WHERE id=$1`, id)
	return err
}

func (r *managedDatabaseGrantRepo) ByID(ctx context.Context, id int64) (repository.ManagedDatabaseGrant, error) {
	var g repository.ManagedDatabaseGrant
	err := repository.DatabaseConn(ctx, r.db).QueryRowContext(ctx, `SELECT id,database_id,user_id,privilege,status,last_job_id,last_error,created_at FROM managed_database_grants WHERE id=$1`, id).Scan(&g.ID, &g.DatabaseID, &g.UserID, &g.Privilege, &g.Status, &g.LastJobID, &g.LastError, &g.CreatedAt)
	return g, err
}

func (r *managedDatabaseUserRepo) SetRemoteCIDRs(ctx context.Context, id int64, cidrs string) error {
	_, err := repository.DatabaseConn(ctx, r.db).ExecContext(ctx, `UPDATE managed_database_users SET remote_cidrs=$1,updated_at=CURRENT_TIMESTAMP WHERE id=$2`, cidrs, id)
	return err
}
