ALTER TABLE jobs ADD COLUMN lease_until TIMESTAMPTZ;
ALTER TABLE jobs ADD COLUMN worker_id TEXT;
ALTER TABLE jobs ADD COLUMN idempotency_key TEXT;
CREATE UNIQUE INDEX job_idempotency_key ON jobs(idempotency_key);
CREATE INDEX jobs_tenant_queue ON jobs(tenant_id, status, id);
CREATE INDEX jobs_queue_lease ON jobs(status, lease_until);
