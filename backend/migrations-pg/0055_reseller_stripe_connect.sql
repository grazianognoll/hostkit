ALTER TABLE reseller_branding ADD COLUMN application_fee_bps INTEGER NOT NULL DEFAULT 0;

CREATE TABLE reseller_connect_accounts (
    reseller_id TEXT PRIMARY KEY REFERENCES resellers(id) ON DELETE CASCADE,
    stripe_account_id TEXT NOT NULL UNIQUE,
    onboarding_status TEXT NOT NULL DEFAULT 'pending' CHECK (onboarding_status IN ('pending', 'complete', 'restricted')),
    charges_enabled BOOLEAN NOT NULL DEFAULT FALSE,
    payouts_enabled BOOLEAN NOT NULL DEFAULT FALSE,
    details_submitted BOOLEAN NOT NULL DEFAULT FALSE,
    created_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP
);

CREATE TABLE reseller_connect_events (
    account_id TEXT NOT NULL,
    event_id TEXT NOT NULL,
    received_at BIGINT NOT NULL,
    PRIMARY KEY (account_id, event_id)
);

ALTER TABLE tenant_billing ADD COLUMN stripe_account_id TEXT NOT NULL DEFAULT '';
CREATE INDEX tenant_billing_stripe_account ON tenant_billing(stripe_account_id, customer_id);
