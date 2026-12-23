package repository

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"
)

var ErrAPIKeyLimit = errors.New("active API key limit reached")

type APIKey struct {
	ID          int64      `json:"id"`
	TenantID    *int64     `json:"tenant_id"`
	ResellerID  *string    `json:"reseller_id,omitempty"`
	UserID      int64      `json:"user_id"`
	Name        string     `json:"name"`
	Prefix      string     `json:"prefix"`
	SecretHash  []byte     `json:"-"`
	Scopes      []string   `json:"scopes"`
	ExpiresAt   *time.Time `json:"expires_at"`
	IPAllowlist []string   `json:"ip_allowlist"`
	RateLimit   int        `json:"rate_limit_per_minute"`
	CreatedAt   time.Time  `json:"created_at"`
	LastUsedAt  *time.Time `json:"last_used_at"`
	LastUsedIP  string     `json:"last_used_ip"`
	RevokedAt   *time.Time `json:"revoked_at"`
	RevokedBy   *int64     `json:"revoked_by"`
	CreatedByIP string     `json:"created_by_ip"`
}

func (key APIKey) Status(at time.Time) string {
	switch {
	case key.RevokedAt != nil:
		return "revoked"
	case key.ExpiresAt != nil && !at.Before(*key.ExpiresAt):
		return "expired"
	default:
		return "active"
	}
}

// APIKeyOwner is a storage-derived management boundary. Global is reserved for
// admin inventory and revocation. A nil tenant otherwise selects one admin's keys.
type APIKeyOwner struct {
	TenantID   *int64
	ResellerID *string
	UserID     int64
	Global     bool
}

type APIKeyRepository interface {
	Create(ctx context.Context, key APIKey, passwordHash, sessionToken string, maxActive int) (APIKey, error)
	DigestByPrefix(context.Context, string, []byte) ([]byte, error)
	ByPrefix(context.Context, string) (APIKey, error)
	List(context.Context, APIKeyOwner) ([]APIKey, error)
	Revoke(context.Context, APIKeyOwner, int64, int64) (int64, error)
	Touch(context.Context, int64, string, time.Time) error
}

type SQLAPIKeys struct {
	DB       *sql.DB
	Postgres bool
}

const apiKeyColumns = "id,tenant_id,reseller_id,user_id,name,key_prefix,scopes,expires_at,ip_allowlist,rate_limit_per_minute,created_at,last_used_at,last_used_ip,revoked_at,revoked_by,created_by_ip"

func scanAPIKey(row interface{ Scan(...any) error }) (APIKey, error) {
	var key APIKey
	var scopes, cidrs string
	dest := []any{&key.ID, &key.TenantID, &key.ResellerID, &key.UserID, &key.Name, &key.Prefix, &scopes, &key.ExpiresAt, &cidrs, &key.RateLimit, &key.CreatedAt, &key.LastUsedAt, &key.LastUsedIP, &key.RevokedAt, &key.RevokedBy, &key.CreatedByIP}
	err := row.Scan(dest...)
	key.Scopes = strings.Split(scopes, ",")
	key.IPAllowlist = []string{}
	if cidrs != "" {
		key.IPAllowlist = strings.Split(cidrs, ",")
	}
	return key, err
}

func (r SQLAPIKeys) timestamp(t time.Time) any {
	if r.Postgres {
		return t
	}
	return t.UTC().Format("2006-01-02 15:04:05.000000")
}

func (r SQLAPIKeys) Create(ctx context.Context, key APIKey, passwordHash, sessionToken string, maxActive int) (APIKey, error) {
	var created APIKey
	var tenantID int64
	if key.TenantID != nil {
		tenantID = *key.TenantID
	}
	err := DatabaseTransaction(ctx, r.DB, tenantID, r.Postgres, func(ctx context.Context) error {
		conn := DatabaseConn(ctx, r.DB)
		query := "SELECT tenant_id,role,status,password_hash FROM users WHERE id=$1"
		if r.Postgres {
			query += " FOR UPDATE"
		}
		var owner User
		if err := conn.QueryRowContext(ctx, query, key.UserID).Scan(&owner.TenantID, &owner.Role, &owner.Status, &owner.PasswordHash); err != nil {
			return err
		}
		resellerID := ""
		if key.ResellerID != nil {
			resellerID = *key.ResellerID
		}
		if owner.Status != "active" || owner.PasswordHash != passwordHash {
			return sql.ErrNoRows
		}
		switch {
		case resellerID != "":
			if owner.Role != RoleReseller || key.TenantID != nil {
				return sql.ErrNoRows
			}
			var memberReseller, resellerStatus string
			if err := conn.QueryRowContext(ctx, `SELECT m.reseller_id, r.status FROM reseller_memberships m JOIN resellers r ON r.id=m.reseller_id WHERE m.user_id=$1`, key.UserID).
				Scan(&memberReseller, &resellerStatus); err != nil || memberReseller != resellerID || resellerStatus != "active" {
				return sql.ErrNoRows
			}
		case key.TenantID == nil:
			if owner.Role != RoleAdmin {
				return sql.ErrNoRows
			}
		default:
			if owner.Role != RoleClient || owner.TenantID == nil || *owner.TenantID != tenantID {
				return sql.ErrNoRows
			}
		}
		if err := credentialSessionExists(ctx, conn, key.UserID, sessionToken); err != nil {
			return err
		}
		if tenantID != 0 {
			var status string
			if err := conn.QueryRowContext(ctx, "SELECT status FROM tenants WHERE id=$1", tenantID).Scan(&status); err != nil {
				return err
			}
			if status == "suspended" {
				return sql.ErrNoRows
			}
		}
		var count int
		if err := conn.QueryRowContext(ctx, `SELECT COUNT(*) FROM api_keys
			WHERE (
				($3 <> '' AND reseller_id=$3) OR
				($3 = '' AND (tenant_id=$1 OR (tenant_id IS NULL AND reseller_id IS NULL AND user_id=$2 AND $1 = 0)))
			)
				AND revoked_at IS NULL AND (expires_at IS NULL OR expires_at > CURRENT_TIMESTAMP)`, tenantID, key.UserID, resellerID).Scan(&count); err != nil {
			return err
		}
		if count >= maxActive {
			return ErrAPIKeyLimit
		}
		var expiry any
		if key.ExpiresAt != nil {
			expiry = r.timestamp(*key.ExpiresAt)
		}
		var err error
		created, err = scanAPIKey(conn.QueryRowContext(ctx, `INSERT INTO api_keys
			(tenant_id,reseller_id,user_id,name,key_prefix,secret_hash,scopes,expires_at,ip_allowlist,rate_limit_per_minute,created_by_ip)
			VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11) RETURNING `+apiKeyColumns,
			key.TenantID, key.ResellerID, key.UserID, key.Name, key.Prefix, key.SecretHash, strings.Join(key.Scopes, ","), expiry,
			strings.Join(key.IPAllowlist, ","), key.RateLimit, key.CreatedByIP))
		return err
	})
	return created, err
}

// DigestByPrefix returns a fixed-size value for both known and unknown prefixes.
func (r SQLAPIKeys) DigestByPrefix(ctx context.Context, prefix string, fallback []byte) ([]byte, error) {
	var digest []byte
	err := r.DB.QueryRowContext(ctx, "SELECT COALESCE((SELECT secret_hash FROM api_keys WHERE key_prefix=$1), $2)", prefix, fallback).Scan(&digest)
	return digest, err
}

func (r SQLAPIKeys) ByPrefix(ctx context.Context, prefix string) (APIKey, error) {
	return scanAPIKey(r.DB.QueryRowContext(ctx, "SELECT "+apiKeyColumns+" FROM api_keys WHERE key_prefix=$1", prefix))
}

func (r SQLAPIKeys) List(ctx context.Context, owner APIKeyOwner) ([]APIKey, error) {
	var tenantID int64
	if owner.TenantID != nil {
		tenantID = *owner.TenantID
	}
	resellerID := ""
	if owner.ResellerID != nil {
		resellerID = *owner.ResellerID
	}
	rows, err := r.DB.QueryContext(ctx, `SELECT `+apiKeyColumns+` FROM api_keys
		WHERE ($1 OR ($4 <> '' AND reseller_id=$4) OR ($4 = '' AND (tenant_id=$2 OR (tenant_id IS NULL AND reseller_id IS NULL AND user_id=$3 AND $2 = 0))))
		ORDER BY id DESC`, owner.Global, tenantID, owner.UserID, resellerID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := make([]APIKey, 0)
	for rows.Next() {
		key, err := scanAPIKey(rows)
		if err != nil {
			return nil, err
		}
		items = append(items, key)
	}
	return items, rows.Err()
}

// Revoke uses id 0 to revoke the entire owner boundary. A foreign id and an
// already-revoked id have the same externally visible idempotent result.
func (r SQLAPIKeys) Revoke(ctx context.Context, owner APIKeyOwner, id, actor int64) (int64, error) {
	var tenantID, count int64
	if owner.TenantID != nil {
		tenantID = *owner.TenantID
	}
	err := DatabaseTransaction(ctx, r.DB, tenantID, r.Postgres, func(ctx context.Context) error {
		conn := DatabaseConn(ctx, r.DB)
		if r.Postgres && id == 0 && !owner.Global && tenantID == 0 {
			var userID int64
			if err := conn.QueryRowContext(ctx, "SELECT id FROM users WHERE id=$1 FOR UPDATE", owner.UserID).Scan(&userID); err != nil {
				return err
			}
		}
		resellerID := ""
		if owner.ResellerID != nil {
			resellerID = *owner.ResellerID
		}
		result, err := conn.ExecContext(ctx, `UPDATE api_keys SET revoked_by=$1,revoked_at=CURRENT_TIMESTAMP
			WHERE ($2 = 0 OR id=$2) AND ($3 OR ($6 <> '' AND reseller_id=$6) OR ($6 = '' AND (tenant_id=$4 OR (tenant_id IS NULL AND reseller_id IS NULL AND user_id=$5 AND $4 = 0))))
			AND revoked_at IS NULL`, actor, id, owner.Global, tenantID, owner.UserID, resellerID)
		if err != nil {
			return err
		}
		count, err = result.RowsAffected()
		return err
	})
	return count, err
}

func (r SQLAPIKeys) Touch(ctx context.Context, id int64, ip string, at time.Time) error {
	_, err := r.DB.ExecContext(ctx, `UPDATE api_keys SET last_used_ip=$1,last_used_at=$2
		WHERE id=$3 AND revoked_at IS NULL AND (last_used_at IS NULL OR last_used_at <= $4)`,
		ip, r.timestamp(at), id, r.timestamp(at.Add(-time.Minute)))
	return err
}
