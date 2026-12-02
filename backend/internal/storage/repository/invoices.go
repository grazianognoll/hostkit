package repository

import (
	"context"
	"encoding/json"
)

type StripeInvoice struct {
	ID          string `json:"id"`
	TenantID    int64  `json:"tenant_id"`
	Number      string `json:"number"`
	Created     int64  `json:"created"`
	PeriodStart int64  `json:"period_start"`
	PeriodEnd   int64  `json:"period_end"`
	Status      string `json:"status"`
	Subtotal    int64  `json:"subtotal"`
	Tax         int64  `json:"tax"`
	Discount    int64  `json:"discount"`
	Total       int64  `json:"total"`
	Currency    string `json:"currency"`
	HostedURL   string `json:"hosted_invoice_url"`
	PDF         string `json:"invoice_pdf"`
}

func (r SQLBilling) SaveStripeInvoice(ctx context.Context, customer string, observed int64, invoice StripeInvoice) error {
	payload, err := json.Marshal(invoice)
	if err != nil {
		return err
	}
	_, err = DatabaseConn(ctx, r.DB).ExecContext(ctx, `INSERT INTO stripe_invoices (id,tenant_id,customer_id,created_at,observed_at,payload)
		SELECT $1,tenant_id,customer_id,$4,$5,$6 FROM tenant_billing WHERE tenant_id=$2 AND customer_id=$3
		ON CONFLICT (id) DO UPDATE SET observed_at=excluded.observed_at,payload=excluded.payload
		WHERE stripe_invoices.tenant_id=excluded.tenant_id AND stripe_invoices.customer_id=excluded.customer_id
		AND stripe_invoices.observed_at <= excluded.observed_at`, invoice.ID, invoice.TenantID, customer, invoice.Created, observed, string(payload))
	return err
}

func (r SQLBilling) StripeInvoices(ctx context.Context, tenant int64, offset, limit int) ([]StripeInvoice, error) {
	rows, err := DatabaseConn(ctx, r.DB).QueryContext(ctx, `SELECT i.payload FROM stripe_invoices i
		JOIN tenant_billing b ON b.tenant_id=i.tenant_id AND b.customer_id=i.customer_id
		WHERE ($1=0 OR i.tenant_id=$1) ORDER BY i.created_at DESC,i.id DESC LIMIT $2 OFFSET $3`, tenant, limit, offset)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := make([]StripeInvoice, 0)
	for rows.Next() {
		var data []byte
		var item StripeInvoice
		if err := rows.Scan(&data); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(data, &item); err != nil {
			return nil, err
		}
		items = append(items, item)
	}
	return items, rows.Err()
}
