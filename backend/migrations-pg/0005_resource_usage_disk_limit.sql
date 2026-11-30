ALTER TABLE resource_usage ADD COLUMN disk_limit_bytes BIGINT NOT NULL DEFAULT 0 CHECK (disk_limit_bytes >= 0);
