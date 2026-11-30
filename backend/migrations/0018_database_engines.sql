ALTER TABLE managed_databases ADD COLUMN engine TEXT NOT NULL DEFAULT 'mysql' CHECK (engine IN ('mysql', 'postgres'));
CREATE UNIQUE INDEX managed_databases_scope ON managed_databases(id, tenant_id, engine);

ALTER TABLE managed_database_users ADD COLUMN engine TEXT NOT NULL DEFAULT 'mysql' CHECK (engine IN ('mysql', 'postgres'));
CREATE UNIQUE INDEX managed_database_users_scope ON managed_database_users(id, tenant_id, engine);

-- Check existing rows even if the connection has foreign keys disabled.
CREATE TEMP TABLE managed_grant_scope_check (invalid INTEGER CHECK (invalid = 0));
INSERT INTO managed_grant_scope_check
SELECT 1 FROM managed_database_grants g
LEFT JOIN managed_databases d ON d.id = g.database_id
LEFT JOIN managed_database_users u ON u.id = g.user_id
WHERE d.id IS NULL OR u.id IS NULL OR d.tenant_id <> u.tenant_id;
DROP TABLE managed_grant_scope_check;

CREATE TABLE managed_database_grants_scoped (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    database_id INTEGER NOT NULL,
    user_id INTEGER NOT NULL,
    tenant_id INTEGER NOT NULL,
    engine TEXT NOT NULL,
    privilege TEXT NOT NULL DEFAULT 'ALL',
    created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    FOREIGN KEY (database_id, tenant_id, engine) REFERENCES managed_databases(id, tenant_id, engine) ON DELETE CASCADE,
    FOREIGN KEY (user_id, tenant_id, engine) REFERENCES managed_database_users(id, tenant_id, engine) ON DELETE CASCADE,
    UNIQUE(database_id, user_id)
);

INSERT INTO managed_database_grants_scoped (id, database_id, user_id, tenant_id, engine, privilege, created_at)
SELECT g.id, g.database_id, g.user_id, d.tenant_id, d.engine, g.privilege, g.created_at
FROM managed_database_grants g JOIN managed_databases d ON d.id = g.database_id;

DROP TABLE managed_database_grants;
ALTER TABLE managed_database_grants_scoped RENAME TO managed_database_grants;
CREATE INDEX idx_managed_db_grants_db ON managed_database_grants(database_id);
CREATE INDEX idx_managed_db_grants_user ON managed_database_grants(user_id);
