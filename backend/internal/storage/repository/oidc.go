package repository

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

type OIDCIdentity struct {
	Issuer, Subject, Email string
	UserID                 int64
}

type OIDCLoginState struct {
	State, Nonce, Verifier, Next string
	ExpiresAt                    int64
}

type OIDCRepository interface {
	Identity(context.Context, string, string) (OIDCIdentity, error)
	IdentityByUser(context.Context, int64) (OIDCIdentity, error)
	SaveIdentity(context.Context, OIDCIdentity) error
	SaveLoginState(context.Context, OIDCLoginState) error
	TakeLoginState(context.Context, string, time.Time) (OIDCLoginState, error)
}

type SQLOIDC struct{ DB *sql.DB }

func (r SQLOIDC) Identity(ctx context.Context, issuer, subject string) (OIDCIdentity, error) {
	var item OIDCIdentity
	err := DatabaseConn(ctx, r.DB).QueryRowContext(ctx, `SELECT issuer,subject,user_id,email FROM oidc_identities WHERE issuer=$1 AND subject=$2`, issuer, subject).
		Scan(&item.Issuer, &item.Subject, &item.UserID, &item.Email)
	return item, err
}

func (r SQLOIDC) IdentityByUser(ctx context.Context, userID int64) (OIDCIdentity, error) {
	var item OIDCIdentity
	err := DatabaseConn(ctx, r.DB).QueryRowContext(ctx, `SELECT issuer,subject,user_id,email FROM oidc_identities WHERE user_id=$1 ORDER BY updated_at DESC LIMIT 1`, userID).
		Scan(&item.Issuer, &item.Subject, &item.UserID, &item.Email)
	return item, err
}

func (r SQLOIDC) SaveIdentity(ctx context.Context, item OIDCIdentity) error {
	_, err := DatabaseConn(ctx, r.DB).ExecContext(ctx, `INSERT INTO oidc_identities (issuer,subject,user_id,email,created_at,updated_at)
VALUES ($1,$2,$3,$4,CURRENT_TIMESTAMP,CURRENT_TIMESTAMP)
ON CONFLICT (issuer,subject) DO UPDATE SET user_id=excluded.user_id,email=excluded.email,updated_at=CURRENT_TIMESTAMP`,
		item.Issuer, item.Subject, item.UserID, item.Email)
	return err
}

func (r SQLOIDC) SaveLoginState(ctx context.Context, state OIDCLoginState) error {
	_, err := DatabaseConn(ctx, r.DB).ExecContext(ctx, `INSERT INTO oidc_login_states (state,nonce,code_verifier,next_path,expires_at) VALUES ($1,$2,$3,$4,$5)`,
		state.State, state.Nonce, state.Verifier, state.Next, state.ExpiresAt)
	return err
}

func (r SQLOIDC) TakeLoginState(ctx context.Context, state string, now time.Time) (OIDCLoginState, error) {
	var item OIDCLoginState
	err := DatabaseConn(ctx, r.DB).QueryRowContext(ctx, `DELETE FROM oidc_login_states WHERE state=$1 AND expires_at>$2 RETURNING state,nonce,code_verifier,next_path,expires_at`, state, now.Unix()).
		Scan(&item.State, &item.Nonce, &item.Verifier, &item.Next, &item.ExpiresAt)
	_, _ = DatabaseConn(ctx, r.DB).ExecContext(ctx, `DELETE FROM oidc_login_states WHERE expires_at<=$1`, now.Unix())
	return item, err
}

func IsNotFound(err error) bool { return errors.Is(err, sql.ErrNoRows) }
