ALTER TABLE wordpress_installs ADD COLUMN update_job_id INTEGER REFERENCES jobs(id);
ALTER TABLE wordpress_installs ADD COLUMN update_phase INTEGER NOT NULL DEFAULT 0;
ALTER TABLE wordpress_installs ADD COLUMN update_status TEXT NOT NULL DEFAULT ''
    CHECK (update_status IN ('', 'queued', 'running', 'succeeded', 'failed', 'rolled_back', 'rollback_failed'));
ALTER TABLE wordpress_installs ADD COLUMN update_reason TEXT NOT NULL DEFAULT '';
