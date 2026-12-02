package repository

import (
	"context"
	"database/sql"
	"time"
)

type APIIdempotency struct {
	TenantID, APIKeyID       int64
	KeyDigest, RequestDigest string
	Method, Path             string
	ExpiresAt                int64
	Status                   int
	Response, RetryAfter     string
}

type APIIdempotencyRepository interface {
	Reserve(context.Context, APIIdempotency, time.Time) (APIIdempotency, bool, error)
	Complete(context.Context, APIIdempotency) error
}

type SQLAPIIdempotency struct{ DB *sql.DB }

func (r SQLAPIIdempotency) Reserve(ctx context.Context, entry APIIdempotency, now time.Time) (APIIdempotency, bool, error) {
	tx, err := r.DB.BeginTx(ctx, nil)
	if err != nil {
		return entry, false, err
	}
	defer tx.Rollback()
	// Bound expiration cleanup per reservation.
	if _, err := tx.ExecContext(ctx, `DELETE FROM api_v1_idempotency
		WHERE expires_at <= $1 AND (tenant_id,api_key_id,key_digest) IN (
			SELECT tenant_id,api_key_id,key_digest FROM api_v1_idempotency WHERE expires_at <= $1 ORDER BY expires_at LIMIT 100
		)`, now.Unix()); err != nil {
		return entry, false, err
	}
	result, err := tx.ExecContext(ctx, `INSERT INTO api_v1_idempotency
		(tenant_id,api_key_id,key_digest,method,path,request_digest,expires_at) VALUES ($1,$2,$3,$4,$5,$6,$7)
		ON CONFLICT(tenant_id,api_key_id,key_digest) DO UPDATE SET
			method=excluded.method,path=excluded.path,request_digest=excluded.request_digest,expires_at=excluded.expires_at,status=0,response='',retry_after=''
		WHERE api_v1_idempotency.expires_at <= $8`, entry.TenantID, entry.APIKeyID, entry.KeyDigest, entry.Method, entry.Path, entry.RequestDigest, entry.ExpiresAt, now.Unix())
	if err != nil {
		return entry, false, err
	}
	inserted, err := result.RowsAffected()
	if err != nil {
		return entry, false, err
	}
	if inserted == 0 {
		err = tx.QueryRowContext(ctx, `SELECT method,path,request_digest,expires_at,status,response,retry_after FROM api_v1_idempotency
			WHERE tenant_id=$1 AND api_key_id=$2 AND key_digest=$3`, entry.TenantID, entry.APIKeyID, entry.KeyDigest).
			Scan(&entry.Method, &entry.Path, &entry.RequestDigest, &entry.ExpiresAt, &entry.Status, &entry.Response, &entry.RetryAfter)
		if err != nil {
			return entry, false, err
		}
	}
	return entry, inserted == 1, tx.Commit()
}

func (r SQLAPIIdempotency) Complete(ctx context.Context, entry APIIdempotency) error {
	return jobUpdated(r.DB.ExecContext(ctx, `UPDATE api_v1_idempotency SET status=$1,response=$2,retry_after=$3
		WHERE tenant_id=$4 AND api_key_id=$5 AND key_digest=$6 AND request_digest=$7 AND expires_at=$8 AND method=$9 AND path=$10 AND status=0`,
		entry.Status, entry.Response, entry.RetryAfter, entry.TenantID, entry.APIKeyID, entry.KeyDigest, entry.RequestDigest, entry.ExpiresAt, entry.Method, entry.Path))
}
