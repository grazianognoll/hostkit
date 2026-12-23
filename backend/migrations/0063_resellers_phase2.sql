CREATE TABLE reseller_branding (
    reseller_id TEXT PRIMARY KEY REFERENCES resellers(id) ON DELETE CASCADE,
    custom_domain TEXT UNIQUE,
    brand_name TEXT NOT NULL DEFAULT '',
    logo_url TEXT NOT NULL DEFAULT '',
    primary_color TEXT NOT NULL DEFAULT '',
    support_email TEXT NOT NULL DEFAULT '',
    support_url TEXT NOT NULL DEFAULT '',
    billing_mode TEXT NOT NULL DEFAULT 'offline' CHECK (billing_mode IN ('offline', 'stripe', 'payment_gateway')),
    wholesale_currency TEXT NOT NULL DEFAULT 'USD',
    wholesale_monthly_cents BIGINT NOT NULL DEFAULT 0,
    billing_external_customer_id TEXT NOT NULL DEFAULT '',
    updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
);

INSERT INTO reseller_branding (reseller_id, brand_name)
SELECT id, display_name FROM resellers;

CREATE TABLE reseller_usage_snapshots (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    reseller_id TEXT NOT NULL REFERENCES resellers(id) ON DELETE RESTRICT,
    period_start DATETIME NOT NULL,
    period_end DATETIME NOT NULL,
    payload_json TEXT NOT NULL,
    created_by INTEGER,
    created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
);
CREATE INDEX reseller_usage_snapshots_reseller ON reseller_usage_snapshots(reseller_id, id);

ALTER TABLE api_keys ADD COLUMN reseller_id TEXT REFERENCES resellers(id) ON DELETE CASCADE;
CREATE INDEX idx_api_keys_reseller ON api_keys(reseller_id, id);
