CREATE TABLE site_releases (
    site_id BIGINT NOT NULL REFERENCES sites(id) ON DELETE CASCADE,
    number BIGINT NOT NULL,
    source TEXT NOT NULL CHECK (source IN ('manual','tarball','git')),
    git_url TEXT,
    git_ref TEXT,
    git_commit TEXT,
    artifact_sha256 TEXT NOT NULL DEFAULT '',
    status TEXT NOT NULL CHECK (status IN ('building','ready','active','failed','superseded','rolled_back')),
    created_at BIGINT NOT NULL,
    activated_at BIGINT,
    size_bytes BIGINT NOT NULL DEFAULT 0,
    triggered_by BIGINT,
    pruned BOOLEAN NOT NULL DEFAULT FALSE,
    PRIMARY KEY (site_id, number)
);
CREATE UNIQUE INDEX site_release_active ON site_releases(site_id) WHERE status='active';

CREATE TABLE site_deployments (
    job_id BIGINT PRIMARY KEY REFERENCES jobs(id) ON DELETE CASCADE,
    site_id BIGINT NOT NULL,
    release_number BIGINT NOT NULL,
    operation TEXT NOT NULL CHECK (operation IN ('deploy','rollback')),
    artifact_format TEXT NOT NULL DEFAULT '',
    artifact_ref TEXT NOT NULL DEFAULT '',
    phases_json TEXT NOT NULL DEFAULT '[]',
    created_at BIGINT NOT NULL,
    FOREIGN KEY (site_id,release_number) REFERENCES site_releases(site_id,number) ON DELETE CASCADE
);
CREATE INDEX site_deployments_history ON site_deployments(site_id, job_id DESC);

CREATE TABLE site_deployment_settings (
    site_id BIGINT PRIMARY KEY REFERENCES sites(id) ON DELETE CASCADE,
    retain_releases INTEGER NOT NULL CHECK (retain_releases BETWEEN 1 AND 20),
    build_preset TEXT NOT NULL CHECK (build_preset IN ('none','npm','composer')),
    working_dir TEXT NOT NULL,
    output_dir TEXT NOT NULL
);

CREATE TABLE site_deployment_plan_settings (
    plan_id BIGINT PRIMARY KEY REFERENCES plans(id) ON DELETE CASCADE,
    retain_releases INTEGER NOT NULL CHECK (retain_releases BETWEEN 1 AND 20)
);

-- Reserved for a site-owned encrypted credential envelope and key rotation.
CREATE TABLE deploy_credentials (
    site_id BIGINT PRIMARY KEY REFERENCES sites(id) ON DELETE CASCADE,
    kind TEXT NOT NULL,
    envelope TEXT NOT NULL
);
