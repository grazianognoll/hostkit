CREATE TABLE api_keys (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    tenant_id INTEGER REFERENCES tenants(id) ON DELETE CASCADE,
    user_id INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    name TEXT NOT NULL,
    key_prefix TEXT NOT NULL UNIQUE,
    secret_hash BLOB NOT NULL CHECK (length(secret_hash) = 32),
    scopes TEXT NOT NULL,
    expires_at DATETIME,
    ip_allowlist TEXT NOT NULL,
    rate_limit_per_minute INTEGER NOT NULL CHECK (rate_limit_per_minute > 0),
    created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    last_used_at DATETIME,
    last_used_ip TEXT NOT NULL DEFAULT '',
    revoked_at DATETIME,
    revoked_by INTEGER,
    created_by_ip TEXT NOT NULL DEFAULT ''
);
CREATE INDEX idx_api_keys_tenant ON api_keys(tenant_id, id);
CREATE INDEX idx_api_keys_user ON api_keys(user_id, id);

CREATE TRIGGER revoke_ineligible_api_keys
    AFTER UPDATE OF status, role, tenant_id ON users
    WHEN NEW.status <> 'active' OR NEW.role <> OLD.role OR NEW.tenant_id IS NOT OLD.tenant_id
BEGIN
    UPDATE api_keys SET revoked_at = CURRENT_TIMESTAMP
        WHERE user_id = NEW.id AND revoked_at IS NULL;
END;

-- SQLite connections may have foreign key enforcement disabled.
CREATE TRIGGER delete_creator_api_keys AFTER DELETE ON users
BEGIN
    DELETE FROM api_keys WHERE user_id = OLD.id;
END;

CREATE TRIGGER delete_tenant_api_keys AFTER DELETE ON tenants
BEGIN
    DELETE FROM api_keys WHERE tenant_id = OLD.id;
END;
