package repository

import (
	"context"
	"database/sql"
)

type DNSZoneRepository interface {
	VerifiedClaim(context.Context, int64, string) (int64, error)
	ManualRecords(context.Context, int64, int64) ([][]byte, error)
	CreateManualRecord(context.Context, int64, int64, string, []byte) error
	UpdateManualRecord(context.Context, int64, int64, string, []byte) error
	DeleteManualRecord(context.Context, int64, int64, string) error
}

type SQLDNSZones struct{ DB *sql.DB }

const verifiedDNSClaims = `SELECT d.id FROM domains d JOIN sites s ON d.site_id=s.id
	WHERE s.tenant_id=$1 AND d.active AND d.verified AND d.verification_status='verified' AND d.proof_missing_since=0`

func (s SQLDNSZones) VerifiedClaim(ctx context.Context, tenantID int64, zone string) (int64, error) {
	var id int64
	err := DatabaseConn(ctx, s.DB).QueryRowContext(ctx, verifiedDNSClaims+" AND d.hostname=$2", tenantID, zone).Scan(&id)
	return id, err
}
func (s SQLDNSZones) ManualRecords(ctx context.Context, tenantID, claimID int64) ([][]byte, error) {
	rows, err := DatabaseConn(ctx, s.DB).QueryContext(ctx, `SELECT record FROM manual_dns_records WHERE domain_id IN (`+verifiedDNSClaims+` AND d.id=$2) ORDER BY id`, tenantID, claimID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	records := make([][]byte, 0)
	for rows.Next() {
		var raw []byte
		if err := rows.Scan(&raw); err != nil {
			return nil, err
		}
		records = append(records, raw)
	}
	return records, rows.Err()
}
func (s SQLDNSZones) CreateManualRecord(ctx context.Context, tenantID, claimID int64, id string, raw []byte) error {
	return exactlyOne(DatabaseConn(ctx, s.DB).ExecContext(ctx, `INSERT INTO manual_dns_records(domain_id,id,record)
		SELECT d.id,$3,$4 FROM (`+verifiedDNSClaims+` AND d.id=$2) d`, tenantID, claimID, id, string(raw)))
}
func (s SQLDNSZones) UpdateManualRecord(ctx context.Context, tenantID, claimID int64, id string, raw []byte) error {
	return exactlyOne(DatabaseConn(ctx, s.DB).ExecContext(ctx, `UPDATE manual_dns_records SET record=$4
		WHERE domain_id IN (`+verifiedDNSClaims+` AND d.id=$2) AND id=$3`, tenantID, claimID, id, string(raw)))
}
func (s SQLDNSZones) DeleteManualRecord(ctx context.Context, tenantID, claimID int64, id string) error {
	return exactlyOne(DatabaseConn(ctx, s.DB).ExecContext(ctx, `DELETE FROM manual_dns_records
		WHERE domain_id IN (`+verifiedDNSClaims+` AND d.id=$2) AND id=$3`, tenantID, claimID, id))
}
