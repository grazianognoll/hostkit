CREATE TABLE oidc_identities (
    issuer TEXT NOT NULL,
    subject TEXT NOT NULL,
    user_id INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    email TEXT NOT NULL DEFAULT '',
    created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    PRIMARY KEY (issuer, subject)
);
CREATE INDEX oidc_identities_user ON oidc_identities(user_id);

CREATE TABLE oidc_login_states (
    state TEXT PRIMARY KEY,
    nonce TEXT NOT NULL,
    code_verifier TEXT NOT NULL,
    next_path TEXT NOT NULL DEFAULT '',
    expires_at BIGINT NOT NULL
);

CREATE TABLE tenant_billing_new (
    tenant_id BIGINT PRIMARY KEY REFERENCES tenants(id) ON DELETE CASCADE,
    provider TEXT NOT NULL DEFAULT 'manual' CHECK (provider IN ('manual','stripe','payment_gateway')),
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
INSERT INTO tenant_billing_new SELECT tenant_id,provider,customer_id,subscription_id,status,renewal_at,grace_until,checkout_key,checkout_plan,checkout_until,pending_job,pending_status,suspension_job FROM tenant_billing;
DROP TABLE tenant_billing;
ALTER TABLE tenant_billing_new RENAME TO tenant_billing;

CREATE TABLE payment_gateway_events (
    id TEXT PRIMARY KEY,
    received_at BIGINT NOT NULL
);
