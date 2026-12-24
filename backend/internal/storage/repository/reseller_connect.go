package repository

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"
)

var ErrConnectAccountNotFound = errors.New("reseller Connect account not found")

type ResellerConnectAccount struct {
	ResellerID       string    `json:"reseller_id"`
	StripeAccountID  string    `json:"stripe_account_id"`
	OnboardingStatus string    `json:"onboarding_status"`
	ChargesEnabled   bool      `json:"charges_enabled"`
	PayoutsEnabled   bool      `json:"payouts_enabled"`
	DetailsSubmitted bool      `json:"details_submitted"`
	CreatedAt        time.Time `json:"created_at"`
	UpdatedAt        time.Time `json:"updated_at"`
}

func (a ResellerConnectAccount) Active() bool {
	return a.StripeAccountID != "" && a.ChargesEnabled && a.OnboardingStatus == "complete"
}

type ResellerConnectLedgerRow struct {
	TenantID       int64  `json:"tenant_id"`
	CustomerName   string `json:"customer_name"`
	Provider       string `json:"provider"`
	Status         string `json:"status"`
	SubscriptionID string `json:"subscription_id,omitempty"`
	RenewalAt      int64  `json:"renewal_at"`
}

const connectAccountColumns = "reseller_id,stripe_account_id,onboarding_status,charges_enabled,payouts_enabled,details_submitted,created_at,updated_at"

func scanConnectAccount(row interface{ Scan(...any) error }) (ResellerConnectAccount, error) {
	var item ResellerConnectAccount
	err := row.Scan(&item.ResellerID, &item.StripeAccountID, &item.OnboardingStatus, &item.ChargesEnabled, &item.PayoutsEnabled, &item.DetailsSubmitted, &item.CreatedAt, &item.UpdatedAt)
	return item, err
}

func (r SQLResellers) ConnectAccount(ctx context.Context, resellerID string) (ResellerConnectAccount, error) {
	item, err := scanConnectAccount(DatabaseConn(ctx, r.DB).QueryRowContext(ctx, `SELECT `+connectAccountColumns+` FROM reseller_connect_accounts WHERE reseller_id=$1`, resellerID))
	if errors.Is(err, sql.ErrNoRows) {
		return ResellerConnectAccount{}, ErrConnectAccountNotFound
	}
	return item, err
}

func (r SQLResellers) ConnectAccountByStripeID(ctx context.Context, accountID string) (ResellerConnectAccount, error) {
	item, err := scanConnectAccount(DatabaseConn(ctx, r.DB).QueryRowContext(ctx, `SELECT `+connectAccountColumns+` FROM reseller_connect_accounts WHERE stripe_account_id=$1`, accountID))
	if errors.Is(err, sql.ErrNoRows) {
		return ResellerConnectAccount{}, ErrConnectAccountNotFound
	}
	return item, err
}

func (r SQLResellers) SaveConnectAccount(ctx context.Context, item ResellerConnectAccount) (ResellerConnectAccount, error) {
	if item.OnboardingStatus == "" {
		item.OnboardingStatus = "pending"
	}
	_, err := DatabaseConn(ctx, r.DB).ExecContext(ctx, `INSERT INTO reseller_connect_accounts
		(reseller_id,stripe_account_id,onboarding_status,charges_enabled,payouts_enabled,details_submitted)
		VALUES ($1,$2,$3,$4,$5,$6)
		ON CONFLICT (reseller_id) DO UPDATE SET stripe_account_id=excluded.stripe_account_id,onboarding_status=excluded.onboarding_status,
		charges_enabled=excluded.charges_enabled,payouts_enabled=excluded.payouts_enabled,details_submitted=excluded.details_submitted,updated_at=CURRENT_TIMESTAMP`,
		item.ResellerID, item.StripeAccountID, item.OnboardingStatus, item.ChargesEnabled, item.PayoutsEnabled, item.DetailsSubmitted)
	if err != nil {
		return ResellerConnectAccount{}, err
	}
	return r.ConnectAccount(ctx, item.ResellerID)
}

func (r SQLResellers) ClaimConnectEvent(ctx context.Context, accountID, eventID string, now int64) (bool, error) {
	result, err := DatabaseConn(ctx, r.DB).ExecContext(ctx, `INSERT INTO reseller_connect_events (account_id,event_id,received_at) VALUES ($1,$2,$3) ON CONFLICT(account_id,event_id) DO NOTHING`, accountID, eventID, now)
	if err != nil {
		return false, err
	}
	n, err := result.RowsAffected()
	return n == 1, err
}

func (r SQLResellers) ResellerIDForTenant(ctx context.Context, tenantID int64) (string, error) {
	var id string
	err := DatabaseConn(ctx, r.DB).QueryRowContext(ctx, `SELECT COALESCE(reseller_id,'operator') FROM tenants WHERE id=$1`, tenantID).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return "", err
	}
	if strings.TrimSpace(id) == "" {
		return OperatorResellerID, err
	}
	return id, err
}

func (r SQLResellers) ConnectLedger(ctx context.Context, resellerID string) ([]ResellerConnectLedgerRow, error) {
	rows, err := DatabaseConn(ctx, r.DB).QueryContext(ctx, `SELECT t.id,t.client_name,COALESCE(b.provider,'manual'),COALESCE(b.status,''),COALESCE(b.subscription_id,''),COALESCE(b.renewal_at,0)
		FROM tenants t LEFT JOIN tenant_billing b ON b.tenant_id=t.id
		WHERE t.reseller_id=$1 AND t.status<>'deleted' ORDER BY t.id`, resellerID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]ResellerConnectLedgerRow, 0)
	for rows.Next() {
		var item ResellerConnectLedgerRow
		if err := rows.Scan(&item.TenantID, &item.CustomerName, &item.Provider, &item.Status, &item.SubscriptionID, &item.RenewalAt); err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, rows.Err()
}
