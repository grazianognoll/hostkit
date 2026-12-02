package sqlite

import (
	"context"
	"database/sql"
	"errors"

	"github.com/emanuele/hostkit/backend/internal/storage/repository"
	sqliteDriver "modernc.org/sqlite"
	"modernc.org/sqlite/lib"
)

func (r *domainRepository) SetVerified(ctx context.Context, id int64, verified bool) error {
	return domainClaimError(repository.DatabaseConn(ctx, r.db).QueryRowContext(ctx, `UPDATE domains SET verified=CASE WHEN ? THEN TRUE ELSE verified END, verification_status=CASE WHEN ? THEN 'verified' WHEN verified THEN 'revoking' ELSE 'failed' END, checked_at=0, proof_checked_at=0, proof_missing_since=0, routing_revision=routing_revision+1, updated_at=CURRENT_TIMESTAMP WHERE id=? AND active RETURNING id`, verified, verified, id).Scan(&id))
}
func (r *domainRepository) ClaimCheck(ctx context.Context, id, now, cutoff, expires int64, token string) error {
	return r.db.QueryRowContext(ctx, `UPDATE domains SET checked_at=?, claim_expires_at=CASE WHEN claim_expires_at=0 THEN ? ELSE claim_expires_at END, verification_token=CASE WHEN verification_token='' THEN ? ELSE verification_token END WHERE id=? AND active AND checked_at<=? RETURNING id`, now, expires, token, id, cutoff).Scan(&id)
}
func (r *domainRepository) FinishCheck(ctx context.Context, id, claimed int64, expected, status, pointing string, matched bool) error {
	return domainClaimError(r.db.QueryRowContext(ctx, `UPDATE domains SET verification_status=$1,
		routing_revision=routing_revision+CASE WHEN ($1='verified' AND NOT verified) OR ($1='revoking' AND $5<>'revoking') THEN 1 ELSE 0 END,
		verified=CASE WHEN $1='verified' THEN TRUE ELSE verified END,
		dns_status=$2, proof_checked_at=CASE WHEN $3 THEN $4 ELSE proof_checked_at END,
		proof_missing_since=CASE WHEN $3 THEN 0 WHEN $5='verified' AND proof_missing_since=0 THEN $4 ELSE proof_missing_since END,
		claim_expires_at=CASE WHEN $1='revoking' AND $5<>'revoking' THEN 0 ELSE claim_expires_at END,
		updated_at=CURRENT_TIMESTAMP
		WHERE id=$6 AND active AND checked_at=$4 AND verification_status=$5 RETURNING id`,
		status, pointing, matched, claimed, expected, id).Scan(&id))
}
func (r *domainRepository) SetRouting(ctx context.Context, id int64, routing string) error {
	return r.db.QueryRowContext(ctx, `UPDATE domains SET routing=?, routing_revision=routing_revision+CASE WHEN verified THEN 1 ELSE 0 END WHERE id=? AND active RETURNING id`, routing, id).Scan(&id)
}
func (r *domainRepository) Retire(ctx context.Context, id int64) (bool, error) {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	var reserved bool
	if err := tx.QueryRowContext(ctx, `UPDATE domains SET active=FALSE, routing_revision=routing_revision+1 WHERE id=? RETURNING verified`, id).Scan(&reserved); err != nil {
		return false, err
	}
	if !reserved {
		if _, err := tx.ExecContext(ctx, `UPDATE email_forward_rules SET domain_id=NULL WHERE domain_id=?`, id); err != nil {
			return false, err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM domains WHERE id=?`, id); err != nil {
			return false, err
		}
	}
	return reserved, tx.Commit()
}

func domainClaimError(err error) error {
	var e *sqliteDriver.Error
	if errors.As(err, &e) && e.Code() == sqlite3.SQLITE_CONSTRAINT_UNIQUE {
		return repository.ErrDomainClaimConflict
	}
	return err
}
func (r *domainRepository) DueChecks(ctx context.Context, pendingCutoff, verifiedCutoff, graceCutoff int64) ([]repository.Domain, error) {
	rows, err := r.db.QueryContext(ctx, `SELECT id FROM domains WHERE active AND
		((verification_status='pending' AND checked_at<=$1) OR (verification_status='verified' AND (checked_at<=$2 OR
			(checked_at<=$1 AND proof_missing_since>0 AND proof_missing_since<=$3))))
		ORDER BY checked_at,id LIMIT 50`, pendingCutoff, verifiedCutoff, graceCutoff)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	var result []repository.Domain
	for _, id := range ids {
		domain, err := r.ByID(ctx, id)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return nil, err
		}
		result = append(result, domain)
	}
	return result, nil
}
func (r *siteRepository) ConfirmDeployment(ctx context.Context, tenantID, siteID int64, status string) error {
	return repository.DatabaseConn(ctx, r.db).QueryRowContext(ctx, `UPDATE sites SET deployment_status=?, updated_at=CURRENT_TIMESTAMP WHERE tenant_id=? AND id=? RETURNING id`, status, tenantID, siteID).Scan(&siteID)
}
func (r *siteRepository) DeleteConfirmed(ctx context.Context, tenantID, siteID int64) error {
	apply := func(conn repository.DatabaseConnection) error {
		if _, err := conn.ExecContext(ctx, `UPDATE email_forward_rules SET domain_id=NULL WHERE domain_id IN (
        SELECT d.id FROM domains d JOIN sites s ON s.id=d.site_id WHERE s.id=? AND s.tenant_id=?)`, siteID, tenantID); err != nil {
			return err
		}
		if _, err := conn.ExecContext(ctx, `DELETE FROM domains WHERE site_id IN (SELECT id FROM sites WHERE id=? AND tenant_id=?)`, siteID, tenantID); err != nil {
			return err
		}
		if _, err := conn.ExecContext(ctx, `DELETE FROM sites WHERE id=? AND tenant_id=?`, siteID, tenantID); err != nil {
			return err
		}
		return nil
	}
	conn := repository.DatabaseConn(ctx, r.db)
	if conn != r.db {
		return apply(conn)
	}
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := apply(tx); err != nil {
		return err
	}
	return tx.Commit()
}

func (r *domainRepository) VerifiedApexToken(ctx context.Context, siteID int64, apex string) (string, error) {
	var token string
	err := r.db.QueryRowContext(ctx, `SELECT d.verification_token FROM domains d
		JOIN sites owner ON owner.id=d.site_id JOIN sites child ON child.tenant_id=owner.tenant_id
		WHERE child.id=$1 AND d.hostname=$2 AND d.active AND d.verified AND d.verification_status='verified'`,
		siteID, apex).Scan(&token)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return token, err
}
func (r *domainRepository) ConfirmRouting(ctx context.Context, id, revision int64) error {
	// The revision guards against a DNS or routing edit racing with the agent.
	apply := func(conn repository.DatabaseConnection) error {
		if _, err := conn.ExecContext(ctx, `UPDATE email_forward_rules SET domain_id=NULL WHERE domain_id IN (SELECT id FROM domains WHERE id=? AND routing_revision=? AND NOT active)`, id, revision); err != nil {
			return err
		}
		if _, err := conn.ExecContext(ctx, `DELETE FROM domains WHERE id=? AND routing_revision=? AND NOT active`, id, revision); err != nil {
			return err
		}
		if _, err := conn.ExecContext(ctx, `UPDATE domains SET routing_applied=routing_revision, verified=CASE WHEN verification_status='revoking' THEN FALSE ELSE verified END,
        verification_status=CASE WHEN verification_status='revoking' THEN 'failed' ELSE verification_status END
        WHERE id=? AND routing_revision=? AND active`, id, revision); err != nil {
			return err
		}
		return nil
	}
	conn := repository.DatabaseConn(ctx, r.db)
	if conn != r.db {
		return apply(conn)
	}
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := apply(tx); err != nil {
		return err
	}
	return tx.Commit()
}
func (r *siteRepository) DueRouting(ctx context.Context, now int64) ([]repository.Site, error) {
	rows, err := r.db.QueryContext(ctx, `SELECT id,tenant_id FROM sites WHERE routing_retry_at<=? AND EXISTS(SELECT 1 FROM domains WHERE site_id=sites.id AND routing_revision>routing_applied) ORDER BY routing_retry_at,id LIMIT 50`, now)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var sites []repository.Site
	for rows.Next() {
		var site repository.Site
		if err := rows.Scan(&site.ID, &site.TenantID); err != nil {
			return nil, err
		}
		sites = append(sites, site)
	}
	return sites, rows.Err()
}
func (r *siteRepository) ClaimRouting(ctx context.Context, siteID, now, retry int64) error {
	return r.db.QueryRowContext(ctx, `UPDATE sites SET routing_retry_at=? WHERE id=? AND routing_retry_at<=? RETURNING id`, retry, siteID, now).Scan(&siteID)
}

func (r *siteRepository) PHPSettings(ctx context.Context, tenantID, siteID int64) (version, settings string, err error) {
	err = repository.DatabaseConn(ctx, r.db).QueryRowContext(ctx, `SELECT runtime_version, php_settings FROM sites WHERE tenant_id=$1 AND id=$2 AND runtime='php'`, tenantID, siteID).Scan(&version, &settings)
	return version, settings, err
}

func (r *siteRepository) SetPHPSettings(ctx context.Context, tenantID, siteID int64, settings string) error {
	return repository.DatabaseConn(ctx, r.db).QueryRowContext(ctx, `UPDATE sites SET php_settings=$3, updated_at=CURRENT_TIMESTAMP WHERE tenant_id=$1 AND id=$2 AND runtime='php' RETURNING id`, tenantID, siteID, settings).Scan(&siteID)
}
