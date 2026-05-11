CREATE TABLE IF NOT EXISTS managed_databases (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    tenant_id INTEGER NOT NULL,
    db_name TEXT NOT NULL UNIQUE,
    size_limit_mb INTEGER NOT NULL DEFAULT 256,
    status TEXT NOT NULL DEFAULT 'active',
    created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    FOREIGN KEY (tenant_id) REFERENCES tenants(id) ON DELETE CASCADE
);

CREATE TABLE IF NOT EXISTS managed_database_users (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    tenant_id INTEGER NOT NULL,
    username TEXT NOT NULL UNIQUE,
    status TEXT NOT NULL DEFAULT 'active',
    created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    FOREIGN KEY (tenant_id) REFERENCES tenants(id) ON DELETE CASCADE
);

CREATE TABLE IF NOT EXISTS managed_database_grants (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    database_id INTEGER NOT NULL,
    user_id INTEGER NOT NULL,
    privilege TEXT NOT NULL DEFAULT 'ALL',
    created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    FOREIGN KEY (database_id) REFERENCES managed_databases(id) ON DELETE CASCADE,
    FOREIGN KEY (user_id) REFERENCES managed_database_users(id) ON DELETE CASCADE,
    UNIQUE(database_id, user_id)
);

CREATE INDEX IF NOT EXISTS idx_managed_databases_tenant ON managed_databases(tenant_id);
CREATE INDEX IF NOT EXISTS idx_managed_db_users_tenant ON managed_database_users(tenant_id);
CREATE INDEX IF NOT EXISTS idx_managed_db_grants_db ON managed_database_grants(database_id);
