CREATE TABLE cpanel_imports (
    id TEXT PRIMARY KEY,
    actor_id INTEGER REFERENCES users(id) ON DELETE SET NULL,
    user_id INTEGER REFERENCES users(id) ON DELETE SET NULL,
    tenant_id INTEGER REFERENCES tenants(id) ON DELETE SET NULL,
    job_id INTEGER REFERENCES jobs(id) ON DELETE SET NULL,
    plan TEXT NOT NULL,
    checkpoint INTEGER NOT NULL DEFAULT 0,
    websites TEXT NOT NULL DEFAULT '{}',
    status TEXT NOT NULL CHECK (status IN ('planned','queued','canceled')),
    created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
);
