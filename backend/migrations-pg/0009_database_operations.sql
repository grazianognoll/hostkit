ALTER TABLE managed_databases ADD COLUMN last_job_id BIGINT NOT NULL DEFAULT 0;
ALTER TABLE managed_databases ADD COLUMN last_error TEXT NOT NULL DEFAULT '';
ALTER TABLE managed_database_users ADD COLUMN last_job_id BIGINT NOT NULL DEFAULT 0;
ALTER TABLE managed_database_users ADD COLUMN last_error TEXT NOT NULL DEFAULT '';
ALTER TABLE managed_database_grants ADD COLUMN status TEXT NOT NULL DEFAULT 'active';
ALTER TABLE managed_database_grants ADD COLUMN last_job_id BIGINT NOT NULL DEFAULT 0;
ALTER TABLE managed_database_grants ADD COLUMN last_error TEXT NOT NULL DEFAULT '';
