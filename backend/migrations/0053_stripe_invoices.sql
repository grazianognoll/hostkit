CREATE TABLE stripe_invoices (
    id TEXT PRIMARY KEY,
    tenant_id BIGINT NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
    customer_id TEXT NOT NULL,
    created_at BIGINT NOT NULL,
    observed_at BIGINT NOT NULL,
    payload TEXT NOT NULL
);
CREATE INDEX stripe_invoices_tenant_date ON stripe_invoices (tenant_id, created_at DESC, id DESC);
CREATE INDEX stripe_invoices_date ON stripe_invoices (created_at DESC, id DESC);
