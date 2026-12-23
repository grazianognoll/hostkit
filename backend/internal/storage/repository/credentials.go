package repository

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"time"
)

func TokenDigest(token string) string {
	digest := sha256.Sum256([]byte(token))
	return hex.EncodeToString(digest[:])
}

type SQLSessions struct {
	DB *sql.DB
}

const sessionColumns = "id,user_id,csrf_token,expires_at,last_seen_at,created_at,remote_addr,user_agent,impersonator_id"

func scanSession(row *sql.Row, token string) (Session, error) {
	var s Session
	err := row.Scan(&s.ID, &s.UserID, &s.CSRFToken, &s.ExpiresAt, &s.LastSeenAt, &s.CreatedAt,
		&s.RemoteAddr, &s.UserAgent, &s.ImpersonatorID)
	s.TokenID = token
	s.Impersonate = s.ImpersonatorID != 0
	return s, err
}

func (r SQLSessions) Create(ctx context.Context, s Session) (Session, error) {
	tx, err := r.DB.BeginTx(ctx, nil)
	if err != nil {
		return Session{}, err
	}
	defer tx.Rollback()
	if s.ImpersonatorID != 0 {
		if err := exactlyOne(tx.ExecContext(ctx, `UPDATE users SET password_hash=password_hash WHERE id=$1 AND role='admin'`,
			s.ImpersonatorID)); err != nil {
			return Session{}, err
		}
		if err := credentialSessionExists(ctx, tx, s.ImpersonatorID, s.IssuerToken); err != nil {
			return Session{}, err
		}
	}
	if s.ExpectedPasswordHash != "" {
		if err := lockCredentialUser(ctx, tx, s.UserID, s.ExpectedPasswordHash); err != nil {
			return Session{}, err
		}
	}

	if s.Impersonate != (s.ImpersonatorID != 0) {
		return Session{}, sql.ErrNoRows
	}
	row := tx.QueryRowContext(ctx, `INSERT INTO sessions
		(user_id,token_id,csrf_token,expires_at,last_seen_at,remote_addr,user_agent,impersonate,impersonator_id)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9) RETURNING `+sessionColumns,
		s.UserID, TokenDigest(s.TokenID), s.CSRFToken, s.ExpiresAt.UTC(), s.LastSeenAt.UTC(),
		s.RemoteAddr, s.UserAgent, s.Impersonate, s.ImpersonatorID)
	out, err := scanSession(row, s.TokenID)
	if err != nil {
		return Session{}, err
	}
	return out, tx.Commit()
}

func (r SQLSessions) ByTokenID(ctx context.Context, token string) (Session, error) {
	return scanSession(r.DB.QueryRowContext(ctx, `SELECT `+sessionColumns+` FROM sessions WHERE token_id=$1`,
		TokenDigest(token)), token)
}

func (r SQLSessions) TouchByTokenID(ctx context.Context, token string) error {
	_, err := r.DB.ExecContext(ctx, `UPDATE sessions SET last_seen_at=CURRENT_TIMESTAMP WHERE token_id=$1`, TokenDigest(token))
	return err
}

func (r SQLSessions) DeleteByTokenID(ctx context.Context, token string) error {
	_, err := r.DB.ExecContext(ctx, `DELETE FROM sessions WHERE token_id=$1`, TokenDigest(token))
	return err
}

func (r SQLSessions) DeleteByUserID(ctx context.Context, userID int64) error {
	_, err := r.DB.ExecContext(ctx, `DELETE FROM sessions WHERE user_id=$1 OR impersonator_id=$1`, userID)
	return err
}

func (r SQLSessions) DeleteExpired(ctx context.Context) (int64, error) {
	result, err := r.DB.ExecContext(ctx, `DELETE FROM sessions WHERE expires_at <= CURRENT_TIMESTAMP`)
	if err != nil {
		return 0, err
	}
	return result.RowsAffected()
}

type SQLResetTokens struct {
	DB *sql.DB
}

func scanResetToken(row *sql.Row) (PasswordResetToken, error) {
	var token PasswordResetToken
	err := row.Scan(&token.ID, &token.UserID, &token.ExpiresAt, &token.Used, &token.CreatedAt)
	return token, err
}

func (r SQLResetTokens) Create(ctx context.Context, token PasswordResetToken) (PasswordResetToken, error) {
	return scanResetToken(DatabaseConn(ctx, r.DB).QueryRowContext(ctx, `INSERT INTO password_reset_tokens (user_id,token,expires_at)
		VALUES ($1,$2,$3) RETURNING id,user_id,expires_at,used,created_at`, token.UserID, TokenDigest(token.Token), token.ExpiresAt.UTC()))
}

func (r SQLResetTokens) ByToken(ctx context.Context, token string) (PasswordResetToken, error) {
	return scanResetToken(r.DB.QueryRowContext(ctx, `SELECT id,user_id,expires_at,used,created_at
		FROM password_reset_tokens WHERE token=$1`, TokenDigest(token)))
}

func (r SQLResetTokens) DeleteExpired(ctx context.Context) (int64, error) {
	result, err := r.DB.ExecContext(ctx, `DELETE FROM password_reset_tokens WHERE expires_at <= CURRENT_TIMESTAMP OR used=TRUE`)
	if err != nil {
		return 0, err
	}
	return result.RowsAffected()
}

func exactlyOne(result sql.Result, err error) error {
	if err != nil {
		return err
	}
	count, err := result.RowsAffected()
	if err == nil && count != 1 {
		return sql.ErrNoRows
	}
	return err
}

func lockCredentialUser(ctx context.Context, conn DatabaseConnection, userID int64, passwordHash string) error {
	return exactlyOne(conn.ExecContext(ctx, `UPDATE users SET password_hash=password_hash WHERE id=$1 AND password_hash=$2 AND status='active'`,
		userID, passwordHash))
}

func credentialSessionExists(ctx context.Context, conn DatabaseConnection, userID int64, token string) error {
	var id int64
	return conn.QueryRowContext(ctx, `SELECT id FROM sessions
		WHERE user_id=$1 AND token_id=$2 AND impersonator_id=0 AND expires_at>$3`,
		userID, TokenDigest(token), time.Now().UTC()).Scan(&id)
}

// WithCredentialSession fences factor writes against a concurrent password change.
func WithCredentialSession(ctx context.Context, db *sql.DB, userID int64, passwordHash, token string, fn func(context.Context) error) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := lockCredentialUser(ctx, tx, userID, passwordHash); err != nil {
		return err
	}
	if err := credentialSessionExists(ctx, tx, userID, token); err != nil {
		return err
	}
	if err := fn(context.WithValue(ctx, databaseTransactionKey{}, databaseTransaction{db, tx})); err != nil {
		return err
	}
	return tx.Commit()
}

// ChangePassword atomically invalidates other credentials and optionally redeems a reset token.
func ChangePassword(ctx context.Context, db *sql.DB, userID int64, previousHash, newHash, keepToken, resetToken string) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := exactlyOne(tx.ExecContext(ctx, `UPDATE users SET password_hash=$1, updated_at=CURRENT_TIMESTAMP
		WHERE id=$2 AND password_hash=$3`, newHash, userID, previousHash)); err != nil {
		return err
	}
	if keepToken != "" {
		if err := credentialSessionExists(ctx, tx, userID, keepToken); err != nil {
			return err
		}
	}
	if resetToken != "" {
		if err := exactlyOne(tx.ExecContext(ctx, `UPDATE password_reset_tokens SET used=TRUE
			WHERE user_id=$1 AND token=$2 AND used=FALSE AND expires_at>$3`, userID, TokenDigest(resetToken), time.Now().UTC())); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM sessions WHERE (user_id=$1 AND token_id<>$2) OR impersonator_id=$1`,
		userID, TokenDigest(keepToken)); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM auth_factors WHERE user_id=$1 AND type='totp' AND enabled=FALSE`, userID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM password_reset_tokens WHERE user_id=$1 AND used=FALSE`, userID); err != nil {
		return err
	}
	return tx.Commit()
}

func ReplaceRecoveryCodes(ctx context.Context, db *sql.DB, userID int64, hashes []string) error {
	replace := func(conn DatabaseConnection) error {
		if _, err := conn.ExecContext(ctx, `DELETE FROM recovery_codes WHERE user_id=$1`, userID); err != nil {
			return err
		}
		for _, hash := range hashes {
			if _, err := conn.ExecContext(ctx, `INSERT INTO recovery_codes (user_id,code_hash) VALUES ($1,$2)`, userID, hash); err != nil {
				return err
			}
		}
		return nil
	}
	if conn := DatabaseConn(ctx, db); conn != db {
		return replace(conn)
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := replace(tx); err != nil {
		return err
	}
	return tx.Commit()
}
