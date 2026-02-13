CREATE UNIQUE INDEX IF NOT EXISTS idx_ssh_keys_tenant_fingerprint ON ssh_keys(tenant_id, fingerprint);
