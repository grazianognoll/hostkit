-- Persist staged bundle checksums for cross-node tenant migration.
ALTER TABLE tenant_migrations ADD COLUMN IF NOT EXISTS bundle_sha256 TEXT NOT NULL DEFAULT '';
ALTER TABLE tenant_migrations ADD COLUMN IF NOT EXISTS bundle_bytes BIGINT NOT NULL DEFAULT 0;
