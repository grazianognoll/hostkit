ALTER TABLE plans ADD COLUMN stripe_price_id TEXT NOT NULL DEFAULT '';
ALTER TABLE plans ADD COLUMN stripe_sync_key TEXT;

CREATE UNIQUE INDEX plans_stripe_price_id ON plans(stripe_price_id) WHERE stripe_price_id <> '';

CREATE TABLE tenant_billing (
    tenant_id BIGINT PRIMARY KEY REFERENCES tenants(id) ON DELETE CASCADE,
    provider TEXT NOT NULL DEFAULT 'manual' CHECK (provider IN ('manual','stripe')),
    customer_id TEXT UNIQUE,
    subscription_id TEXT NOT NULL DEFAULT '',
    status TEXT NOT NULL DEFAULT '',
    renewal_at BIGINT NOT NULL DEFAULT 0,
    grace_until BIGINT NOT NULL DEFAULT 0,
    checkout_key TEXT NOT NULL DEFAULT '',
    checkout_plan BIGINT NOT NULL DEFAULT 0,
    checkout_until BIGINT NOT NULL DEFAULT 0,
    pending_job BIGINT NOT NULL DEFAULT 0,
    pending_status TEXT NOT NULL DEFAULT '',
    suspension_job BIGINT NOT NULL DEFAULT 0
);

CREATE TABLE stripe_events (
    id TEXT PRIMARY KEY,
    received_at BIGINT NOT NULL
);
