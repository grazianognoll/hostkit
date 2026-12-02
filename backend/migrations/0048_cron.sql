ALTER TABLE plans ADD COLUMN max_cron_jobs BIGINT NOT NULL DEFAULT 10 CHECK (max_cron_jobs BETWEEN 0 AND 1000);
ALTER TABLE tenant_plans ADD COLUMN max_cron_jobs BIGINT CHECK (max_cron_jobs BETWEEN 0 AND 1000);

CREATE UNIQUE INDEX idx_sites_tenant_id_id ON sites(tenant_id,id);
CREATE TABLE cron_jobs (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    tenant_id BIGINT NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
    site_id BIGINT,
    schedule TEXT NOT NULL,
    command TEXT NOT NULL,
    timezone TEXT NOT NULL,
    timeout_seconds INTEGER NOT NULL CHECK (timeout_seconds BETWEEN 1 AND 3600),
    enabled BOOLEAN NOT NULL,
    next_at BIGINT NOT NULL,
    requested_at BIGINT NOT NULL DEFAULT 0,
    request_deadline BIGINT NOT NULL DEFAULT 0,
    lease_until BIGINT NOT NULL DEFAULT 0,
    last_run_at BIGINT,
    last_status TEXT NOT NULL DEFAULT '',
    last_exit_code INTEGER,
    last_output TEXT NOT NULL DEFAULT '',
    created_at BIGINT NOT NULL,
    updated_at BIGINT NOT NULL,
    FOREIGN KEY (tenant_id,site_id) REFERENCES sites(tenant_id,id) ON DELETE CASCADE
);
CREATE INDEX idx_cron_tenant ON cron_jobs(tenant_id,id);
CREATE INDEX idx_cron_due ON cron_jobs(next_at) WHERE enabled;
CREATE UNIQUE INDEX idx_cron_active_tenant ON cron_jobs(tenant_id) WHERE lease_until > 0;
CREATE INDEX idx_cron_pending ON cron_jobs(requested_at) WHERE requested_at > 0;
CREATE TABLE cron_scheduler (
    id INTEGER PRIMARY KEY,
    tick BIGINT NOT NULL
);
INSERT INTO cron_scheduler (id,tick) VALUES (1,0);
