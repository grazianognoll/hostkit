CREATE TABLE tenant_drift (
    id BIGSERIAL PRIMARY KEY,
    tenant_id BIGINT NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
    kind TEXT NOT NULL,
    resource TEXT NOT NULL,
    expected TEXT NOT NULL,
    actual TEXT NOT NULL,
    detected_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
    resolved_at TIMESTAMPTZ
);
CREATE UNIQUE INDEX tenant_drift_open ON tenant_drift(tenant_id,kind,resource) WHERE resolved_at IS NULL;
CREATE INDEX tenant_drift_history ON tenant_drift(tenant_id,id);
