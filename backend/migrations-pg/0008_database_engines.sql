ALTER TABLE managed_databases ADD COLUMN engine TEXT NOT NULL DEFAULT 'mysql' CHECK (engine IN ('mysql', 'postgres'));
CREATE UNIQUE INDEX managed_databases_scope ON managed_databases(id, tenant_id, engine);

ALTER TABLE managed_database_users ADD COLUMN engine TEXT NOT NULL DEFAULT 'mysql' CHECK (engine IN ('mysql', 'postgres'));
CREATE UNIQUE INDEX managed_database_users_scope ON managed_database_users(id, tenant_id, engine);

ALTER TABLE managed_database_grants ADD COLUMN tenant_id BIGINT, ADD COLUMN engine TEXT;
UPDATE managed_database_grants g SET tenant_id = d.tenant_id, engine = d.engine
FROM managed_databases d WHERE d.id = g.database_id;
ALTER TABLE managed_database_grants
    ALTER COLUMN tenant_id SET NOT NULL,
    ALTER COLUMN engine SET NOT NULL,
    ADD FOREIGN KEY (database_id, tenant_id, engine) REFERENCES managed_databases(id, tenant_id, engine) ON DELETE CASCADE,
    ADD FOREIGN KEY (user_id, tenant_id, engine) REFERENCES managed_database_users(id, tenant_id, engine) ON DELETE CASCADE;
CREATE INDEX idx_managed_db_grants_user ON managed_database_grants(user_id);
