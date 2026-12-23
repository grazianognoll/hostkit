-- Extend the existing agent registry with node metadata, capacity and trust.
ALTER TABLE agents ADD COLUMN state TEXT NOT NULL DEFAULT 'enabled';
ALTER TABLE agents ADD COLUMN region TEXT NOT NULL DEFAULT 'default';
ALTER TABLE agents ADD COLUMN arch TEXT NOT NULL DEFAULT '';
ALTER TABLE agents ADD COLUMN host_mode TEXT NOT NULL DEFAULT '';
ALTER TABLE agents ADD COLUMN public_ipv4 TEXT NOT NULL DEFAULT '';
ALTER TABLE agents ADD COLUMN public_ipv6 TEXT NOT NULL DEFAULT '';
ALTER TABLE agents ADD COLUMN capabilities_json TEXT NOT NULL DEFAULT '[]';
ALTER TABLE agents ADD COLUMN capacity_cpu_millicores INTEGER NOT NULL DEFAULT 0;
ALTER TABLE agents ADD COLUMN capacity_ram_mb INTEGER NOT NULL DEFAULT 0;
ALTER TABLE agents ADD COLUMN capacity_disk_mb INTEGER NOT NULL DEFAULT 0;
ALTER TABLE agents ADD COLUMN capacity_max_tenants INTEGER NOT NULL DEFAULT 0;
ALTER TABLE agents ADD COLUMN reserved_cpu_millicores INTEGER NOT NULL DEFAULT 0;
ALTER TABLE agents ADD COLUMN reserved_ram_mb INTEGER NOT NULL DEFAULT 0;
ALTER TABLE agents ADD COLUMN reserved_disk_mb INTEGER NOT NULL DEFAULT 0;
ALTER TABLE agents ADD COLUMN reserved_tenants INTEGER NOT NULL DEFAULT 0;
ALTER TABLE agents ADD COLUMN agent_build TEXT NOT NULL DEFAULT '';
ALTER TABLE agents ADD COLUMN protocol_version TEXT NOT NULL DEFAULT '';
ALTER TABLE agents ADD COLUMN tls_san TEXT NOT NULL DEFAULT '';
ALTER TABLE agents ADD COLUMN spki_pins_json TEXT NOT NULL DEFAULT '[]';
ALTER TABLE agents ADD COLUMN signing_key_id TEXT NOT NULL DEFAULT '';
ALTER TABLE agents ADD COLUMN secondary_signing_key_id TEXT NOT NULL DEFAULT '';
ALTER TABLE agents ADD COLUMN secondary_token_enc TEXT NOT NULL DEFAULT '';

UPDATE agents SET state='enabled' WHERE status='active' OR status='';
UPDATE agents SET state='quarantined' WHERE status NOT IN ('active', '');

CREATE TABLE tenant_placements (
    tenant_id INTEGER PRIMARY KEY REFERENCES tenants(id),
    web_node_id INTEGER REFERENCES agents(id),
    db_node_id INTEGER REFERENCES agents(id),
    mail_node_id INTEGER REFERENCES agents(id),
    generation INTEGER NOT NULL DEFAULT 1,
    pinned BOOLEAN NOT NULL DEFAULT FALSE,
    state TEXT NOT NULL DEFAULT 'active',
    created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
);

CREATE INDEX tenant_placements_web_node ON tenant_placements(web_node_id);

ALTER TABLE jobs ADD COLUMN node_id INTEGER REFERENCES agents(id);
ALTER TABLE jobs ADD COLUMN placement_generation INTEGER;

CREATE INDEX jobs_node_queue ON jobs(node_id, status, id);
