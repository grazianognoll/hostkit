CREATE TABLE tenant_backup_credentials (
    tenant_id BIGINT PRIMARY KEY REFERENCES tenants(id) ON DELETE CASCADE,
    password_envelope TEXT NOT NULL
);

CREATE INDEX jobs_tenant_backup_history ON jobs (tenant_id, type, id DESC)
WHERE type IN ('backup_run', 'backup_restore');
