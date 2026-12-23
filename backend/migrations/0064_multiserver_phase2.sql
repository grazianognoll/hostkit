-- Per-node service topology and tenant migration journal.
ALTER TABLE agents ADD COLUMN ingress_endpoint TEXT NOT NULL DEFAULT '';
ALTER TABLE agents ADD COLUMN backup_target_json TEXT NOT NULL DEFAULT '';

CREATE TABLE tenant_migrations (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    tenant_id INTEGER NOT NULL REFERENCES tenants(id),
    source_node_id INTEGER REFERENCES agents(id),
    target_node_id INTEGER NOT NULL REFERENCES agents(id),
    status TEXT NOT NULL DEFAULT 'planned',
    placement_generation INTEGER NOT NULL DEFAULT 1,
    reserved_cpu_millicores INTEGER NOT NULL DEFAULT 0,
    reserved_ram_mb INTEGER NOT NULL DEFAULT 0,
    reserved_disk_mb INTEGER NOT NULL DEFAULT 0,
    reserved_tenants INTEGER NOT NULL DEFAULT 1,
    current_job_id INTEGER,
    error TEXT NOT NULL DEFAULT '',
    actor_id INTEGER,
    idempotency_key TEXT UNIQUE,
    created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    completed_at DATETIME
);

CREATE INDEX tenant_migrations_tenant ON tenant_migrations(tenant_id, id);
CREATE INDEX tenant_migrations_status ON tenant_migrations(status, id);
CREATE UNIQUE INDEX tenant_migrations_active ON tenant_migrations(tenant_id)
    WHERE status NOT IN ('completed', 'rolled_back', 'failed', 'canceled');
