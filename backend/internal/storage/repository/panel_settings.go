package repository

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

type SetupState struct {
	Completed   bool
	TokenHash   string
	CompletedAt *time.Time
}

type PanelSetting struct {
	Key    string
	Value  string
	Secret bool
}

type SetupRepository interface {
	State(context.Context) (SetupState, error)
	SaveTokenHash(context.Context, string) error
	Complete(context.Context) error
	PlatformAdminExists(context.Context) (bool, error)
	PlatformAdmin(context.Context) (User, error)
	CreatePlatformAdmin(context.Context, User) (User, error)
	SaveSignupVerification(context.Context, int64, string, int64) error
	ConsumeSignupVerification(context.Context, string, int64) (int64, error)
}

type PanelSettingsRepository interface {
	Get(context.Context, string) (PanelSetting, error)
	List(context.Context) ([]PanelSetting, error)
	Put(context.Context, PanelSetting) error
	Delete(context.Context, string) error
}

type SQLSetup struct {
	DB       *sql.DB
	Postgres bool
}

type SQLPanelSettings struct {
	DB       *sql.DB
	Postgres bool
}

func (r SQLSetup) State(ctx context.Context) (SetupState, error) {
	var state SetupState
	var completed any
	var completedAt sql.NullTime
	err := DatabaseConn(ctx, r.DB).QueryRowContext(ctx, `SELECT completed, token_hash, completed_at FROM setup_state WHERE id=1`).
		Scan(&completed, &state.TokenHash, &completedAt)
	if err != nil {
		return SetupState{}, err
	}
	state.Completed = truthy(completed)
	if completedAt.Valid {
		t := completedAt.Time.UTC()
		state.CompletedAt = &t
	}
	return state, nil
}

func (r SQLSetup) SaveTokenHash(ctx context.Context, hash string) error {
	_, err := DatabaseConn(ctx, r.DB).ExecContext(ctx, `UPDATE setup_state SET token_hash=$1, updated_at=CURRENT_TIMESTAMP WHERE id=1 AND completed=$2`, hash, r.falseValue())
	return err
}

func (r SQLSetup) Complete(ctx context.Context) error {
	_, err := DatabaseConn(ctx, r.DB).ExecContext(ctx, `UPDATE setup_state SET completed=$1, token_hash='', completed_at=CURRENT_TIMESTAMP, updated_at=CURRENT_TIMESTAMP WHERE id=1`, r.trueValue())
	return err
}

func (r SQLSetup) PlatformAdminExists(ctx context.Context) (bool, error) {
	var count int
	err := DatabaseConn(ctx, r.DB).QueryRowContext(ctx, `SELECT COUNT(*) FROM users WHERE role='admin' AND tenant_id IS NULL`).Scan(&count)
	return count > 0, err
}

func (r SQLSetup) CreatePlatformAdmin(ctx context.Context, user User) (User, error) {
	result, err := DatabaseConn(ctx, r.DB).ExecContext(ctx, `INSERT INTO users (tenant_id, role, username, password_hash, status, created_at, updated_at)
SELECT NULL, 'admin', $1, $2, 'active', CURRENT_TIMESTAMP, CURRENT_TIMESTAMP
WHERE NOT EXISTS (SELECT 1 FROM users WHERE role='admin' AND tenant_id IS NULL)`, user.Username, user.PasswordHash)
	if err != nil {
		return User{}, err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return User{}, err
	}
	if n == 0 {
		return User{}, errors.New("administrator already exists")
	}
	return r.PlatformAdmin(ctx)
}

func (r SQLSetup) SaveSignupVerification(ctx context.Context, userID int64, tokenHash string, expiresAt int64) error {
	_, err := DatabaseConn(ctx, r.DB).ExecContext(ctx, `INSERT INTO signup_verifications (user_id, token_hash, expires_at) VALUES ($1,$2,$3)
ON CONFLICT(user_id) DO UPDATE SET token_hash=excluded.token_hash, expires_at=excluded.expires_at`, userID, tokenHash, expiresAt)
	return err
}

func (r SQLSetup) ConsumeSignupVerification(ctx context.Context, tokenHash string, now int64) (int64, error) {
	var userID int64
	err := DatabaseConn(ctx, r.DB).QueryRowContext(ctx, `DELETE FROM signup_verifications WHERE token_hash=$1 AND expires_at>$2 RETURNING user_id`, tokenHash, now).Scan(&userID)
	return userID, err
}

func (r SQLSetup) PlatformAdmin(ctx context.Context) (User, error) {
	var user User
	var tenant sql.NullInt64
	err := DatabaseConn(ctx, r.DB).QueryRowContext(ctx, `SELECT id, tenant_id, role, username, password_hash, status, created_at, updated_at FROM users WHERE role='admin' AND tenant_id IS NULL ORDER BY id LIMIT 1`).
		Scan(&user.ID, &tenant, &user.Role, &user.Username, &user.PasswordHash, &user.Status, &user.CreatedAt, &user.UpdatedAt)
	if tenant.Valid {
		id := tenant.Int64
		user.TenantID = &id
	}
	return user, err
}

func (r SQLPanelSettings) Get(ctx context.Context, key string) (PanelSetting, error) {
	var item PanelSetting
	var secret any
	err := DatabaseConn(ctx, r.DB).QueryRowContext(ctx, `SELECT key, value, secret FROM panel_settings WHERE key=$1`, key).Scan(&item.Key, &item.Value, &secret)
	if errors.Is(err, sql.ErrNoRows) {
		return PanelSetting{}, err
	}
	item.Secret = truthy(secret)
	return item, err
}

func (r SQLPanelSettings) List(ctx context.Context) ([]PanelSetting, error) {
	rows, err := DatabaseConn(ctx, r.DB).QueryContext(ctx, `SELECT key, value, secret FROM panel_settings ORDER BY key`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := make([]PanelSetting, 0)
	for rows.Next() {
		var item PanelSetting
		var secret any
		if err := rows.Scan(&item.Key, &item.Value, &secret); err != nil {
			return nil, err
		}
		item.Secret = truthy(secret)
		items = append(items, item)
	}
	return items, rows.Err()
}

func (r SQLPanelSettings) Put(ctx context.Context, item PanelSetting) error {
	_, err := DatabaseConn(ctx, r.DB).ExecContext(ctx, `
INSERT INTO panel_settings (key, value, secret, updated_at) VALUES ($1,$2,$3,CURRENT_TIMESTAMP)
ON CONFLICT(key) DO UPDATE SET value=excluded.value, secret=excluded.secret, updated_at=CURRENT_TIMESTAMP`,
		item.Key, item.Value, r.boolValue(item.Secret))
	return err
}

func (r SQLPanelSettings) Delete(ctx context.Context, key string) error {
	_, err := DatabaseConn(ctx, r.DB).ExecContext(ctx, `DELETE FROM panel_settings WHERE key=$1`, key)
	return err
}

func (r SQLSetup) trueValue() any {
	if r.Postgres {
		return true
	}
	return 1
}

func (r SQLSetup) falseValue() any {
	if r.Postgres {
		return false
	}
	return 0
}

func (r SQLPanelSettings) boolValue(v bool) any {
	if r.Postgres {
		return v
	}
	if v {
		return 1
	}
	return 0
}

func truthy(value any) bool {
	switch v := value.(type) {
	case bool:
		return v
	case int64:
		return v != 0
	case int:
		return v != 0
	case []byte:
		return string(v) == "1" || string(v) == "t" || string(v) == "true"
	case string:
		return v == "1" || v == "t" || v == "true"
	default:
		return false
	}
}
