CREATE TABLE api_v1_idempotency (
    tenant_id BIGINT NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
    api_key_id BIGINT NOT NULL REFERENCES api_keys(id) ON DELETE CASCADE,
    key_digest TEXT NOT NULL,
    method TEXT NOT NULL,
    path TEXT NOT NULL,
    request_digest TEXT NOT NULL,
    expires_at BIGINT NOT NULL,
    status INTEGER NOT NULL DEFAULT 0,
    response TEXT NOT NULL DEFAULT '',
    retry_after TEXT NOT NULL DEFAULT '',
    PRIMARY KEY (tenant_id, api_key_id, key_digest)
);
CREATE INDEX idx_api_v1_idempotency_expiry ON api_v1_idempotency(expires_at);
CREATE INDEX idx_api_v1_jobs_tenant ON jobs(tenant_id, id);

CREATE TRIGGER delete_api_key_idempotency AFTER DELETE ON api_keys
BEGIN
    DELETE FROM api_v1_idempotency WHERE api_key_id = OLD.id;
END;
