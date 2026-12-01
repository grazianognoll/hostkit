package repository

import (
	"context"
	"database/sql"
	"fmt"
	"time"
)

func VerifiedMailOwnership(ctx context.Context, db *sql.DB, tenantID int64, hostname string, fresh bool) (bool, error) {
	var found bool
	err := DatabaseConn(ctx, db).QueryRowContext(ctx, `
		SELECT EXISTS(SELECT 1 FROM domains d JOIN sites s ON s.id = d.site_id
		WHERE s.tenant_id = $1 AND d.hostname = $2 AND d.active AND d.verified AND d.verification_status = 'verified'
 AND (NOT $3 OR (d.proof_missing_since=0 AND d.proof_checked_at >= $4)))`,
		tenantID, hostname, fresh, time.Now().Add(-24*time.Hour).Unix()).Scan(&found)
	return found, err
}

func ReadManagedMailAliases(ctx context.Context, db *sql.DB, domainID int64) (map[string]int, error) {
	rows, err := DatabaseConn(ctx, db).QueryContext(ctx, `SELECT source, mailcow_id FROM mailcow_managed_aliases WHERE domain_id = $1`, domainID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := make(map[string]int)
	for rows.Next() {
		var source string
		var id int
		if err := rows.Scan(&source, &id); err != nil {
			return nil, err
		}
		result[source] = id
	}
	return result, rows.Err()
}

func WriteManagedMailAliases(ctx context.Context, db *sql.DB, tenantID, domainID int64, aliases map[string]int) error {
	conn := DatabaseConn(ctx, db)
	if conn == db {
		return fmt.Errorf("saving managed aliases requires the tenant transaction")
	}
	var ownedID int64
	if err := conn.QueryRowContext(ctx, `SELECT id FROM mailcow_domains WHERE id=$1 AND tenant_id=$2`, domainID, tenantID).Scan(&ownedID); err != nil {
		return err
	}
	if _, err := conn.ExecContext(ctx, `DELETE FROM mailcow_managed_aliases WHERE domain_id = $1`, domainID); err != nil {
		return err
	}
	for source, id := range aliases {
		if _, err := conn.ExecContext(ctx, `INSERT INTO mailcow_managed_aliases(domain_id, source, mailcow_id) VALUES ($1,$2,$3)`, domainID, source, id); err != nil {
			return err
		}
	}
	return nil
}

func WriteMailDNSSettings(ctx context.Context, db *sql.DB, domainID, tenantID int64, provider, token string) error {
	result, err := DatabaseConn(ctx, db).ExecContext(ctx, `UPDATE mailcow_domains SET dns_provider=$1, dns_token=$2, updated_at=CURRENT_TIMESTAMP WHERE id=$3 AND tenant_id=$4`, provider, token, domainID, tenantID)
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err == nil && n != 1 {
		return sql.ErrNoRows
	}
	return err
}

func ConfirmMailProvision(ctx context.Context, db *sql.DB, tenantID, domainID, mailboxID int64) error {
	return exactlyOne(DatabaseConn(ctx, db).ExecContext(ctx, `UPDATE mailcow_mailboxes SET provision_confirmed=TRUE
		WHERE tenant_id=$1 AND mailcow_domain_id=$2 AND id=$3`, tenantID, domainID, mailboxID))
}

func ConfirmedMailLocalParts(ctx context.Context, db *sql.DB, tenantID, domainID int64) ([]string, error) {
	rows, err := DatabaseConn(ctx, db).QueryContext(ctx, `SELECT local_part FROM mailcow_mailboxes
		WHERE tenant_id=$1 AND mailcow_domain_id=$2 AND provision_confirmed`, tenantID, domainID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var names []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, err
		}
		names = append(names, name)
	}
	return names, rows.Err()
}

func ReplaceManagedMailAlias(ctx context.Context, db *sql.DB, tenantID, domainID int64, source string, providerID int) error {
	result, err := DatabaseConn(ctx, db).ExecContext(ctx, `UPDATE mailcow_managed_aliases SET mailcow_id=$1
 WHERE domain_id=$2 AND source=$3 AND EXISTS (SELECT 1 FROM mailcow_domains WHERE id=$2 AND tenant_id=$4)`, providerID, domainID, source, tenantID)
	if err != nil {
		return err
	}
	changed, err := result.RowsAffected()
	if err == nil && changed != 1 {
		return sql.ErrNoRows
	}
	return err
}
