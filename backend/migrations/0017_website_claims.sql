-- Rebuild domains to replace the old unconditional hostname constraint.
CREATE TEMP TABLE website_domain_sequence AS SELECT seq FROM sqlite_sequence WHERE name='domains';
CREATE TEMP TABLE website_forward_links AS
    SELECT id, domain_id FROM email_forward_rules WHERE domain_id IS NOT NULL;
CREATE TABLE website_domains (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    site_id INTEGER NOT NULL REFERENCES sites(id) ON DELETE CASCADE,
    hostname TEXT NOT NULL,
    dns_status TEXT NOT NULL DEFAULT 'unchecked',
    active INTEGER NOT NULL DEFAULT 1,
    created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    verified BOOLEAN NOT NULL DEFAULT FALSE,
    verification_token TEXT NOT NULL DEFAULT '',
    verification_status TEXT NOT NULL DEFAULT 'pending',
    checked_at BIGINT NOT NULL DEFAULT 0,
    routing TEXT NOT NULL DEFAULT '{}'
);
INSERT INTO website_domains (id,site_id,hostname,dns_status,active,created_at,updated_at,verified,verification_status)
SELECT id,site_id,lower(hostname),'unchecked',active,created_at,updated_at,verified,
       CASE WHEN verified THEN 'verified' ELSE 'pending' END FROM domains;
DROP TABLE domains;
ALTER TABLE website_domains RENAME TO domains;
INSERT INTO sqlite_sequence(name,seq) SELECT 'domains',seq FROM website_domain_sequence
WHERE NOT EXISTS (SELECT 1 FROM sqlite_sequence WHERE name='domains');
UPDATE sqlite_sequence SET seq=MAX(seq,COALESCE((SELECT seq FROM website_domain_sequence),0)) WHERE name='domains';
DROP TABLE website_domain_sequence;
UPDATE email_forward_rules SET domain_id = (SELECT domain_id FROM website_forward_links WHERE id=email_forward_rules.id)
WHERE id IN (SELECT id FROM website_forward_links);
DROP TABLE website_forward_links;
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
