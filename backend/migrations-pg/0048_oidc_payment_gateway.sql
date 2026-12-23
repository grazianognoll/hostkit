CREATE TABLE oidc_identities (
    issuer TEXT NOT NULL,
    subject TEXT NOT NULL,
    user_id BIGINT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    email TEXT NOT NULL DEFAULT '',
    created_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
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

ALTER TABLE tenant_billing DROP CONSTRAINT IF EXISTS tenant_billing_provider_check;
ALTER TABLE tenant_billing ADD CONSTRAINT tenant_billing_provider_check CHECK (provider IN ('manual','stripe','payment_gateway'));

CREATE TABLE payment_gateway_events (
    id TEXT PRIMARY KEY,
    received_at BIGINT NOT NULL
);
