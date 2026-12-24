-- Persist staged bundle checksums for cross-node tenant migration.
ALTER TABLE tenant_migrations ADD COLUMN bundle_sha256 TEXT NOT NULL DEFAULT '';
ALTER TABLE tenant_migrations ADD COLUMN bundle_bytes INTEGER NOT NULL DEFAULT 0;
