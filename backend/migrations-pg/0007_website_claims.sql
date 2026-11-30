ALTER TABLE domains DROP CONSTRAINT domains_hostname_key;
ALTER TABLE domains ADD COLUMN verification_token TEXT NOT NULL DEFAULT '';
ALTER TABLE domains ADD COLUMN verification_status TEXT NOT NULL DEFAULT 'pending';
ALTER TABLE domains ADD COLUMN checked_at BIGINT NOT NULL DEFAULT 0;
ALTER TABLE domains ADD COLUMN routing TEXT NOT NULL DEFAULT '{}';
UPDATE domains SET hostname=lower(hostname), dns_status='unchecked',
    verification_status=CASE WHEN verified THEN 'verified' ELSE 'pending' END;
CREATE UNIQUE INDEX domains_verified_hostname ON domains(lower(hostname)) WHERE verified;
CREATE UNIQUE INDEX domains_site_hostname ON domains(site_id,lower(hostname));
CREATE INDEX domains_pending_check ON domains(verification_status,checked_at,id);
ALTER TABLE sites ADD COLUMN deployment_status TEXT NOT NULL DEFAULT 'draft';
UPDATE sites SET deployment_status='legacy';
ALTER TABLE domains ADD COLUMN claim_expires_at BIGINT NOT NULL DEFAULT 0;
ALTER TABLE domains ADD COLUMN routing_revision BIGINT NOT NULL DEFAULT 0;
ALTER TABLE sites ADD COLUMN routing_retry_at BIGINT NOT NULL DEFAULT 0;
ALTER TABLE domains ADD COLUMN routing_applied BIGINT NOT NULL DEFAULT 0;

-- Refresh existing verified routes for per-domain HTTP settings.
UPDATE domains SET routing_revision=1 WHERE verified AND active;
CREATE INDEX jobs_tenant_work ON jobs(tenant_id,id) WHERE status IN ('pending','running');
