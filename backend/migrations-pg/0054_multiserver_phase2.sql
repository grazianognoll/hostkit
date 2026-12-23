-- Per-node service topology and tenant migration journal.
ALTER TABLE agents ADD COLUMN IF NOT EXISTS ingress_endpoint TEXT NOT NULL DEFAULT '';
ALTER TABLE agents ADD COLUMN IF NOT EXISTS backup_target_json TEXT NOT NULL DEFAULT '';

CREATE TABLE IF NOT EXISTS tenant_migrations (
    id BIGSERIAL PRIMARY KEY,
    tenant_id BIGINT NOT NULL REFERENCES tenants(id),
    source_node_id BIGINT REFERENCES agents(id),
    target_node_id BIGINT NOT NULL REFERENCES agents(id),
    status TEXT NOT NULL DEFAULT 'planned',
    placement_generation INTEGER NOT NULL DEFAULT 1,
    reserved_cpu_millicores BIGINT NOT NULL DEFAULT 0,
    reserved_ram_mb BIGINT NOT NULL DEFAULT 0,
    reserved_disk_mb BIGINT NOT NULL DEFAULT 0,
    reserved_tenants BIGINT NOT NULL DEFAULT 1,
    current_job_id BIGINT,
    error TEXT NOT NULL DEFAULT '',
    actor_id BIGINT,
    idempotency_key TEXT UNIQUE,
    created_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
    completed_at TIMESTAMPTZ
);

CREATE INDEX IF NOT EXISTS tenant_migrations_tenant ON tenant_migrations(tenant_id, id);
CREATE INDEX IF NOT EXISTS tenant_migrations_status ON tenant_migrations(status, id);
CREATE UNIQUE INDEX IF NOT EXISTS tenant_migrations_active ON tenant_migrations(tenant_id)
    WHERE status NOT IN ('completed', 'rolled_back', 'failed', 'canceled');
