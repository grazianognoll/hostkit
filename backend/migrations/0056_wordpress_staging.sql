CREATE TABLE wordpress_staging (
    live_site_id INTEGER PRIMARY KEY REFERENCES wordpress_installs(site_id) ON DELETE CASCADE,
    staging_site_id INTEGER NOT NULL UNIQUE REFERENCES wordpress_installs(site_id) ON DELETE CASCADE,
    tenant_id INTEGER NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
    domain_id INTEGER NOT NULL,
    proof_domain_id INTEGER NOT NULL,
    job_id INTEGER NOT NULL REFERENCES jobs(id),
    operation TEXT NOT NULL CHECK (operation IN ('create', 'push', 'delete')),
    phase INTEGER NOT NULL DEFAULT 0,
    ready BOOLEAN NOT NULL DEFAULT FALSE,
    auth_hash TEXT NOT NULL DEFAULT '',
    encrypted_result TEXT NOT NULL DEFAULT '',
    CHECK (live_site_id <> staging_site_id)
);
