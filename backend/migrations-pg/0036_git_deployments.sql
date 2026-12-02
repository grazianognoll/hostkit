ALTER TABLE deploy_credentials ADD COLUMN git_url TEXT NOT NULL DEFAULT '';
ALTER TABLE deploy_credentials ADD COLUMN public_key TEXT NOT NULL DEFAULT '';
ALTER TABLE site_deployments ADD COLUMN git_subdir TEXT NOT NULL DEFAULT '';
ALTER TABLE site_deployments ADD COLUMN build_override TEXT NOT NULL DEFAULT '';
ALTER TABLE site_releases ADD COLUMN trigger_kind TEXT NOT NULL DEFAULT '';

CREATE TABLE deploy_hooks (
    site_id BIGINT PRIMARY KEY REFERENCES sites(id) ON DELETE CASCADE,
    token_id TEXT NOT NULL UNIQUE,
    actor_id BIGINT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    envelope TEXT NOT NULL,
    git_url TEXT NOT NULL,
    branch TEXT NOT NULL,
    provider TEXT NOT NULL CHECK (provider IN ('github','gitlab'))
);

CREATE TABLE deploy_hook_deliveries (
    site_id BIGINT NOT NULL REFERENCES deploy_hooks(site_id) ON DELETE CASCADE,
    digest TEXT NOT NULL,
    expires_at BIGINT NOT NULL,
    PRIMARY KEY (site_id, digest)
);
CREATE INDEX deploy_hook_deliveries_expiry ON deploy_hook_deliveries(site_id, expires_at);
