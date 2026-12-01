ALTER TABLE tenant_drift ADD COLUMN recreate_status TEXT NOT NULL DEFAULT '';
ALTER TABLE tenant_drift ADD COLUMN resolution_reason TEXT NOT NULL DEFAULT '';
ALTER TABLE tenant_drift ADD COLUMN credentials_reset_required BOOLEAN NOT NULL DEFAULT FALSE;
CREATE TABLE drift_recreation_attempts (
    job_id BIGINT PRIMARY KEY REFERENCES jobs(id) ON DELETE CASCADE,
    tenant_id BIGINT NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
    attempted_at BIGINT NOT NULL
);
CREATE INDEX drift_recreation_attempts_tenant_idx ON drift_recreation_attempts(tenant_id, attempted_at);
