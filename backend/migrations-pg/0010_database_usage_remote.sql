ALTER TABLE managed_databases ADD COLUMN usage_bytes BIGINT NOT NULL DEFAULT 0 CHECK (usage_bytes >= 0);
ALTER TABLE managed_database_users ADD COLUMN remote_cidrs TEXT NOT NULL DEFAULT '';
