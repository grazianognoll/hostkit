CREATE TABLE wordpress_installs (
    site_id INTEGER PRIMARY KEY REFERENCES sites(id) ON DELETE CASCADE,
    tenant_id INTEGER NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
    job_id INTEGER NOT NULL REFERENCES jobs(id),
    database_id INTEGER NOT NULL,
    database_user_id INTEGER NOT NULL,
    grant_id INTEGER NOT NULL,
    version TEXT NOT NULL,
    admin_user TEXT NOT NULL,
    hostname TEXT NOT NULL,
    status TEXT NOT NULL CHECK (status IN ('installing', 'installed')),
    phase INTEGER NOT NULL DEFAULT 0,
    encrypted_result TEXT NOT NULL DEFAULT '',
    created_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP
);
