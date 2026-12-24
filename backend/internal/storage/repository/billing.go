package repository

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

type UsageRecord struct {
	TenantID      int64  `json:"tenant_id"`
	Day           string `json:"day"`
	MeasuredAt    int64  `json:"measured_at"`
	DiskBytes     *int64 `json:"disk_bytes"`
	MySQLBytes    *int64 `json:"mysql_bytes"`
	PostgresBytes *int64 `json:"postgres_bytes"`
	MailBytes     *int64 `json:"mail_bytes"`
	BackupBytes   *int64 `json:"backup_bytes"`
	Sites         int64  `json:"sites"`
	Domains       int64  `json:"domains"`
	Databases     int64  `json:"databases"`
	Mailboxes     int64  `json:"mailboxes"`
}

type BillingEvent struct {
	ID         string          `json:"id"`
	Type       string          `json:"type"`
	TenantID   int64           `json:"tenant_id"`
	OccurredAt int64           `json:"occurred_at"`
	Data       json.RawMessage `json:"data"`
	Attempts   int64           `json:"-"`
}

type BillingRepository interface {
	SaveStripeInvoice(context.Context, string, int64, StripeInvoice) error
	StripeInvoices(context.Context, int64, int, int) ([]StripeInvoice, error)
	StripeState(context.Context, int64) (StripeState, error)
	ByStripeCustomer(context.Context, string) (int64, error)
	ByStripeCustomerAccount(ctx context.Context, customer, accountID string) (int64, error)
	BySubscriptionID(context.Context, string) (int64, error)
	SaveStripeState(context.Context, StripeState) error
	StripeEventClaimed(context.Context, string) (bool, error)
	ClaimStripeEvent(context.Context, string, int64) (bool, error)
	ClaimGatewayEvent(context.Context, string, int64) (bool, error)
	StripeReconcileIDs(context.Context, int64) ([]int64, error)
	Deliveries(context.Context, int64, int) ([]BillingDelivery, error)
	RetryDelivery(context.Context, int64, string, time.Time) (bool, error)
	Counts(context.Context, int64) (UsageRecord, error)
	LatestUsage(context.Context, int64) (*UsageRecord, error)
	Usage(context.Context, int64, string, string) ([]UsageRecord, error)
	RecordUsage(context.Context, UsageRecord) error
	Enqueue(context.Context, BillingEvent) error
	Claim(context.Context, time.Time, time.Duration) (BillingEvent, error)
	Complete(context.Context, BillingEvent, time.Time, string, time.Time) error
}

type SQLBilling struct{ DB *sql.DB }

const usageFields = "tenant_id,usage_day,measured_at,disk_bytes,mysql_bytes,postgres_bytes,mail_bytes,backup_bytes,sites,domains,databases,mailboxes"

func (r SQLBilling) Usage(ctx context.Context, tenant int64, from, to string) ([]UsageRecord, error) {
	rows, err := DatabaseConn(ctx, r.DB).QueryContext(ctx, "SELECT "+usageFields+" FROM usage_records WHERE tenant_id=$1 AND usage_day >= $2 AND usage_day < $3 ORDER BY usage_day", tenant, from, to)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := make([]UsageRecord, 0)
	for rows.Next() {
		var u UsageRecord
		if err := scanUsage(rows, &u); err != nil {
			return nil, err
		}
		result = append(result, u)
	}
	return result, rows.Err()
}

// RecordUsage runs inside the tenant transaction so the snapshot and event
// either both commit or both roll back.
func (r SQLBilling) RecordUsage(ctx context.Context, u UsageRecord) error {
	conn := DatabaseConn(ctx, r.DB)
	if conn == r.DB {
		return fmt.Errorf("record usage requires a tenant transaction")
	}
	res, err := conn.ExecContext(ctx, "INSERT INTO usage_records ("+usageFields+") VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12) ON CONFLICT(tenant_id,usage_day) DO NOTHING",
		u.TenantID, u.Day, u.MeasuredAt, u.DiskBytes, u.MySQLBytes, u.PostgresBytes, u.MailBytes, u.BackupBytes, u.Sites, u.Domains, u.Databases, u.Mailboxes)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil || n == 0 {
		return err
	}
	data, err := json.Marshal(u)
	if err != nil {
		return err
	}
	return r.Enqueue(ctx, BillingEvent{ID: fmt.Sprintf("usage.daily:%d:%s", u.TenantID, u.Day), Type: "usage.daily", TenantID: u.TenantID, OccurredAt: u.MeasuredAt, Data: data})
}

func (r SQLBilling) Enqueue(ctx context.Context, e BillingEvent) error {
	_, err := DatabaseConn(ctx, r.DB).ExecContext(ctx, `INSERT INTO billing_outbox(event_id,event_type,tenant_id,occurred_at,data)
 VALUES ($1,$2,$3,$4,$5) ON CONFLICT(event_id) DO NOTHING`, e.ID, e.Type, e.TenantID, e.OccurredAt, string(e.Data))
	return err
}

func (r SQLBilling) Claim(ctx context.Context, at time.Time, lease time.Duration) (BillingEvent, error) {
	var e BillingEvent
	var data string
	err := r.DB.QueryRowContext(ctx, `WITH request AS (
 SELECT CAST($1 AS BIGINT) AS now_at,CAST($2 AS BIGINT) AS until_at
 )
 UPDATE billing_outbox SET status='delivering',attempts=attempts+1,lease_until=(SELECT until_at FROM request)
 WHERE event_id=(SELECT event_id FROM billing_outbox,request WHERE status<>'delivered' AND next_attempt_at<=now_at AND lease_until<=now_at
 ORDER BY next_attempt_at,occurred_at,event_id LIMIT 1)
 AND status<>'delivered' AND lease_until<=(SELECT now_at FROM request) AND next_attempt_at<=(SELECT now_at FROM request)
 RETURNING event_id,event_type,tenant_id,occurred_at,data,attempts`, at.Unix(), at.Add(lease).Unix()).Scan(&e.ID, &e.Type, &e.TenantID, &e.OccurredAt, &data, &e.Attempts)
	e.Data = json.RawMessage(data)
	return e, err
}

func (r SQLBilling) Complete(ctx context.Context, e BillingEvent, at time.Time, failure string, next time.Time) error {
	status := "delivered"
	var delivered *int64
	if failure == "" {
		timestamp := at.Unix()
		delivered = &timestamp
	} else {
		status = "pending"
	}
	_, err := r.DB.ExecContext(ctx, `UPDATE billing_outbox SET status=$1,delivered_at=$2,last_error=$3,next_attempt_at=$4,lease_until=0
 WHERE event_id=$5 AND attempts=$6 AND status='delivering'`, status, delivered, failure, next.Unix(), e.ID, e.Attempts)
	return err
}

func (r SQLBilling) Counts(ctx context.Context, id int64) (UsageRecord, error) {
	u := UsageRecord{TenantID: id}
	err := DatabaseConn(ctx, r.DB).QueryRowContext(ctx, `WITH tenant AS (SELECT id FROM tenants WHERE id=$1)
 SELECT (SELECT COUNT(*) FROM sites WHERE tenant_id=tenant.id),
 (SELECT COUNT(*) FROM domains d JOIN sites s ON d.site_id=s.id WHERE s.tenant_id=tenant.id),
 (SELECT COUNT(*) FROM managed_databases WHERE tenant_id=tenant.id),
 (SELECT COUNT(*) FROM mailcow_mailboxes WHERE tenant_id=tenant.id) FROM tenant`, id).
		Scan(&u.Sites, &u.Domains, &u.Databases, &u.Mailboxes)
	return u, err
}

func scanUsage(row interface{ Scan(...any) error }, u *UsageRecord) error {
	return row.Scan(&u.TenantID, &u.Day, &u.MeasuredAt, &u.DiskBytes, &u.MySQLBytes, &u.PostgresBytes, &u.MailBytes, &u.BackupBytes, &u.Sites, &u.Domains, &u.Databases, &u.Mailboxes)
}

func (r SQLBilling) LatestUsage(ctx context.Context, id int64) (*UsageRecord, error) {
	var u UsageRecord
	err := scanUsage(DatabaseConn(ctx, r.DB).QueryRowContext(ctx, "SELECT "+usageFields+" FROM usage_records WHERE tenant_id=$1 ORDER BY usage_day DESC LIMIT 1", id), &u)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return &u, err
}

type BillingDelivery struct {
	ID          string `json:"id"`
	TenantID    int64  `json:"tenant_id"`
	Type        string `json:"type"`
	Status      string `json:"status"`
	Attempts    int64  `json:"attempts"`
	NextAttempt int64  `json:"next_attempt_at"`
	Delivered   *int64 `json:"delivered_at"`
	LastError   string `json:"last_error"`
}

func (r SQLBilling) Deliveries(ctx context.Context, tenant int64, offset int) ([]BillingDelivery, error) {
	const columns = "SELECT event_id,tenant_id,event_type,status,attempts,next_attempt_at,delivered_at,last_error FROM billing_outbox"
	const order = " ORDER BY occurred_at DESC,event_id DESC LIMIT 50 OFFSET $1"
	var rows *sql.Rows
	var err error
	if tenant == 0 {
		rows, err = r.DB.QueryContext(ctx, columns+order, offset)
	} else {
		rows, err = r.DB.QueryContext(ctx, columns+" WHERE tenant_id=$1 ORDER BY occurred_at DESC,event_id DESC LIMIT 50 OFFSET $2", tenant, offset)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := make([]BillingDelivery, 0)
	for rows.Next() {
		var d BillingDelivery
		if err := rows.Scan(&d.ID, &d.TenantID, &d.Type, &d.Status, &d.Attempts, &d.NextAttempt, &d.Delivered, &d.LastError); err != nil {
			return nil, err
		}
		result = append(result, d)
	}
	return result, rows.Err()
}

func (r SQLBilling) RetryDelivery(ctx context.Context, tenant int64, id string, at time.Time) (bool, error) {
	result, err := r.DB.ExecContext(ctx, `UPDATE billing_outbox SET next_attempt_at=$1
	WHERE tenant_id=$2 AND event_id=$3 AND status='pending' AND last_error<>'' AND lease_until<=$1`, at.Unix(), tenant, id)
	if err != nil {
		return false, err
	}
	n, err := result.RowsAffected()
	return n == 1, err
}
