CREATE TABLE wordpress_staging (
    live_site_id BIGINT PRIMARY KEY REFERENCES wordpress_installs(site_id) ON DELETE CASCADE,
    staging_site_id BIGINT NOT NULL UNIQUE REFERENCES wordpress_installs(site_id) ON DELETE CASCADE,
    tenant_id BIGINT NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
    domain_id BIGINT NOT NULL,
    proof_domain_id BIGINT NOT NULL,
    job_id BIGINT NOT NULL REFERENCES jobs(id),
    operation TEXT NOT NULL CHECK (operation IN ('create', 'push', 'delete')),
    phase INTEGER NOT NULL DEFAULT 0,
    ready BOOLEAN NOT NULL DEFAULT FALSE,
    auth_hash TEXT NOT NULL DEFAULT '',
    encrypted_result TEXT NOT NULL DEFAULT '',
    CHECK (live_site_id <> staging_site_id)
);
