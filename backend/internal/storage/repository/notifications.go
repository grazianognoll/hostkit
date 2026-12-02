package repository

import (
	"context"
	"database/sql"
	"errors"
)

type NotificationPreferences struct {
	Quota       bool `json:"quota"`
	Certificate bool `json:"certificate"`
}

type Notification struct {
	Key, Recipient, Template, Params, Status, Error, Lease string
	UserID                                                 *int64
	Attempts                                               int
	CreatedAt, AvailableAt, ExpiresAt                      int64
}

type Delivery struct {
	ID        string `json:"id"`
	Recipient string `json:"recipient"`
	Template  string `json:"template"`
	Status    string `json:"status"`
	Error     string `json:"error"`
	Attempts  int    `json:"attempts"`
	CreatedAt int64  `json:"created_at"`
}

type NotificationRepository interface {
	Preferences(context.Context, int64) (NotificationPreferences, error)
	SetPreferences(context.Context, int64, *bool, *bool) (NotificationPreferences, error)
	Contact(context.Context, int64) (string, error)
	SetContact(context.Context, int64, string) error
	LockResetUser(context.Context, int64, string) error
	TakeCooldown(context.Context, string, int64, int64) (bool, error)
	ClearCooldown(context.Context, string) error
	Enqueue(context.Context, Notification) error
	Claim(context.Context, int64, int64, string) (Notification, error)
	TakeRecipientSlot(context.Context, string, int64, int64) (int64, error)
	BeginSubmission(context.Context, Notification, int64) error
	Finish(context.Context, Notification, string, string, int64) error
	Expire(context.Context, int64) error
	Recent(context.Context) ([]Delivery, error)
}

type SQLNotifications struct {
	DB       *sql.DB
	Postgres bool
}

// Lock the same user row that deletion disables, so queue and submission
// admission cannot race with the deletion transaction.
func (r SQLNotifications) withActiveUser(ctx context.Context, id int64, fn func(context.Context) error) error {
	return DatabaseTransaction(ctx, r.DB, 0, r.Postgres, func(ctx context.Context) error {
		conn := DatabaseConn(ctx, r.DB)
		if err := exactlyOne(conn.ExecContext(ctx, "UPDATE users SET password_hash=password_hash WHERE id=$1 AND status='active'", id)); err != nil {
			return err
		}
		return fn(ctx)
	})
}

func (r SQLNotifications) Preferences(ctx context.Context, id int64) (NotificationPreferences, error) {
	p := NotificationPreferences{Quota: true, Certificate: true}
	err := DatabaseConn(ctx, r.DB).QueryRowContext(ctx, `SELECT quota,certificate FROM notification_preferences WHERE user_id=$1`, id).Scan(&p.Quota, &p.Certificate)
	if errors.Is(err, sql.ErrNoRows) {
		err = nil
	}
	return p, err
}

func (r SQLNotifications) SetPreferences(ctx context.Context, id int64, quota, certificate *bool) (NotificationPreferences, error) {
	var p NotificationPreferences
	err := r.withActiveUser(ctx, id, func(ctx context.Context) error {
		return DatabaseConn(ctx, r.DB).QueryRowContext(ctx, `INSERT INTO notification_preferences(user_id,quota,certificate)
	VALUES ($1,COALESCE(CAST($2 AS BOOLEAN),TRUE),COALESCE(CAST($3 AS BOOLEAN),TRUE))
	ON CONFLICT(user_id) DO UPDATE SET quota=COALESCE(CAST($2 AS BOOLEAN),notification_preferences.quota),
	certificate=COALESCE(CAST($3 AS BOOLEAN),notification_preferences.certificate)
	RETURNING quota,certificate`, id, quota, certificate).Scan(&p.Quota, &p.Certificate)
	})
	return p, err
}

func (r SQLNotifications) Contact(ctx context.Context, id int64) (string, error) {
	var addr string
	err := DatabaseConn(ctx, r.DB).QueryRowContext(ctx, `SELECT address FROM notification_contacts WHERE user_id=$1`, id).Scan(&addr)
	if errors.Is(err, sql.ErrNoRows) {
		err = nil
	}
	return addr, err
}

// SetContact runs in the caller's transaction and fences concurrent reset issuance and redemption.
func (r SQLNotifications) SetContact(ctx context.Context, id int64, addr string) error {
	conn := DatabaseConn(ctx, r.DB)
	if err := exactlyOne(conn.ExecContext(ctx, `UPDATE users SET password_hash=password_hash WHERE id=$1 AND status='active'`, id)); err != nil {
		return err
	}
	old, err := r.Contact(ctx, id)
	if err != nil || old == addr {
		return err
	}
	if _, err := conn.ExecContext(ctx, `INSERT INTO notification_contacts(user_id,address) VALUES ($1,$2)
	ON CONFLICT(user_id) DO UPDATE SET address=excluded.address`, id, addr); err != nil {
		return err
	}
	_, err = conn.ExecContext(ctx, `DELETE FROM password_reset_tokens WHERE user_id=$1 AND used=FALSE`, id)
	return err
}

func (r SQLNotifications) TakeCooldown(ctx context.Context, key string, now, next int64) (bool, error) {
	result, err := DatabaseConn(ctx, r.DB).ExecContext(ctx, `INSERT INTO notification_cooldowns(event_key,next_at) VALUES ($1,$2)
	ON CONFLICT(event_key) DO UPDATE SET next_at=excluded.next_at WHERE notification_cooldowns.next_at<=$3`, key, next, now)
	if err != nil {
		return false, err
	}
	count, err := result.RowsAffected()
	return count == 1, err
}

func (r SQLNotifications) ClearCooldown(ctx context.Context, key string) error {
	_, err := DatabaseConn(ctx, r.DB).ExecContext(ctx, `DELETE FROM notification_cooldowns WHERE event_key=$1`, key)
	return err
}

func (r SQLNotifications) Enqueue(ctx context.Context, n Notification) error {
	enqueue := func(ctx context.Context) error {
		_, err := DatabaseConn(ctx, r.DB).ExecContext(ctx, `INSERT INTO notification_outbox
	(event_key,user_id,recipient,template,params,status,error,created_at,available_at,expires_at)
	VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10) ON CONFLICT(event_key) DO NOTHING`,
			n.Key, n.UserID, n.Recipient, n.Template, n.Params, n.Status, n.Error, n.CreatedAt, n.AvailableAt, n.ExpiresAt)
		return err
	}
	if n.UserID == nil {
		return enqueue(ctx)
	}
	err := r.withActiveUser(ctx, *n.UserID, enqueue)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	return err
}

func (r SQLNotifications) Claim(ctx context.Context, now, until int64, lease string) (Notification, error) {
	var n Notification
	err := r.DB.QueryRowContext(ctx, `UPDATE notification_outbox SET status='leased',lease_until=$2,lease_token=$3
	WHERE event_key=(SELECT event_key FROM notification_outbox WHERE
	((status='pending' AND available_at<=$1) OR (status='leased' AND lease_until<=$1))
	AND (expires_at=0 OR expires_at>$1)
	AND (user_id IS NULL OR EXISTS (SELECT 1 FROM users WHERE users.id=user_id AND status='active'))
	ORDER BY CASE WHEN template='password_reset' THEN 0 ELSE 1 END,available_at,created_at,event_key LIMIT 1)
	AND ((status='pending' AND available_at<=$1) OR (status='leased' AND lease_until<=$1))
	RETURNING event_key,user_id,recipient,template,params,status,attempts,created_at,available_at,expires_at,lease_token`,
		now, until, lease).Scan(&n.Key, &n.UserID, &n.Recipient, &n.Template, &n.Params, &n.Status, &n.Attempts, &n.CreatedAt, &n.AvailableAt, &n.ExpiresAt, &n.Lease)
	return n, err
}

func (r SQLNotifications) TakeRecipientSlot(ctx context.Context, recipient string, now, next int64) (int64, error) {
	var at int64
	err := r.DB.QueryRowContext(ctx, `INSERT INTO notification_rate(recipient,next_at) VALUES ($1,$2)
	ON CONFLICT(recipient) DO UPDATE SET next_at=excluded.next_at WHERE notification_rate.next_at<=$3
	RETURNING next_at`, recipient, next, now).Scan(&at)
	if errors.Is(err, sql.ErrNoRows) {
		err = r.DB.QueryRowContext(ctx, `SELECT next_at FROM notification_rate WHERE recipient=$1`, recipient).Scan(&at)
		return at, err
	}
	return 0, err
}

func (r SQLNotifications) BeginSubmission(ctx context.Context, n Notification, now int64) error {
	submit := func(ctx context.Context) error {
		return exactlyOne(DatabaseConn(ctx, r.DB).ExecContext(ctx, `UPDATE notification_outbox SET status='submitting',attempts=attempts+1,lease_until=CAST($3 AS BIGINT)+30
	WHERE event_key=$1 AND lease_token=$2 AND status='leased' AND lease_until>$3
	AND (expires_at=0 OR expires_at>$3)`, n.Key, n.Lease, now))
	}
	if n.UserID == nil {
		return submit(ctx)
	}
	return r.withActiveUser(ctx, *n.UserID, submit)
}

func (r SQLNotifications) Finish(ctx context.Context, n Notification, status, message string, next int64) error {
	return exactlyOne(r.DB.ExecContext(ctx, `UPDATE notification_outbox SET status=$1,error=$2,available_at=$3,
	lease_token='',lease_until=0,params=CASE WHEN $1='pending' THEN params ELSE '' END
	WHERE event_key=$4 AND lease_token=$5 AND status IN ('leased','submitting')`, status, message, next, n.Key, n.Lease))
}

func (r SQLNotifications) Expire(ctx context.Context, now int64) error {
	_, err := r.DB.ExecContext(ctx, `UPDATE notification_outbox SET status='dead',
	error=CASE WHEN status='submitting' THEN 'SMTP delivery outcome unknown' ELSE 'notification expired' END,
	params='',lease_token='',lease_until=0
	WHERE (status='submitting' AND lease_until<=$1)
	OR ((status='pending' OR (status='leased' AND lease_until<=$1)) AND expires_at>0 AND expires_at<=$1)`, now)
	return err
}

func (r SQLNotifications) Recent(ctx context.Context) ([]Delivery, error) {
	rows, err := r.DB.QueryContext(ctx, `SELECT event_key,recipient,template,status,error,attempts,created_at FROM notification_outbox
	ORDER BY created_at DESC,event_key DESC LIMIT 100`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []Delivery{}
	for rows.Next() {
		var d Delivery
		if err := rows.Scan(&d.ID, &d.Recipient, &d.Template, &d.Status, &d.Error, &d.Attempts, &d.CreatedAt); err != nil {
			return nil, err
		}
		d.ID = TokenDigest(d.ID)
		items = append(items, d)
	}
	return items, rows.Err()
}

func (r SQLNotifications) LockResetUser(ctx context.Context, id int64, passwordHash string) error {
	return lockCredentialUser(ctx, DatabaseConn(ctx, r.DB), id, passwordHash)
}
