package repository

import (
	"context"
	"database/sql"
	"time"
)

type WebmailSSOToken struct {
	ID        int64
	TenantID  int64
	MailboxID int64
	UserID    int64
	ExpiresAt time.Time
	UsedAt    sql.NullTime
	CreatedAt time.Time
}

type WebmailSSORepository interface {
	Create(context.Context, string, WebmailSSOToken) error
	Consume(context.Context, string, time.Time) (WebmailSSOToken, error)
	DeleteExpired(context.Context, time.Time) (int64, error)
}

type SQLWebmailSSO struct {
	DB *sql.DB
}

func (r SQLWebmailSSO) Create(ctx context.Context, digest string, token WebmailSSOToken) error {
	_, err := DatabaseConn(ctx, r.DB).ExecContext(ctx, `INSERT INTO webmail_sso_tokens
		(token_digest, tenant_id, mailbox_id, user_id, expires_at)
		VALUES ($1,$2,$3,$4,$5)`, digest, token.TenantID, token.MailboxID, token.UserID, token.ExpiresAt.UTC())
	return err
}

func (r SQLWebmailSSO) Consume(ctx context.Context, digest string, now time.Time) (WebmailSSOToken, error) {
	var token WebmailSSOToken
	err := DatabaseConn(ctx, r.DB).QueryRowContext(ctx, `UPDATE webmail_sso_tokens
		SET used_at=$1 WHERE token_digest=$2 AND used_at IS NULL AND expires_at>$1
		RETURNING id, tenant_id, mailbox_id, user_id, expires_at, used_at, created_at`,
		now.UTC(), digest).Scan(&token.ID, &token.TenantID, &token.MailboxID, &token.UserID, &token.ExpiresAt, &token.UsedAt, &token.CreatedAt)
	return token, err
}

func (r SQLWebmailSSO) DeleteExpired(ctx context.Context, now time.Time) (int64, error) {
	result, err := r.DB.ExecContext(ctx, `DELETE FROM webmail_sso_tokens
		WHERE expires_at<=$1 OR (used_at IS NOT NULL AND used_at<=$2)`, now.UTC(), now.Add(-time.Hour).UTC())
	if err != nil {
		return 0, err
	}
	return result.RowsAffected()
}
