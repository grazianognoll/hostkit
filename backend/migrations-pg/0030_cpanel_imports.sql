CREATE TABLE cpanel_imports (
    id TEXT PRIMARY KEY,
    actor_id BIGINT REFERENCES users(id) ON DELETE SET NULL,
    user_id BIGINT REFERENCES users(id) ON DELETE SET NULL,
    tenant_id BIGINT REFERENCES tenants(id) ON DELETE SET NULL,
    job_id BIGINT REFERENCES jobs(id) ON DELETE SET NULL,
    plan TEXT NOT NULL,
    checkpoint INTEGER NOT NULL DEFAULT 0,
    websites TEXT NOT NULL DEFAULT '{}',
    status TEXT NOT NULL CHECK (status IN ('planned','queued','canceled')),
    created_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP
);
