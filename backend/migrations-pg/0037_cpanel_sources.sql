CREATE TABLE cpanel_sources (
    id TEXT PRIMARY KEY,
    kind TEXT NOT NULL CHECK (kind IN ('whm','cpanel')),
    host TEXT NOT NULL,
    port INTEGER NOT NULL CHECK ((kind='whm' AND port=2087) OR (kind='cpanel' AND port=2083)),
    username TEXT NOT NULL,
    allow_private BOOLEAN NOT NULL DEFAULT FALSE,
    secret TEXT NOT NULL
);

CREATE TABLE cpanel_pulls (
    job_id BIGINT PRIMARY KEY REFERENCES jobs(id) ON DELETE CASCADE,
    source_id TEXT NOT NULL REFERENCES cpanel_sources(id),
    account TEXT NOT NULL,
    files_later BOOLEAN NOT NULL,
    phase TEXT NOT NULL DEFAULT 'queued',
    remote_session TEXT NOT NULL DEFAULT '',
    import_id TEXT REFERENCES cpanel_imports(id)
);
CREATE INDEX cpanel_pulls_source_jobs ON cpanel_pulls (source_id, job_id);

CREATE TABLE cpanel_dns_cutovers (
    import_id TEXT NOT NULL REFERENCES cpanel_imports(id) ON DELETE CASCADE,
    zone TEXT NOT NULL,
    status TEXT NOT NULL CHECK (status IN ('pending','published','rolled_back')),
    snapshot TEXT NOT NULL,
    PRIMARY KEY(import_id, zone)
);
