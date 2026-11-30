package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/emanuele/hostkit/backend/internal/storage/repository"
)

var errNotImplemented = errors.New("not implemented")

func (r *userRepository) Create(ctx context.Context, user repository.User) (repository.User, error) {
	res, err := r.db.ExecContext(ctx, `
	INSERT INTO users (tenant_id, role, username, password_hash, status, created_at, updated_at)
	VALUES (?, ?, ?, ?, ?, CURRENT_TIMESTAMP, CURRENT_TIMESTAMP)
	`, nullableInt64(user.TenantID), user.Role, user.Username, user.PasswordHash, user.Status)
	if err != nil {
		return repository.User{}, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return repository.User{}, err
	}
	return r.ByID(ctx, id)
}

func (r *userRepository) Update(ctx context.Context, user repository.User) (repository.User, error) {
	_, err := r.db.ExecContext(ctx, `
	UPDATE users
	SET tenant_id = ?, role = ?, username = ?, password_hash = ?, status = ?, updated_at = CURRENT_TIMESTAMP
	WHERE id = ?
	`, nullableInt64(user.TenantID), user.Role, user.Username, user.PasswordHash, user.Status, user.ID)
	if err != nil {
		return repository.User{}, err
	}
	return r.ByID(ctx, user.ID)
}

func (r *userRepository) UpdatePasswordHash(ctx context.Context, userID int64, previousHash, newHash string) (bool, error) {
	result, err := r.db.ExecContext(ctx, `UPDATE users SET password_hash = ?, updated_at = CURRENT_TIMESTAMP
 WHERE id = ? AND password_hash = ?`, newHash, userID, previousHash)
	if err != nil {
		return false, err
	}
	count, err := result.RowsAffected()
	return count == 1, err
}

func (r *userRepository) ByID(ctx context.Context, id int64) (repository.User, error) {
	row := r.db.QueryRowContext(ctx, `
	SELECT id, tenant_id, role, username, password_hash, status, created_at, updated_at
	FROM users
	WHERE id = ?
	`, id)
	return scanUser(row)
}

func (r *userRepository) ByUsername(ctx context.Context, username string) (repository.User, error) {
	row := r.db.QueryRowContext(ctx, `
	SELECT id, tenant_id, role, username, password_hash, status, created_at, updated_at
	FROM users
	WHERE username = ?
	`, username)
	return scanUser(row)
}

func (r *userRepository) ListByTenantID(ctx context.Context, tenantID int64) ([]repository.User, error) {
	rows, err := r.db.QueryContext(ctx, `
	SELECT id, tenant_id, role, username, password_hash, status, created_at, updated_at
	FROM users WHERE tenant_id = ? ORDER BY id ASC`, tenantID)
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

func (r *tenantRepository) Create(ctx context.Context, tenant repository.Tenant) (repository.Tenant, error) {
	systemID, minUID, maxUID, err := repository.NewTenantIdentity()
	if err != nil {
		return repository.Tenant{}, err
	}
	res, err := r.db.ExecContext(ctx, `
 INSERT INTO tenants (client_name, linux_user, base_path, status, agent_id, system_id, unix_uid)
 SELECT ?, ?, ?, ?, ?, ?, COALESCE(MAX(unix_uid) + 1, ?)
 FROM tenants WHERE unix_uid BETWEEN ? AND ?
 HAVING COALESCE(MAX(unix_uid) + 1, ?) <= ?
 `, tenant.ClientName, systemID, repository.TenantBasePath(systemID), tenant.Status, nullableInt64(tenant.AgentID), systemID, minUID, minUID, maxUID, minUID, maxUID)
	if err != nil {
		return repository.Tenant{}, err
	}
	if n, err := res.RowsAffected(); err != nil || n == 0 {
		return repository.Tenant{}, fmt.Errorf("tenant UID allocation failed or range exhausted")
	}
	id, err := res.LastInsertId()
	if err != nil {
		return repository.Tenant{}, err
	}
	return r.ByID(ctx, id)
}

func (r *tenantRepository) Update(ctx context.Context, tenant repository.Tenant) (repository.Tenant, error) {
	_, err := r.db.ExecContext(ctx, `
	UPDATE tenants
	SET client_name = ?, agent_id = ?, updated_at = CURRENT_TIMESTAMP
	WHERE id = ?
	`, tenant.ClientName, nullableInt64(tenant.AgentID), tenant.ID)
	if err != nil {
		return repository.Tenant{}, err
	}
	return r.ByID(ctx, tenant.ID)
}

func (r *tenantRepository) ConfirmServiceStatus(ctx context.Context, tenantID, jobID int64, status string) error {
	_, err := r.db.ExecContext(ctx, `UPDATE tenants SET status = ?, service_status_job_id = ?, updated_at = CURRENT_TIMESTAMP WHERE id = ? AND service_status_job_id <= ?`, status, jobID, tenantID, jobID)
	return err
}

func (r *tenantRepository) ByID(ctx context.Context, id int64) (repository.Tenant, error) {
	row := repository.DatabaseConn(ctx, r.db).QueryRowContext(ctx, `
	SELECT id, client_name, system_id, unix_uid, status, service_status_job_id, agent_id, created_at, updated_at
	FROM tenants WHERE id = ?`, id)
	return scanTenant(row)
}

func (r *tenantRepository) ByClientName(ctx context.Context, clientName string) (repository.Tenant, error) {
	row := r.db.QueryRowContext(ctx, `
	SELECT id, client_name, system_id, unix_uid, status, service_status_job_id, agent_id, created_at, updated_at
	FROM tenants WHERE client_name = ?`, clientName)
	return scanTenant(row)
}

func (r *tenantRepository) List(ctx context.Context) ([]repository.Tenant, error) {
	rows, err := r.db.QueryContext(ctx, `
	SELECT id, client_name, system_id, unix_uid, status, service_status_job_id, agent_id, created_at, updated_at
	FROM tenants ORDER BY id DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []repository.Tenant
	for rows.Next() {
		item, err := scanTenant(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, rows.Err()
}

func (r *sessionRepository) Create(ctx context.Context, session repository.Session) (repository.Session, error) {
	res, err := r.db.ExecContext(ctx, `
	INSERT INTO sessions (user_id, token_id, csrf_token, expires_at, last_seen_at, remote_addr, user_agent, impersonate, created_at)
	VALUES (?, ?, ?, ?, ?, ?, ?, ?, CURRENT_TIMESTAMP)
	`, session.UserID, session.TokenID, session.CSRFToken, session.ExpiresAt.UTC(), session.LastSeenAt.UTC(),
		session.RemoteAddr, session.UserAgent, boolToInt(session.Impersonate))
	if err != nil {
		return repository.Session{}, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return repository.Session{}, err
	}
	row := r.db.QueryRowContext(ctx, `
	SELECT id, user_id, token_id, csrf_token, expires_at, last_seen_at, created_at, remote_addr, user_agent, impersonate
	FROM sessions WHERE id = ?`, id)
	return scanSession(row)
}

func (r *sessionRepository) ByTokenID(ctx context.Context, tokenID string) (repository.Session, error) {
	row := r.db.QueryRowContext(ctx, `
	SELECT id, user_id, token_id, csrf_token, expires_at, last_seen_at, created_at, remote_addr, user_agent, impersonate
	FROM sessions
	WHERE token_id = ?`, tokenID)
	return scanSession(row)
}

func (r *sessionRepository) TouchByTokenID(ctx context.Context, tokenID string) error {
	_, err := r.db.ExecContext(ctx, `UPDATE sessions SET last_seen_at = CURRENT_TIMESTAMP WHERE token_id = ?`, tokenID)
	return err
}

func (r *sessionRepository) DeleteByTokenID(ctx context.Context, tokenID string) error {
	_, err := r.db.ExecContext(ctx, `DELETE FROM sessions WHERE token_id = ?`, tokenID)
	return err
}

func (r *sessionRepository) DeleteExpired(ctx context.Context) (int64, error) {
	res, err := r.db.ExecContext(ctx, `DELETE FROM sessions WHERE expires_at <= CURRENT_TIMESTAMP`)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

func (r *authFactorRepository) Create(ctx context.Context, factor repository.AuthFactor) (repository.AuthFactor, error) {
	res, err := r.db.ExecContext(ctx, `
	INSERT INTO auth_factors (user_id, type, secret, public_key, enabled, created_at, updated_at)
	VALUES (?, ?, ?, ?, ?, CURRENT_TIMESTAMP, CURRENT_TIMESTAMP)
	`, factor.UserID, factor.Type, nullableString(factor.Secret), nullableString(factor.PublicKey), boolToInt(factor.Enabled))
	if err != nil {
		return repository.AuthFactor{}, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return repository.AuthFactor{}, err
	}
	return r.ByID(ctx, id)
}

func (r *authFactorRepository) ByID(ctx context.Context, id int64) (repository.AuthFactor, error) {
	row := r.db.QueryRowContext(ctx, `
	SELECT id, user_id, type, secret, public_key, enabled, created_at, updated_at
	FROM auth_factors WHERE id = ?`, id)
	return scanAuthFactor(row)
}

func (r *authFactorRepository) ListByUserID(ctx context.Context, userID int64) ([]repository.AuthFactor, error) {
	rows, err := r.db.QueryContext(ctx, `
	SELECT id, user_id, type, secret, public_key, enabled, created_at, updated_at
	FROM auth_factors
	WHERE user_id = ?
	ORDER BY id DESC`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []repository.AuthFactor
	for rows.Next() {
		factor, err := scanAuthFactor(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, factor)
	}
	return out, rows.Err()
}

func (r *authFactorRepository) EnableFirstTOTP(ctx context.Context, userID, factorID int64) (bool, error) {
	result, err := r.db.ExecContext(ctx, `UPDATE auth_factors SET enabled = 1, updated_at = CURRENT_TIMESTAMP
 WHERE id = ? AND user_id = ? AND type = 'totp'
 AND NOT EXISTS (SELECT 1 FROM auth_factors WHERE user_id = ? AND enabled = 1 AND type IN ('totp', 'webauthn'))`,
		factorID, userID, userID)
	if err != nil {
		return false, err
	}
	count, err := result.RowsAffected()
	return count == 1, err
}

func (r *authFactorRepository) SetEnabled(ctx context.Context, id int64, enabled bool) error {
	_, err := r.db.ExecContext(ctx, `
	UPDATE auth_factors
	SET enabled = ?, updated_at = CURRENT_TIMESTAMP
	WHERE id = ?`, boolToInt(enabled), id)
	return err
}

func (r *sftpSettingRepository) ByTenantID(ctx context.Context, tenantID int64) (repository.SFTPSetting, error) {
	row := r.db.QueryRowContext(ctx, `
	SELECT id, tenant_id, password_auth_enabled, last_password_rotation_at, updated_at
	FROM sftp_settings
	WHERE tenant_id = ?`, tenantID)
	return scanSFTPSetting(row)
}

func (r *sftpSettingRepository) Upsert(ctx context.Context, item repository.SFTPSetting) (repository.SFTPSetting, error) {
	_, err := r.db.ExecContext(ctx, `
	INSERT INTO sftp_settings (tenant_id, password_auth_enabled, last_password_rotation_at, updated_at)
	VALUES (?, ?, ?, CURRENT_TIMESTAMP)
	ON CONFLICT(tenant_id) DO UPDATE SET
		password_auth_enabled = excluded.password_auth_enabled,
		last_password_rotation_at = excluded.last_password_rotation_at,
		updated_at = CURRENT_TIMESTAMP
	`, item.TenantID, boolToInt(item.PasswordAuthEnabled), nullableTime(item.LastPasswordRotationAt))
	if err != nil {
		return repository.SFTPSetting{}, err
	}
	return r.ByTenantID(ctx, item.TenantID)
}

func (r *sshKeyRepository) Create(ctx context.Context, item repository.SSHKey) (repository.SSHKey, error) {
	res, err := r.db.ExecContext(ctx, `
	INSERT INTO ssh_keys (tenant_id, label, key_body, fingerprint, created_at)
	VALUES (?, ?, ?, ?, CURRENT_TIMESTAMP)
	`, item.TenantID, item.Label, item.KeyBody, item.Fingerprint)
	if err != nil {
		return repository.SSHKey{}, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return repository.SSHKey{}, err
	}
	return r.ByID(ctx, id)
}

func (r *sshKeyRepository) ByID(ctx context.Context, id int64) (repository.SSHKey, error) {
	row := r.db.QueryRowContext(ctx, `
	SELECT id, tenant_id, label, key_body, fingerprint, created_at
	FROM ssh_keys WHERE id = ?`, id)
	return scanSSHKey(row)
}

func (r *sshKeyRepository) DeleteByID(ctx context.Context, id int64) error {
	_, err := r.db.ExecContext(ctx, `DELETE FROM ssh_keys WHERE id = ?`, id)
	return err
}

func (r *sshKeyRepository) ListByTenantID(ctx context.Context, tenantID int64) ([]repository.SSHKey, error) {
	rows, err := r.db.QueryContext(ctx, `
	SELECT id, tenant_id, label, key_body, fingerprint, created_at
	FROM ssh_keys
	WHERE tenant_id = ?
	ORDER BY id DESC`, tenantID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []repository.SSHKey
	for rows.Next() {
		item, err := scanSSHKey(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, rows.Err()
}

func (r *siteRepository) Create(ctx context.Context, item repository.Site) (repository.Site, error) {
	if item.Runtime == "" {
		item.Runtime = "static"
	}
	if item.Path == "" {
		item.Path = "/public/www"
	}
	if item.Metadata == "" {
		item.Metadata = "{}"
	}
	res, err := r.db.ExecContext(ctx, `
	INSERT INTO sites (tenant_id, name, path, metadata, runtime, runtime_version, created_at, updated_at)
	VALUES (?, ?, ?, ?, ?, ?, CURRENT_TIMESTAMP, CURRENT_TIMESTAMP)
	`, item.TenantID, item.Name, item.Path, item.Metadata, item.Runtime, item.RuntimeVersion)
	if err != nil {
		return repository.Site{}, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return repository.Site{}, err
	}
	return r.ByID(ctx, id)
}

func (r *siteRepository) ByID(ctx context.Context, id int64) (repository.Site, error) {
	row := r.db.QueryRowContext(ctx, `
	SELECT id, tenant_id, name, path, metadata, runtime, runtime_version, created_at, updated_at, deployment_status
	FROM sites
	WHERE id = ?`, id)
	return scanSite(row)
}

func (r *siteRepository) ListByTenantID(ctx context.Context, tenantID int64) ([]repository.Site, error) {
	rows, err := r.db.QueryContext(ctx, `
	SELECT id, tenant_id, name, path, metadata, runtime, runtime_version, created_at, updated_at, deployment_status
	FROM sites
	WHERE tenant_id = ?
	ORDER BY id DESC`, tenantID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []repository.Site
	for rows.Next() {
		item, err := scanSite(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, rows.Err()
}

func (r *siteRepository) UpdateRuntime(ctx context.Context, tenantID, siteID int64, runtime, version string) error {
	return r.db.QueryRowContext(ctx, `UPDATE sites SET runtime=?, runtime_version=?, updated_at=CURRENT_TIMESTAMP WHERE tenant_id=? AND id=? RETURNING id`, runtime, version, tenantID, siteID).Scan(&siteID)
}

func (r *domainRepository) Create(ctx context.Context, item repository.Domain) (repository.Domain, error) {
	res, err := r.db.ExecContext(ctx, `
	INSERT INTO domains (site_id, hostname, dns_status, active, verification_token, claim_expires_at, created_at, updated_at)
	VALUES (?, ?, ?, ?, ?, ?, CURRENT_TIMESTAMP, CURRENT_TIMESTAMP)
	`, item.SiteID, item.Hostname, item.DNSStatus, boolToInt(item.Active), item.VerificationToken, item.ClaimExpiresAt)
	if err != nil {
		return repository.Domain{}, domainClaimError(err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return repository.Domain{}, err
	}
	return r.ByID(ctx, id)
}

func (r *domainRepository) ByID(ctx context.Context, id int64) (repository.Domain, error) {
	row := r.db.QueryRowContext(ctx, `
	SELECT id, site_id, hostname, dns_status, active, verified, created_at, updated_at, verification_token, verification_status, checked_at, routing, claim_expires_at, routing_revision
	FROM domains
	WHERE id = ?`, id)
	return scanDomain(row)
}

func (r *domainRepository) ListBySiteID(ctx context.Context, siteID int64) ([]repository.Domain, error) {
	rows, err := r.db.QueryContext(ctx, `
	SELECT id, site_id, hostname, dns_status, active, verified, created_at, updated_at, verification_token, verification_status, checked_at, routing, claim_expires_at, routing_revision
	FROM domains
	WHERE site_id = ?
	ORDER BY id DESC`, siteID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []repository.Domain
	for rows.Next() {
		item, err := scanDomain(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, rows.Err()
}

func (r *domainRepository) DeleteByID(ctx context.Context, id int64) error {
	_, err := r.db.ExecContext(ctx, `DELETE FROM domains WHERE id = ?`, id)
	return err
}

func (r *domainRepository) UpdateDNSStatus(ctx context.Context, id int64, status string) error {
	_, err := r.db.ExecContext(ctx, `
	UPDATE domains
	SET dns_status = ?, updated_at = CURRENT_TIMESTAMP
	WHERE id = ?`, status, id)
	return err
}

func (r *emailForwardRuleRepository) Create(ctx context.Context, item repository.EmailForwardRule) (repository.EmailForwardRule, error) {
	res, err := r.db.ExecContext(ctx, `
	INSERT INTO email_forward_rules (tenant_id, domain_id, source, destination, enabled, created_at, updated_at)
	VALUES (?, ?, ?, ?, ?, CURRENT_TIMESTAMP, CURRENT_TIMESTAMP)
	`, item.TenantID, nullableInt64(item.DomainID), item.Source, item.Destination, boolToInt(item.Enabled))
	if err != nil {
		return repository.EmailForwardRule{}, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return repository.EmailForwardRule{}, err
	}
	return r.ByID(ctx, id)
}

func (r *emailForwardRuleRepository) ByID(ctx context.Context, id int64) (repository.EmailForwardRule, error) {
	row := r.db.QueryRowContext(ctx, `
	SELECT id, tenant_id, domain_id, source, destination, enabled, created_at, updated_at
	FROM email_forward_rules
	WHERE id = ?`, id)
	return scanEmailForwardRule(row)
}

func (r *emailForwardRuleRepository) Update(ctx context.Context, item repository.EmailForwardRule) (repository.EmailForwardRule, error) {
	_, err := r.db.ExecContext(ctx, `
	UPDATE email_forward_rules
	SET domain_id = ?, source = ?, destination = ?, enabled = ?, updated_at = CURRENT_TIMESTAMP
	WHERE id = ?`, nullableInt64(item.DomainID), item.Source, item.Destination, boolToInt(item.Enabled), item.ID)
	if err != nil {
		return repository.EmailForwardRule{}, err
	}
	return r.ByID(ctx, item.ID)
}

func (r *emailForwardRuleRepository) DeleteByID(ctx context.Context, id int64) error {
	_, err := r.db.ExecContext(ctx, `DELETE FROM email_forward_rules WHERE id = ?`, id)
	return err
}

func (r *emailForwardRuleRepository) ListByTenantID(ctx context.Context, tenantID int64) ([]repository.EmailForwardRule, error) {
	rows, err := repository.DatabaseConn(ctx, r.db).QueryContext(ctx, `
	SELECT id, tenant_id, domain_id, source, destination, enabled, created_at, updated_at
	FROM email_forward_rules
	WHERE tenant_id = ?
	ORDER BY id DESC`, tenantID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []repository.EmailForwardRule
	for rows.Next() {
		item, err := scanEmailForwardRule(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, rows.Err()
}

func (r *jobRepository) Create(ctx context.Context, job repository.Job) (repository.Job, error) {
	maxAttempts := job.MaxAttempts
	if maxAttempts < 1 {
		maxAttempts = 3
	}
	res, err := repository.DatabaseConn(ctx, r.db).ExecContext(ctx, `
	INSERT INTO jobs (type, attempts, max_attempts, actor_id, tenant_id, payload, status, next_run_at, started_at, finished_at, error, created_at, updated_at)
	VALUES (?, ?, ?, ?, ?, ?, ?, COALESCE(?, CURRENT_TIMESTAMP), ?, ?, ?, CURRENT_TIMESTAMP, CURRENT_TIMESTAMP)
	`, job.Type, job.Attempts, maxAttempts, job.ActorID, nullableInt64(job.TenantID), job.Payload, job.Status, nullableTime(job.NextRunAt), nullableTime(job.StartedAt), nullableTime(job.FinishedAt), nullableString(job.Error))
	if err != nil {
		return repository.Job{}, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return repository.Job{}, err
	}
	return r.ByID(ctx, id)
}

func (r *jobRepository) ByID(ctx context.Context, id int64) (repository.Job, error) {
	row := repository.DatabaseConn(ctx, r.db).QueryRowContext(ctx, `
	SELECT id, type, attempts, max_attempts, actor_id, tenant_id, payload, status, next_run_at, started_at, finished_at, error, created_at, updated_at
	FROM jobs WHERE id = ?`, id)
	return scanJob(row)
}

func (r *jobRepository) ClaimNextPending(ctx context.Context) (repository.Job, error) {
	return r.claim(ctx, false)
}

func (r *jobRepository) ClaimBackup(ctx context.Context) (repository.Job, error) {
	return r.claim(ctx, true)
}

func (r *jobRepository) claim(ctx context.Context, backup bool) (repository.Job, error) {

	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return repository.Job{}, err
	}
	defer tx.Rollback()

	row := tx.QueryRowContext(ctx, `
	SELECT id, type, attempts, max_attempts, actor_id, tenant_id, payload, status, next_run_at, started_at, finished_at, error, created_at, updated_at
	FROM jobs
	WHERE ((type IN ('backup_run','backup_restore')) = ?) AND ((status='pending' AND next_run_at<=CURRENT_TIMESTAMP)
        OR (status='running' AND datetime(COALESCE(started_at,updated_at))<=datetime('now', CASE WHEN jobs.type IN ('backup_run','backup_restore') THEN '-125 minutes' ELSE '-10 minutes' END)))
    AND NOT EXISTS (SELECT 1 FROM jobs earlier WHERE earlier.tenant_id=jobs.tenant_id
        AND earlier.id<>jobs.id
        AND ((earlier.status='running' AND (earlier.id<jobs.id OR datetime(COALESCE(earlier.started_at,earlier.updated_at))>datetime('now', CASE WHEN earlier.type IN ('backup_run','backup_restore') THEN '-125 minutes' ELSE '-10 minutes' END)))
          OR (earlier.status='pending' AND earlier.id<jobs.id)))
	ORDER BY id ASC
	LIMIT 1`, backup)

	job, err := scanJob(row)
	if err != nil {
		return repository.Job{}, err
	}

	if _, err := tx.ExecContext(ctx, `
	UPDATE jobs
	SET status = ?, attempts = attempts + ?, started_at = CURRENT_TIMESTAMP, updated_at = CURRENT_TIMESTAMP
	WHERE id = ?`, repository.JobRunning, backup, job.ID); err != nil {
		return repository.Job{}, err
	}
	if err := tx.Commit(); err != nil {
		return repository.Job{}, err
	}
	if backup {
		job.Attempts++
	}
	job.Status = repository.JobRunning
	now := time.Now().UTC()
	job.StartedAt = &now
	return job, nil
}

func (r *jobRepository) Finish(ctx context.Context, id int64, status repository.JobStatus, payload string, errMsg *string) error {
	_, err := repository.DatabaseConn(ctx, r.db).ExecContext(ctx, `
	UPDATE jobs
	SET status = ?, payload = ?, error = ?, finished_at = CURRENT_TIMESTAMP, updated_at = CURRENT_TIMESTAMP
	WHERE id = ?`, status, payload, nullableString(errMsg), id)
	return err
}

func (r *jobRepository) MarkRetry(ctx context.Context, id int64, attempt int, delay time.Duration, errMsg *string) error {
	next := time.Now().UTC().Add(delay)
	_, err := repository.DatabaseConn(ctx, r.db).ExecContext(ctx, `
	UPDATE jobs
	SET status = ?, attempts = ?, next_run_at = ?, error = ?, updated_at = CURRENT_TIMESTAMP
	WHERE id = ?`, repository.JobPending, attempt, next, nullableString(errMsg), id)
	return err
}

func (r *jobRepository) ListRecent(ctx context.Context, limit int) ([]repository.Job, error) {
	rows, err := r.db.QueryContext(ctx, `
	SELECT id, type, attempts, max_attempts, actor_id, tenant_id, payload, status, next_run_at, started_at, finished_at, error, created_at, updated_at
	FROM jobs
	ORDER BY id DESC
	LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []repository.Job
	for rows.Next() {
		job, err := scanJob(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, job)
	}
	return out, rows.Err()
}

func (r *auditLogRepository) Create(ctx context.Context, entry repository.AuditLog) (repository.AuditLog, error) {
	res, err := r.db.ExecContext(ctx, `
	INSERT INTO audit_logs (actor_id, actor_role, tenant_id, action, target, result, metadata, created_at)
	VALUES (?, ?, ?, ?, ?, ?, ?, CURRENT_TIMESTAMP)
	`, entry.ActorID, entry.ActorRole, nullableInt64(entry.TenantID), entry.Action, entry.Target, entry.Result, entry.Metadata)
	if err != nil {
		return repository.AuditLog{}, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return repository.AuditLog{}, err
	}
	row := r.db.QueryRowContext(ctx, `
	SELECT id, actor_id, actor_role, tenant_id, action, target, result, metadata, created_at
	FROM audit_logs WHERE id = ?`, id)
	return scanAuditLog(row)
}

func (r *auditLogRepository) ListRecent(ctx context.Context, limit int) ([]repository.AuditLog, error) {
	rows, err := r.db.QueryContext(ctx, `
	SELECT id, actor_id, actor_role, tenant_id, action, target, result, metadata, created_at
	FROM audit_logs
	ORDER BY id DESC
	LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []repository.AuditLog
	for rows.Next() {
		entry, err := scanAuditLog(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, entry)
	}
	return out, rows.Err()
}

func (r *auditLogRepository) DeleteOlderThanDays(ctx context.Context, days int) (int64, error) {
	res, err := r.db.ExecContext(ctx, `
	DELETE FROM audit_logs
	WHERE created_at < datetime('now', '-' || ? || ' day')
	`, days)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

func scanUser(scanner interface{ Scan(dest ...any) error }) (repository.User, error) {
	var user repository.User
	var role string
	var tenantID sql.NullInt64
	if err := scanner.Scan(&user.ID, &tenantID, &role, &user.Username, &user.PasswordHash, &user.Status, &user.CreatedAt, &user.UpdatedAt); err != nil {
		return repository.User{}, err
	}
	if tenantID.Valid {
		user.TenantID = &tenantID.Int64
	}
	user.Role = repository.Role(role)
	return user, nil
}

func scanTenant(scanner interface{ Scan(dest ...any) error }) (repository.Tenant, error) {
	var item repository.Tenant
	var agentID sql.NullInt64
	if err := scanner.Scan(&item.ID, &item.ClientName, &item.SystemID, &item.UnixUID, &item.Status, &item.ServiceStatusJobID, &agentID, &item.CreatedAt, &item.UpdatedAt); err != nil {
		return repository.Tenant{}, err
	}
	if agentID.Valid {
		item.AgentID = &agentID.Int64
	}
	item.LinuxUser = item.SystemID
	item.BasePath = repository.TenantBasePath(item.SystemID)
	return item, nil
}

func scanSession(scanner interface{ Scan(dest ...any) error }) (repository.Session, error) {
	var session repository.Session
	var impersonate int
	if err := scanner.Scan(&session.ID, &session.UserID, &session.TokenID, &session.CSRFToken, &session.ExpiresAt, &session.LastSeenAt, &session.CreatedAt, &session.RemoteAddr, &session.UserAgent, &impersonate); err != nil {
		return repository.Session{}, err
	}
	session.Impersonate = impersonate == 1
	return session, nil
}

func scanAuthFactor(scanner interface{ Scan(dest ...any) error }) (repository.AuthFactor, error) {
	var factor repository.AuthFactor
	var secret sql.NullString
	var publicKey sql.NullString
	var enabled int
	if err := scanner.Scan(&factor.ID, &factor.UserID, &factor.Type, &secret, &publicKey, &enabled, &factor.CreatedAt, &factor.UpdatedAt); err != nil {
		return repository.AuthFactor{}, err
	}
	if secret.Valid {
		factor.Secret = &secret.String
	}
	if publicKey.Valid {
		factor.PublicKey = &publicKey.String
	}
	factor.Enabled = enabled == 1
	return factor, nil
}

func scanAuditLog(scanner interface{ Scan(dest ...any) error }) (repository.AuditLog, error) {
	var logEntry repository.AuditLog
	var actorRole string
	var tenantID sql.NullInt64
	if err := scanner.Scan(&logEntry.ID, &logEntry.ActorID, &actorRole, &tenantID, &logEntry.Action, &logEntry.Target, &logEntry.Result, &logEntry.Metadata, &logEntry.CreatedAt); err != nil {
		return repository.AuditLog{}, err
	}
	logEntry.ActorRole = repository.Role(actorRole)
	if tenantID.Valid {
		logEntry.TenantID = &tenantID.Int64
	}
	return logEntry, nil
}

func scanSFTPSetting(scanner interface{ Scan(dest ...any) error }) (repository.SFTPSetting, error) {
	var item repository.SFTPSetting
	var enabled int
	var lastRotation sql.NullTime
	if err := scanner.Scan(&item.ID, &item.TenantID, &enabled, &lastRotation, &item.UpdatedAt); err != nil {
		return repository.SFTPSetting{}, err
	}
	item.PasswordAuthEnabled = enabled == 1
	if lastRotation.Valid {
		t := lastRotation.Time
		item.LastPasswordRotationAt = &t
	}
	return item, nil
}

func scanSSHKey(scanner interface{ Scan(dest ...any) error }) (repository.SSHKey, error) {
	var item repository.SSHKey
	if err := scanner.Scan(&item.ID, &item.TenantID, &item.Label, &item.KeyBody, &item.Fingerprint, &item.CreatedAt); err != nil {
		return repository.SSHKey{}, err
	}
	return item, nil
}

func scanSite(scanner interface{ Scan(dest ...any) error }) (repository.Site, error) {
	var item repository.Site
	if err := scanner.Scan(&item.ID, &item.TenantID, &item.Name, &item.Path, &item.Metadata, &item.Runtime, &item.RuntimeVersion, &item.CreatedAt, &item.UpdatedAt, &item.DeploymentStatus); err != nil {
		return repository.Site{}, err
	}
	return item, nil
}

func scanDomain(scanner interface{ Scan(dest ...any) error }) (repository.Domain, error) {
	var item repository.Domain
	var active int
	if err := scanner.Scan(&item.ID, &item.SiteID, &item.Hostname, &item.DNSStatus, &active, &item.Verified, &item.CreatedAt, &item.UpdatedAt, &item.VerificationToken, &item.VerificationStatus, &item.CheckedAt, &item.Routing, &item.ClaimExpiresAt, &item.RoutingRevision); err != nil {
		return repository.Domain{}, err
	}
	item.Active = active == 1
	err := item.DecodeRouting(nil)
	return item, err
}

func scanEmailForwardRule(scanner interface{ Scan(dest ...any) error }) (repository.EmailForwardRule, error) {
	var item repository.EmailForwardRule
	var domainID sql.NullInt64
	var enabled int
	if err := scanner.Scan(&item.ID, &item.TenantID, &domainID, &item.Source, &item.Destination, &enabled, &item.CreatedAt, &item.UpdatedAt); err != nil {
		return repository.EmailForwardRule{}, err
	}
	if domainID.Valid {
		item.DomainID = &domainID.Int64
	}
	item.Enabled = enabled == 1
	return item, nil
}

func scanJob(scanner interface{ Scan(dest ...any) error }) (repository.Job, error) {
	var job repository.Job
	var status string
	var tenantID sql.NullInt64
	var nextRunAt sql.NullTime
	var startedAt sql.NullTime
	var finishedAt sql.NullTime
	var errMsg sql.NullString
	if err := scanner.Scan(&job.ID, &job.Type, &job.Attempts, &job.MaxAttempts, &job.ActorID, &tenantID, &job.Payload, &status, &nextRunAt, &startedAt, &finishedAt, &errMsg, &job.CreatedAt, &job.UpdatedAt); err != nil {
		return repository.Job{}, err
	}
	job.Status = repository.JobStatus(status)
	if tenantID.Valid {
		job.TenantID = &tenantID.Int64
	}
	if nextRunAt.Valid {
		t := nextRunAt.Time
		job.NextRunAt = &t
	}
	if startedAt.Valid {
		t := startedAt.Time
		job.StartedAt = &t
	}
	if finishedAt.Valid {
		t := finishedAt.Time
		job.FinishedAt = &t
	}
	if errMsg.Valid {
		job.Error = &errMsg.String
	}
	return job, nil
}

func nullableInt64(value *int64) any {
	if value == nil {
		return nil
	}
	return *value
}

func nullableString(value *string) any {
	if value == nil {
		return nil
	}
	return *value
}

func nullableTime(value *time.Time) any {
	if value == nil {
		return nil
	}
	return value.UTC()
}

func (r *featureToggleRepository) ListByTenantID(ctx context.Context, tenantID int64) ([]repository.FeatureToggle, error) {
	rows, err := repository.DatabaseConn(ctx, r.db).QueryContext(ctx, `
	SELECT id, tenant_id, feature_name, enabled, limit_value, created_at, updated_at
	FROM feature_toggles
	WHERE tenant_id = ?
	ORDER BY feature_name ASC`, tenantID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []repository.FeatureToggle
	for rows.Next() {
		item, err := scanFeatureToggle(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, rows.Err()
}

func (r *featureToggleRepository) Upsert(ctx context.Context, item repository.FeatureToggle) (repository.FeatureToggle, error) {
	_, err := r.db.ExecContext(ctx, `
	INSERT INTO feature_toggles (tenant_id, feature_name, enabled, limit_value, created_at, updated_at)
	VALUES (?, ?, ?, ?, CURRENT_TIMESTAMP, CURRENT_TIMESTAMP)
	ON CONFLICT(tenant_id, feature_name) DO UPDATE SET
		enabled = excluded.enabled,
		limit_value = excluded.limit_value,
		updated_at = CURRENT_TIMESTAMP
	`, item.TenantID, item.FeatureName, boolToInt(item.Enabled), nullableInt64(item.LimitValue))
	if err != nil {
		return repository.FeatureToggle{}, err
	}
	row := r.db.QueryRowContext(ctx, `
	SELECT id, tenant_id, feature_name, enabled, limit_value, created_at, updated_at
	FROM feature_toggles
	WHERE tenant_id = ? AND feature_name = ?`, item.TenantID, item.FeatureName)
	return scanFeatureToggle(row)
}

func (r *featureToggleRepository) DeleteByTenantIDAndFeature(ctx context.Context, tenantID int64, featureName string) error {
	_, err := r.db.ExecContext(ctx, `DELETE FROM feature_toggles WHERE tenant_id = ? AND feature_name = ?`, tenantID, featureName)
	return err
}

func scanFeatureToggle(scanner interface{ Scan(dest ...any) error }) (repository.FeatureToggle, error) {
	var item repository.FeatureToggle
	var enabled int
	var limitValue sql.NullInt64
	if err := scanner.Scan(&item.ID, &item.TenantID, &item.FeatureName, &enabled, &limitValue, &item.CreatedAt, &item.UpdatedAt); err != nil {
		return repository.FeatureToggle{}, err
	}
	item.Enabled = enabled == 1
	if limitValue.Valid {
		item.LimitValue = &limitValue.Int64
	}
	return item, nil
}

// --- MailcowDomain Repository ---

func (r *mailcowDomainRepository) Create(ctx context.Context, item repository.MailcowDomain) (repository.MailcowDomain, error) {
	if item.DNSProvider == "" {
		item.DNSProvider = "manual"
	}
	res, err := repository.DatabaseConn(ctx, r.db).ExecContext(ctx, `
	INSERT INTO mailcow_domains (tenant_id, domain_name, mailcow_active, max_mailboxes, max_aliases, quota_mb, dns_provider, dns_token, ownership_override, created_at, updated_at)
	VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, CURRENT_TIMESTAMP, CURRENT_TIMESTAMP)
	`, item.TenantID, item.DomainName, boolToInt(item.MailcowActive), item.MaxMailboxes, item.MaxAliases, item.QuotaMB, item.DNSProvider, item.DNSToken, boolToInt(item.OwnershipOverride))
	if err != nil {
		return repository.MailcowDomain{}, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return repository.MailcowDomain{}, err
	}
	return r.ByID(ctx, id)
}

func (r *mailcowDomainRepository) Update(ctx context.Context, item repository.MailcowDomain) (repository.MailcowDomain, error) {
	_, err := repository.DatabaseConn(ctx, r.db).ExecContext(ctx, `
	UPDATE mailcow_domains
	SET domain_name = ?, mailcow_active = ?, max_mailboxes = ?, max_aliases = ?, quota_mb = ?, updated_at = CURRENT_TIMESTAMP
	WHERE id = ?
	`, item.DomainName, boolToInt(item.MailcowActive), item.MaxMailboxes, item.MaxAliases, item.QuotaMB, item.ID)
	if err != nil {
		return repository.MailcowDomain{}, err
	}
	return r.ByID(ctx, item.ID)
}

func (r *mailcowDomainRepository) ByID(ctx context.Context, id int64) (repository.MailcowDomain, error) {
	row := repository.DatabaseConn(ctx, r.db).QueryRowContext(ctx, `
	SELECT id, tenant_id, domain_name, mailcow_active, max_mailboxes, max_aliases, quota_mb, dns_provider, dns_token, ownership_override, created_at, updated_at
	FROM mailcow_domains WHERE id = ?`, id)
	return scanMailcowDomain(row)
}

func (r *mailcowDomainRepository) ByDomainName(ctx context.Context, domainName string) (repository.MailcowDomain, error) {
	row := repository.DatabaseConn(ctx, r.db).QueryRowContext(ctx, `
	SELECT id, tenant_id, domain_name, mailcow_active, max_mailboxes, max_aliases, quota_mb, dns_provider, dns_token, ownership_override, created_at, updated_at
	FROM mailcow_domains WHERE domain_name = ?`, domainName)
	return scanMailcowDomain(row)
}

func (r *mailcowDomainRepository) ListByTenantID(ctx context.Context, tenantID int64) ([]repository.MailcowDomain, error) {
	rows, err := repository.DatabaseConn(ctx, r.db).QueryContext(ctx, `
	SELECT id, tenant_id, domain_name, mailcow_active, max_mailboxes, max_aliases, quota_mb, dns_provider, dns_token, ownership_override, created_at, updated_at
	FROM mailcow_domains WHERE tenant_id = ? ORDER BY domain_name ASC`, tenantID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []repository.MailcowDomain
	for rows.Next() {
		item, err := scanMailcowDomain(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, rows.Err()
}

func (r *mailcowDomainRepository) DeleteByID(ctx context.Context, id int64) error {
	_, err := repository.DatabaseConn(ctx, r.db).ExecContext(ctx, `DELETE FROM mailcow_domains WHERE id = ?`, id)
	return err
}

func scanMailcowDomain(scanner interface{ Scan(dest ...any) error }) (repository.MailcowDomain, error) {
	var item repository.MailcowDomain
	var active, override int
	if err := scanner.Scan(&item.ID, &item.TenantID, &item.DomainName, &active, &item.MaxMailboxes, &item.MaxAliases, &item.QuotaMB, &item.DNSProvider, &item.DNSToken, &override, &item.CreatedAt, &item.UpdatedAt); err != nil {
		return repository.MailcowDomain{}, err
	}
	item.MailcowActive = active == 1
	item.OwnershipOverride = override == 1
	return item, nil
}

// --- MailcowMailbox Repository ---

func (r *mailcowMailboxRepository) Create(ctx context.Context, item repository.MailcowMailbox) (repository.MailcowMailbox, error) {
	res, err := repository.DatabaseConn(ctx, r.db).ExecContext(ctx, `
	INSERT INTO mailcow_mailboxes (tenant_id, mailcow_domain_id, local_part, display_name, quota_mb, active, created_at, updated_at)
	VALUES (?, ?, ?, ?, ?, ?, CURRENT_TIMESTAMP, CURRENT_TIMESTAMP)
	`, item.TenantID, item.MailcowDomainID, item.LocalPart, item.DisplayName, item.QuotaMB, boolToInt(item.Active))
	if err != nil {
		return repository.MailcowMailbox{}, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return repository.MailcowMailbox{}, err
	}
	return r.ByID(ctx, id)
}

func (r *mailcowMailboxRepository) Update(ctx context.Context, item repository.MailcowMailbox) (repository.MailcowMailbox, error) {
	_, err := repository.DatabaseConn(ctx, r.db).ExecContext(ctx, `
	UPDATE mailcow_mailboxes
	SET display_name = ?, quota_mb = ?, active = ?, updated_at = CURRENT_TIMESTAMP
	WHERE id = ?
	`, item.DisplayName, item.QuotaMB, boolToInt(item.Active), item.ID)
	if err != nil {
		return repository.MailcowMailbox{}, err
	}
	return r.ByID(ctx, item.ID)
}

func (r *mailcowMailboxRepository) ByID(ctx context.Context, id int64) (repository.MailcowMailbox, error) {
	row := repository.DatabaseConn(ctx, r.db).QueryRowContext(ctx, `
	SELECT id, tenant_id, mailcow_domain_id, local_part, display_name, quota_mb, active, created_at, updated_at
	FROM mailcow_mailboxes WHERE id = ?`, id)
	return scanMailcowMailbox(row)
}

func (r *mailcowMailboxRepository) ListByDomainID(ctx context.Context, domainID int64) ([]repository.MailcowMailbox, error) {
	rows, err := repository.DatabaseConn(ctx, r.db).QueryContext(ctx, `
	SELECT id, tenant_id, mailcow_domain_id, local_part, display_name, quota_mb, active, created_at, updated_at
	FROM mailcow_mailboxes WHERE mailcow_domain_id = ? ORDER BY local_part ASC`, domainID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []repository.MailcowMailbox
	for rows.Next() {
		item, err := scanMailcowMailbox(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, rows.Err()
}

func (r *mailcowMailboxRepository) ListByTenantID(ctx context.Context, tenantID int64) ([]repository.MailcowMailbox, error) {
	rows, err := repository.DatabaseConn(ctx, r.db).QueryContext(ctx, `
	SELECT id, tenant_id, mailcow_domain_id, local_part, display_name, quota_mb, active, created_at, updated_at
	FROM mailcow_mailboxes WHERE tenant_id = ? ORDER BY local_part ASC`, tenantID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []repository.MailcowMailbox
	for rows.Next() {
		item, err := scanMailcowMailbox(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, rows.Err()
}

func (r *mailcowMailboxRepository) DeleteByID(ctx context.Context, id int64) error {
	_, err := repository.DatabaseConn(ctx, r.db).ExecContext(ctx, `DELETE FROM mailcow_mailboxes WHERE id = ?`, id)
	return err
}

func scanMailcowMailbox(scanner interface{ Scan(dest ...any) error }) (repository.MailcowMailbox, error) {
	var item repository.MailcowMailbox
	var active int
	if err := scanner.Scan(&item.ID, &item.TenantID, &item.MailcowDomainID, &item.LocalPart, &item.DisplayName, &item.QuotaMB, &active, &item.CreatedAt, &item.UpdatedAt); err != nil {
		return repository.MailcowMailbox{}, err
	}
	item.Active = active == 1
	return item, nil
}

// --- Agent Repository ---

func (r *agentRepository) Create(ctx context.Context, a repository.Agent) (repository.Agent, error) {
	res, err := r.db.ExecContext(ctx, `INSERT INTO agents (name, url, token, status, created_at, updated_at) VALUES (?, ?, ?, ?, CURRENT_TIMESTAMP, CURRENT_TIMESTAMP)`, a.Name, a.URL, a.Token, a.Status)
	if err != nil {
		return repository.Agent{}, err
	}
	id, _ := res.LastInsertId()
	return r.ByID(ctx, id)
}

func (r *agentRepository) Update(ctx context.Context, a repository.Agent) (repository.Agent, error) {
	_, err := r.db.ExecContext(ctx, `UPDATE agents SET name=?, url=?, token=?, status=?, updated_at=CURRENT_TIMESTAMP WHERE id=?`, a.Name, a.URL, a.Token, a.Status, a.ID)
	if err != nil {
		return repository.Agent{}, err
	}
	return r.ByID(ctx, a.ID)
}

func (r *agentRepository) ByID(ctx context.Context, id int64) (repository.Agent, error) {
	var a repository.Agent
	var lastSeen sql.NullTime
	row := repository.DatabaseConn(ctx, r.db).QueryRowContext(ctx, `SELECT id, name, url, token, status, last_seen_at, created_at, updated_at FROM agents WHERE id=?`, id)
	if err := row.Scan(&a.ID, &a.Name, &a.URL, &a.Token, &a.Status, &lastSeen, &a.CreatedAt, &a.UpdatedAt); err != nil {
		return repository.Agent{}, err
	}
	if lastSeen.Valid {
		a.LastSeenAt = &lastSeen.Time
	}
	return a, nil
}

func (r *agentRepository) List(ctx context.Context) ([]repository.Agent, error) {
	rows, err := r.db.QueryContext(ctx, `SELECT id, name, url, token, status, last_seen_at, created_at, updated_at FROM agents ORDER BY name ASC`)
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

func (r *agentRepository) DeleteByID(ctx context.Context, id int64) error {
	_, err := r.db.ExecContext(ctx, `DELETE FROM agents WHERE id=?`, id)
	return err
}

func (r *agentRepository) TouchLastSeen(ctx context.Context, id int64) error {
	_, err := r.db.ExecContext(ctx, `UPDATE agents SET last_seen_at=CURRENT_TIMESTAMP, updated_at=CURRENT_TIMESTAMP WHERE id=?`, id)
	return err
}

// --- ManagedDatabase Repository ---

func (r *managedDatabaseRepository) Create(ctx context.Context, item repository.ManagedDatabase) (repository.ManagedDatabase, error) {
	return r.CreateWithinLimit(ctx, item, 0)
}

func (r *managedDatabaseRepository) CreateWithinLimit(ctx context.Context, item repository.ManagedDatabase, limit int) (repository.ManagedDatabase, error) {
	// An INSERT starts a write transaction before evaluating the count.
	row := repository.DatabaseConn(ctx, r.db).QueryRowContext(ctx, `
 INSERT INTO managed_databases (tenant_id, db_name, size_limit_mb, status, engine, created_at, updated_at)
 SELECT ?, ?, ?, ?, COALESCE(NULLIF(?, ''), 'mysql'), CURRENT_TIMESTAMP, CURRENT_TIMESTAMP
 WHERE ? <= 0 OR (SELECT COUNT(*) FROM managed_databases WHERE tenant_id = ?) < ?
 RETURNING id, engine, created_at, updated_at
 `, item.TenantID, item.DBName, item.SizeLimitMB, item.Status, item.Engine, limit, item.TenantID, limit)
	err := row.Scan(&item.ID, &item.Engine, &item.CreatedAt, &item.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return repository.ManagedDatabase{}, repository.ErrDatabaseLimit
	}
	return item, err
}

func (r *managedDatabaseRepository) TenantIDByName(ctx context.Context, name string) (int64, error) {
	var tenantID int64
	err := repository.DatabaseConn(ctx, r.db).QueryRowContext(ctx, `SELECT tenant_id FROM managed_databases WHERE db_name=?`, name).Scan(&tenantID)
	return tenantID, err
}

func (r *managedDatabaseRepository) ByID(ctx context.Context, id int64) (repository.ManagedDatabase, error) {
	var item repository.ManagedDatabase
	row := repository.DatabaseConn(ctx, r.db).QueryRowContext(ctx, `SELECT id, tenant_id, db_name, size_limit_mb, status, engine, usage_bytes, quota_block_limit_mb, last_job_id, last_error, created_at, updated_at FROM managed_databases WHERE id = ?`, id)
	if err := row.Scan(&item.ID, &item.TenantID, &item.DBName, &item.SizeLimitMB, &item.Status, &item.Engine, &item.UsageBytes, &item.QuotaBlockLimitMB, &item.LastJobID, &item.LastError, &item.CreatedAt, &item.UpdatedAt); err != nil {
		return repository.ManagedDatabase{}, err
	}
	return item, nil
}

func (r *managedDatabaseRepository) ListByTenantID(ctx context.Context, tenantID int64) ([]repository.ManagedDatabase, error) {
	rows, err := repository.DatabaseConn(ctx, r.db).QueryContext(ctx, `SELECT id, tenant_id, db_name, size_limit_mb, status, engine, usage_bytes, quota_block_limit_mb, last_job_id, last_error, created_at, updated_at FROM managed_databases WHERE tenant_id = ? ORDER BY db_name ASC`, tenantID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []repository.ManagedDatabase
	for rows.Next() {
		var item repository.ManagedDatabase
		if err := rows.Scan(&item.ID, &item.TenantID, &item.DBName, &item.SizeLimitMB, &item.Status, &item.Engine, &item.UsageBytes, &item.QuotaBlockLimitMB, &item.LastJobID, &item.LastError, &item.CreatedAt, &item.UpdatedAt); err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, rows.Err()
}

func (r *managedDatabaseRepository) Update(ctx context.Context, item repository.ManagedDatabase) (repository.ManagedDatabase, error) {
	_, err := repository.DatabaseConn(ctx, r.db).ExecContext(ctx, `UPDATE managed_databases SET size_limit_mb = ?, status = ?, usage_bytes = ?, quota_block_limit_mb = ?, updated_at = CURRENT_TIMESTAMP WHERE id = ?`, item.SizeLimitMB, item.Status, item.UsageBytes, item.QuotaBlockLimitMB, item.ID)
	if err != nil {
		return repository.ManagedDatabase{}, err
	}
	return r.ByID(ctx, item.ID)
}

func (r *managedDatabaseRepository) DeleteByID(ctx context.Context, id int64) error {
	_, err := repository.DatabaseConn(ctx, r.db).ExecContext(ctx, `DELETE FROM managed_databases WHERE id = ?`, id)
	return err
}

// --- ManagedDatabaseUser Repository ---

func (r *managedDatabaseUserRepository) Create(ctx context.Context, item repository.ManagedDatabaseUser) (repository.ManagedDatabaseUser, error) {
	res, err := repository.DatabaseConn(ctx, r.db).ExecContext(ctx, `
	INSERT INTO managed_database_users (tenant_id, username, status, engine, remote_cidrs, created_at, updated_at)
	VALUES (?, ?, ?, COALESCE(NULLIF(?, ''), 'mysql'), ?, CURRENT_TIMESTAMP, CURRENT_TIMESTAMP)
	`, item.TenantID, item.Username, item.Status, item.Engine, item.RemoteCIDRs)
	if err != nil {
		return repository.ManagedDatabaseUser{}, err
	}
	id, _ := res.LastInsertId()
	return r.ByID(ctx, id)
}

func (r *managedDatabaseUserRepository) TenantIDByName(ctx context.Context, name string) (int64, error) {
	var tenantID int64
	err := repository.DatabaseConn(ctx, r.db).QueryRowContext(ctx, `SELECT tenant_id FROM managed_database_users WHERE username=?`, name).Scan(&tenantID)
	return tenantID, err
}

func (r *managedDatabaseUserRepository) ByID(ctx context.Context, id int64) (repository.ManagedDatabaseUser, error) {
	var item repository.ManagedDatabaseUser
	row := repository.DatabaseConn(ctx, r.db).QueryRowContext(ctx, `SELECT id, tenant_id, username, status, engine, remote_cidrs, last_job_id, last_error, created_at, updated_at FROM managed_database_users WHERE id = ?`, id)
	if err := row.Scan(&item.ID, &item.TenantID, &item.Username, &item.Status, &item.Engine, &item.RemoteCIDRs, &item.LastJobID, &item.LastError, &item.CreatedAt, &item.UpdatedAt); err != nil {
		return repository.ManagedDatabaseUser{}, err
	}
	return item, nil
}

func (r *managedDatabaseUserRepository) ListByTenantID(ctx context.Context, tenantID int64) ([]repository.ManagedDatabaseUser, error) {
	rows, err := repository.DatabaseConn(ctx, r.db).QueryContext(ctx, `SELECT id, tenant_id, username, status, engine, remote_cidrs, last_job_id, last_error, created_at, updated_at FROM managed_database_users WHERE tenant_id = ? ORDER BY username ASC`, tenantID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []repository.ManagedDatabaseUser
	for rows.Next() {
		var item repository.ManagedDatabaseUser
		if err := rows.Scan(&item.ID, &item.TenantID, &item.Username, &item.Status, &item.Engine, &item.RemoteCIDRs, &item.LastJobID, &item.LastError, &item.CreatedAt, &item.UpdatedAt); err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, rows.Err()
}

func (r *managedDatabaseUserRepository) DeleteByID(ctx context.Context, id int64) error {
	_, err := repository.DatabaseConn(ctx, r.db).ExecContext(ctx, `DELETE FROM managed_database_users WHERE id = ?`, id)
	return err
}

// --- ManagedDatabaseGrant Repository ---

func (r *managedDatabaseGrantRepository) Create(ctx context.Context, item repository.ManagedDatabaseGrant) (repository.ManagedDatabaseGrant, error) {
	row := repository.DatabaseConn(ctx, r.db).QueryRowContext(ctx, `
    INSERT INTO managed_database_grants (database_id, user_id, privilege, tenant_id, engine, status)
    VALUES (?, ?, ?, (SELECT tenant_id FROM managed_databases WHERE id = ?), (SELECT engine FROM managed_databases WHERE id = ?), COALESCE(NULLIF(?,''),'active'))
    RETURNING id, status, created_at
    `, item.DatabaseID, item.UserID, item.Privilege, item.DatabaseID, item.DatabaseID, item.Status)
	err := row.Scan(&item.ID, &item.Status, &item.CreatedAt)
	return item, err
}

func (r *managedDatabaseGrantRepository) ListByDatabaseID(ctx context.Context, databaseID int64) ([]repository.ManagedDatabaseGrant, error) {
	rows, err := repository.DatabaseConn(ctx, r.db).QueryContext(ctx, `SELECT id, database_id, user_id, privilege, status, last_job_id, last_error, created_at FROM managed_database_grants WHERE database_id = ?`, databaseID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []repository.ManagedDatabaseGrant
	for rows.Next() {
		var item repository.ManagedDatabaseGrant
		if err := rows.Scan(&item.ID, &item.DatabaseID, &item.UserID, &item.Privilege, &item.Status, &item.LastJobID, &item.LastError, &item.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, rows.Err()
}

func (r *managedDatabaseGrantRepository) ListByUserID(ctx context.Context, userID int64) ([]repository.ManagedDatabaseGrant, error) {
	rows, err := repository.DatabaseConn(ctx, r.db).QueryContext(ctx, `SELECT id, database_id, user_id, privilege, status, last_job_id, last_error, created_at FROM managed_database_grants WHERE user_id = ?`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []repository.ManagedDatabaseGrant
	for rows.Next() {
		var item repository.ManagedDatabaseGrant
		if err := rows.Scan(&item.ID, &item.DatabaseID, &item.UserID, &item.Privilege, &item.Status, &item.LastJobID, &item.LastError, &item.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, rows.Err()
}

func (r *managedDatabaseGrantRepository) DeleteByID(ctx context.Context, id int64) error {
	_, err := repository.DatabaseConn(ctx, r.db).ExecContext(ctx, `DELETE FROM managed_database_grants WHERE id = ?`, id)
	return err
}

// --- ResourceUsage Repository ---

func (r *resourceUsageRepository) Create(ctx context.Context, item repository.ResourceUsage) (repository.ResourceUsage, error) {
	res, err := r.db.ExecContext(ctx, `
	INSERT INTO resource_usage (tenant_id, disk_bytes, disk_limit_bytes, container_count, measured_at)
	VALUES (?, ?, ?, ?, ?)
	`, item.TenantID, item.DiskBytes, item.DiskLimitBytes, item.ContainerCount, item.MeasuredAt.UTC())
	if err != nil {
		return repository.ResourceUsage{}, err
	}
	id, _ := res.LastInsertId()
	item.ID = id
	return item, nil
}

func (r *resourceUsageRepository) LatestByTenantID(ctx context.Context, tenantID int64) (repository.ResourceUsage, error) {
	var item repository.ResourceUsage
	row := r.db.QueryRowContext(ctx, `
	SELECT id, tenant_id, disk_bytes, disk_limit_bytes, container_count, measured_at
	FROM resource_usage WHERE tenant_id = ? ORDER BY measured_at DESC LIMIT 1`, tenantID)
	if err := row.Scan(&item.ID, &item.TenantID, &item.DiskBytes, &item.DiskLimitBytes, &item.ContainerCount, &item.MeasuredAt); err != nil {
		return repository.ResourceUsage{}, err
	}
	return item, nil
}

func (r *resourceUsageRepository) DeleteOlderThanDays(ctx context.Context, days int) (int64, error) {
	res, err := r.db.ExecContext(ctx, `DELETE FROM resource_usage WHERE measured_at < datetime('now', '-' || ? || ' day')`, days)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// --- Webhook Repository ---

func (r *webhookRepository) Create(ctx context.Context, item repository.Webhook) (repository.Webhook, error) {
	res, err := r.db.ExecContext(ctx, `
	INSERT INTO webhooks (tenant_id, url, events, secret, active, created_at, updated_at)
	VALUES (?, ?, ?, ?, ?, CURRENT_TIMESTAMP, CURRENT_TIMESTAMP)
	`, item.TenantID, item.URL, item.Events, item.Secret, boolToInt(item.Active))
	if err != nil {
		return repository.Webhook{}, err
	}
	id, _ := res.LastInsertId()
	return r.ByID(ctx, id)
}

func (r *webhookRepository) ByID(ctx context.Context, id int64) (repository.Webhook, error) {
	var item repository.Webhook
	var active int
	row := r.db.QueryRowContext(ctx, `
	SELECT id, tenant_id, url, events, secret, active, created_at, updated_at
	FROM webhooks WHERE id = ?`, id)
	if err := row.Scan(&item.ID, &item.TenantID, &item.URL, &item.Events, &item.Secret, &active, &item.CreatedAt, &item.UpdatedAt); err != nil {
		return repository.Webhook{}, err
	}
	item.Active = active == 1
	return item, nil
}

func (r *webhookRepository) ListByTenantID(ctx context.Context, tenantID int64) ([]repository.Webhook, error) {
	rows, err := r.db.QueryContext(ctx, `
	SELECT id, tenant_id, url, events, secret, active, created_at, updated_at
	FROM webhooks WHERE tenant_id = ? ORDER BY id DESC`, tenantID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []repository.Webhook
	for rows.Next() {
		var item repository.Webhook
		var active int
		if err := rows.Scan(&item.ID, &item.TenantID, &item.URL, &item.Events, &item.Secret, &active, &item.CreatedAt, &item.UpdatedAt); err != nil {
			return nil, err
		}
		item.Active = active == 1
		out = append(out, item)
	}
	return out, rows.Err()
}

func (r *webhookRepository) ListByEvent(ctx context.Context, event string) ([]repository.Webhook, error) {
	rows, err := r.db.QueryContext(ctx, `
	SELECT id, tenant_id, url, events, secret, active, created_at, updated_at
	FROM webhooks WHERE active = 1 AND events LIKE '%' || ? || '%'`, event)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []repository.Webhook
	for rows.Next() {
		var item repository.Webhook
		var active int
		if err := rows.Scan(&item.ID, &item.TenantID, &item.URL, &item.Events, &item.Secret, &active, &item.CreatedAt, &item.UpdatedAt); err != nil {
			return nil, err
		}
		item.Active = active == 1
		out = append(out, item)
	}
	return out, rows.Err()
}

func (r *webhookRepository) Update(ctx context.Context, item repository.Webhook) (repository.Webhook, error) {
	_, err := r.db.ExecContext(ctx, `
	UPDATE webhooks SET url = ?, events = ?, active = ?, updated_at = CURRENT_TIMESTAMP
	WHERE id = ?`, item.URL, item.Events, boolToInt(item.Active), item.ID)
	if err != nil {
		return repository.Webhook{}, err
	}
	return r.ByID(ctx, item.ID)
}

func (r *webhookRepository) DeleteByID(ctx context.Context, id int64) error {
	_, err := r.db.ExecContext(ctx, `DELETE FROM webhooks WHERE id = ?`, id)
	return err
}

// --- BackupLog Repository ---

func (r *backupLogRepository) Create(ctx context.Context, item repository.BackupLog) (repository.BackupLog, error) {
	res, err := r.db.ExecContext(ctx, `
	INSERT INTO backup_log (type, path, size_bytes, status, created_at)
	VALUES (?, ?, ?, ?, CURRENT_TIMESTAMP)`, item.Type, item.Path, item.SizeBytes, item.Status)
	if err != nil {
		return repository.BackupLog{}, err
	}
	id, _ := res.LastInsertId()
	item.ID = id
	return item, nil
}

func (r *backupLogRepository) ListRecent(ctx context.Context, limit int) ([]repository.BackupLog, error) {
	rows, err := r.db.QueryContext(ctx, `
	SELECT id, type, path, size_bytes, status, created_at
	FROM backup_log ORDER BY id DESC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []repository.BackupLog
	for rows.Next() {
		var item repository.BackupLog
		if err := rows.Scan(&item.ID, &item.Type, &item.Path, &item.SizeBytes, &item.Status, &item.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, rows.Err()
}

// --- PasswordResetToken Repository ---

func (r *passwordResetTokenRepository) Create(ctx context.Context, item repository.PasswordResetToken) (repository.PasswordResetToken, error) {
	res, err := r.db.ExecContext(ctx, `
	INSERT INTO password_reset_tokens (user_id, token, expires_at, used, created_at)
	VALUES (?, ?, ?, 0, CURRENT_TIMESTAMP)
	`, item.UserID, item.Token, item.ExpiresAt.UTC())
	if err != nil {
		return repository.PasswordResetToken{}, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return repository.PasswordResetToken{}, err
	}
	return r.byID(ctx, id)
}

func (r *passwordResetTokenRepository) byID(ctx context.Context, id int64) (repository.PasswordResetToken, error) {
	row := r.db.QueryRowContext(ctx, `
	SELECT id, user_id, token, expires_at, used, created_at
	FROM password_reset_tokens WHERE id = ?`, id)
	return scanPasswordResetToken(row)
}

func (r *passwordResetTokenRepository) ByToken(ctx context.Context, token string) (repository.PasswordResetToken, error) {
	row := r.db.QueryRowContext(ctx, `
	SELECT id, user_id, token, expires_at, used, created_at
	FROM password_reset_tokens WHERE token = ?`, token)
	return scanPasswordResetToken(row)
}

func (r *passwordResetTokenRepository) MarkUsed(ctx context.Context, id int64) error {
	_, err := r.db.ExecContext(ctx, `UPDATE password_reset_tokens SET used = 1 WHERE id = ?`, id)
	return err
}

func (r *passwordResetTokenRepository) DeleteExpired(ctx context.Context) (int64, error) {
	res, err := r.db.ExecContext(ctx, `DELETE FROM password_reset_tokens WHERE expires_at <= CURRENT_TIMESTAMP OR used = 1`)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

func scanPasswordResetToken(scanner interface{ Scan(dest ...any) error }) (repository.PasswordResetToken, error) {
	var item repository.PasswordResetToken
	var used int
	if err := scanner.Scan(&item.ID, &item.UserID, &item.Token, &item.ExpiresAt, &used, &item.CreatedAt); err != nil {
		return repository.PasswordResetToken{}, err
	}
	item.Used = used == 1
	return item, nil
}

// --- RecoveryCode Repository ---

func (r *recoveryCodeRepository) CreateBatch(ctx context.Context, userID int64, codeHashes []string) error {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	// Clear existing codes for this user
	if _, err := tx.ExecContext(ctx, `DELETE FROM recovery_codes WHERE user_id = ?`, userID); err != nil {
		return err
	}
	stmt, err := tx.PrepareContext(ctx, `INSERT INTO recovery_codes (user_id, code_hash, used, created_at) VALUES (?, ?, 0, CURRENT_TIMESTAMP)`)
	if err != nil {
		return err
	}
	defer stmt.Close()
	for _, hash := range codeHashes {
		if _, err := stmt.ExecContext(ctx, userID, hash); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (r *recoveryCodeRepository) ListUnusedByUserID(ctx context.Context, userID int64) ([]repository.RecoveryCode, error) {
	rows, err := r.db.QueryContext(ctx, `
	SELECT id, user_id, code_hash, used, created_at
	FROM recovery_codes WHERE user_id = ? AND used = 0 ORDER BY id ASC`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []repository.RecoveryCode
	for rows.Next() {
		var item repository.RecoveryCode
		var used int
		if err := rows.Scan(&item.ID, &item.UserID, &item.CodeHash, &used, &item.CreatedAt); err != nil {
			return nil, err
		}
		item.Used = used == 1
		out = append(out, item)
	}
	return out, rows.Err()
}

func (r *recoveryCodeRepository) MarkUsed(ctx context.Context, id int64) error {
	result, err := r.db.ExecContext(ctx, `UPDATE recovery_codes SET used = 1 WHERE id = ? AND used = 0`, id)
	if err != nil {
		return err
	}
	count, err := result.RowsAffected()
	if err == nil && count == 0 {
		return sql.ErrNoRows
	}
	return err
}

func (r *recoveryCodeRepository) DeleteByUserID(ctx context.Context, userID int64) error {
	_, err := r.db.ExecContext(ctx, `DELETE FROM recovery_codes WHERE user_id = ?`, userID)
	return err
}

func boolToInt(value bool) int {
	if value {
		return 1
	}
	return 0
}

func (r *managedDatabaseGrantRepository) ByID(ctx context.Context, id int64) (repository.ManagedDatabaseGrant, error) {
	var g repository.ManagedDatabaseGrant
	err := repository.DatabaseConn(ctx, r.db).QueryRowContext(ctx, `SELECT id,database_id,user_id,privilege,status,last_job_id,last_error,created_at FROM managed_database_grants WHERE id=$1`, id).Scan(&g.ID, &g.DatabaseID, &g.UserID, &g.Privilege, &g.Status, &g.LastJobID, &g.LastError, &g.CreatedAt)
	return g, err
}

func (r *managedDatabaseUserRepository) SetRemoteCIDRs(ctx context.Context, id int64, cidrs string) error {
	_, err := repository.DatabaseConn(ctx, r.db).ExecContext(ctx, `UPDATE managed_database_users SET remote_cidrs=$1,updated_at=CURRENT_TIMESTAMP WHERE id=$2`, cidrs, id)
	return err
}
