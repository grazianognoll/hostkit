CREATE TABLE api_keys (
    id BIGSERIAL PRIMARY KEY,
    tenant_id BIGINT REFERENCES tenants(id) ON DELETE CASCADE,
    user_id BIGINT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    name TEXT NOT NULL,
    key_prefix TEXT NOT NULL UNIQUE,
    secret_hash BYTEA NOT NULL CHECK (length(secret_hash) = 32),
    scopes TEXT NOT NULL,
    expires_at TIMESTAMPTZ,
    ip_allowlist TEXT NOT NULL,
    rate_limit_per_minute INTEGER NOT NULL CHECK (rate_limit_per_minute > 0),
    created_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
    last_used_at TIMESTAMPTZ,
    last_used_ip TEXT NOT NULL DEFAULT '',
    revoked_at TIMESTAMPTZ,
    revoked_by BIGINT,
    created_by_ip TEXT NOT NULL DEFAULT ''
);
CREATE INDEX idx_api_keys_tenant ON api_keys(tenant_id, id);
CREATE INDEX idx_api_keys_user ON api_keys(user_id, id);

CREATE FUNCTION revoke_ineligible_api_keys() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    UPDATE api_keys SET revoked_at = CURRENT_TIMESTAMP
        WHERE user_id = NEW.id AND revoked_at IS NULL;
    RETURN NEW;
END;
$$;

CREATE TRIGGER revoke_ineligible_api_keys
    AFTER UPDATE OF status, role, tenant_id ON users
    FOR EACH ROW WHEN (NEW.status <> 'active' OR NEW.role <> OLD.role OR NEW.tenant_id IS DISTINCT FROM OLD.tenant_id)
    EXECUTE FUNCTION revoke_ineligible_api_keys();
