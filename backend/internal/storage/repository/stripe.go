package repository

import (
	"context"
	"database/sql"
	"errors"
)

type StripeState struct {
	TenantID        int64  `json:"-"`
	Provider        string `json:"provider"`
	CustomerID      string `json:"-"`
	SubscriptionID  string `json:"-"`
	Status          string `json:"status"`
	RenewalAt       int64  `json:"renewal_at"`
	GraceUntil      int64  `json:"grace_until"`
	CheckoutKey     string `json:"-"`
	CheckoutPlan    int64  `json:"-"`
	CheckoutUntil   int64  `json:"-"`
	PendingJob      int64  `json:"-"`
	PendingStatus   string `json:"-"`
	SuspensionJob   int64  `json:"-"`
	StripeAccountID string `json:"-"`
}

func (b StripeState) BillingSuspended(tenant Tenant) bool {
	return tenant.Status == "suspended" && b.SuspensionJob != 0 && b.SuspensionJob == tenant.ServiceStatusJobID
}

func (b StripeState) DesiredServiceStatus(tenant Tenant, now int64) string {
	switch {
	case (b.Provider == "stripe" || b.Provider == "payment_gateway") && (b.Status == "unpaid" || b.Status == "canceled" || b.Status == "paused" || (b.Status == "past_due" && b.GraceUntil > 0 && b.GraceUntil <= now)):
		if tenant.Status == "active" {
			return "suspended"
		}
	case (b.Provider == "stripe" || b.Provider == "payment_gateway") && (b.Status == "" || b.Status == "incomplete" || b.Status == "manual"):
		if tenant.Status == "pending_payment" {
			return ""
		}
	case b.Provider == "manual" || b.Status == "active" || b.Status == "trialing":
		if tenant.Status == "pending_payment" {
			return ""
		}
		if b.BillingSuspended(tenant) {
			return "active"
		}
	}
	return ""
}

func (r SQLBilling) StripeState(ctx context.Context, id int64) (StripeState, error) {
	b := StripeState{TenantID: id, Provider: "manual"}
	err := DatabaseConn(ctx, r.DB).QueryRowContext(ctx, `SELECT provider,COALESCE(customer_id,''),subscription_id,status,renewal_at,grace_until,
  checkout_key,checkout_plan,checkout_until,pending_job,pending_status,suspension_job,COALESCE(stripe_account_id,'') FROM tenant_billing WHERE tenant_id=$1`, id).
		Scan(&b.Provider, &b.CustomerID, &b.SubscriptionID, &b.Status, &b.RenewalAt, &b.GraceUntil, &b.CheckoutKey, &b.CheckoutPlan, &b.CheckoutUntil, &b.PendingJob, &b.PendingStatus, &b.SuspensionJob, &b.StripeAccountID)
	if errors.Is(err, sql.ErrNoRows) {
		err = nil
	}
	return b, err
}

func (r SQLBilling) SaveStripeState(ctx context.Context, b StripeState) error {
	_, err := DatabaseConn(ctx, r.DB).ExecContext(ctx, `INSERT INTO tenant_billing
  (tenant_id,provider,customer_id,subscription_id,status,renewal_at,grace_until,checkout_key,checkout_plan,checkout_until,pending_job,pending_status,suspension_job,stripe_account_id)
  VALUES ($1,$2,NULLIF($3,''),$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14)
  ON CONFLICT (tenant_id) DO UPDATE SET provider=excluded.provider,customer_id=excluded.customer_id,subscription_id=excluded.subscription_id,
  status=excluded.status,renewal_at=excluded.renewal_at,grace_until=excluded.grace_until,checkout_key=excluded.checkout_key,
  checkout_plan=excluded.checkout_plan,checkout_until=excluded.checkout_until,pending_job=excluded.pending_job,pending_status=excluded.pending_status,
  suspension_job=excluded.suspension_job,stripe_account_id=excluded.stripe_account_id`, b.TenantID, b.Provider, b.CustomerID, b.SubscriptionID, b.Status, b.RenewalAt, b.GraceUntil,
		b.CheckoutKey, b.CheckoutPlan, b.CheckoutUntil, b.PendingJob, b.PendingStatus, b.SuspensionJob, b.StripeAccountID)
	return err
}

func (r SQLBilling) ByStripeCustomer(ctx context.Context, customer string) (int64, error) {
	var id int64
	err := DatabaseConn(ctx, r.DB).QueryRowContext(ctx, `SELECT tenant_id FROM tenant_billing WHERE customer_id=$1 AND COALESCE(stripe_account_id,'')=''`, customer).Scan(&id)
	return id, err
}

func (r SQLBilling) ByStripeCustomerAccount(ctx context.Context, customer, accountID string) (int64, error) {
	var id int64
	err := DatabaseConn(ctx, r.DB).QueryRowContext(ctx, `SELECT tenant_id FROM tenant_billing WHERE customer_id=$1 AND stripe_account_id=$2`, customer, accountID).Scan(&id)
	return id, err
}

func (r SQLBilling) BySubscriptionID(ctx context.Context, subscription string) (int64, error) {
	var id int64
	err := DatabaseConn(ctx, r.DB).QueryRowContext(ctx, `SELECT tenant_id FROM tenant_billing WHERE subscription_id=$1`, subscription).Scan(&id)
	return id, err
}

func (r SQLBilling) ClaimGatewayEvent(ctx context.Context, id string, now int64) (bool, error) {
	result, err := DatabaseConn(ctx, r.DB).ExecContext(ctx, `INSERT INTO payment_gateway_events (id,received_at) VALUES ($1,$2) ON CONFLICT(id) DO NOTHING`, id, now)
	if err != nil {
		return false, err
	}
	n, err := result.RowsAffected()
	return n == 1, err
}

func (r SQLBilling) StripeEventClaimed(ctx context.Context, id string) (bool, error) {
	var exists bool
	err := DatabaseConn(ctx, r.DB).QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM stripe_events WHERE id=$1)`, id).Scan(&exists)
	return exists, err
}

func (r SQLBilling) ClaimStripeEvent(ctx context.Context, id string, now int64) (bool, error) {
	result, err := DatabaseConn(ctx, r.DB).ExecContext(ctx, `INSERT INTO stripe_events (id,received_at) VALUES ($1,$2) ON CONFLICT(id) DO NOTHING`, id, now)
	if err != nil {
		return false, err
	}
	n, err := result.RowsAffected()
	return n == 1, err
}

func (r SQLBilling) StripeReconcileIDs(ctx context.Context, now int64) ([]int64, error) {
	rows, err := DatabaseConn(ctx, r.DB).QueryContext(ctx, `SELECT b.tenant_id FROM tenant_billing b JOIN tenants t ON t.id=b.tenant_id
 WHERE (t.status='active' AND b.provider IN ('stripe','payment_gateway') AND (b.status IN ('unpaid','canceled','paused') OR
 (b.status='past_due' AND b.grace_until>0 AND b.grace_until<=$1)))
 OR (t.status='suspended' AND b.suspension_job>0 AND b.suspension_job=t.service_status_job_id
 AND (b.provider='manual' OR b.status IN ('active','trialing'))) ORDER BY b.tenant_id`, now)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}
