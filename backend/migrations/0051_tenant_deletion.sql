CREATE TABLE tenant_deletions (
    tenant_id BIGINT PRIMARY KEY REFERENCES tenants(id),
    job_id BIGINT NOT NULL UNIQUE REFERENCES jobs(id),
    original_name TEXT NOT NULL,
    backups TEXT NOT NULL CHECK (backups IN ('keep','purge')),
    completed TEXT NOT NULL DEFAULT '[]',
    failed_step TEXT NOT NULL DEFAULT '',
    reserved_until BIGINT NOT NULL DEFAULT 0,
    backups_expire_at BIGINT NOT NULL DEFAULT 0,
    backups_purged_at BIGINT NOT NULL DEFAULT 0
);
CREATE INDEX tenant_backup_expiry_due ON tenant_deletions(backups_expire_at)
WHERE backups_expire_at>0 AND backups_purged_at=0;

CREATE TRIGGER tenant_deletion_blocks_new_jobs BEFORE INSERT ON jobs
WHEN NEW.type<>'tenant_backup_expiry' AND EXISTS (SELECT 1 FROM tenant_deletions WHERE tenant_id=NEW.tenant_id)
BEGIN
    SELECT RAISE(ABORT, 'tenant deletion in progress or complete');
END;

CREATE TRIGGER tenant_deletion_preserves_assignment BEFORE UPDATE OF agent_id ON tenants
WHEN OLD.agent_id IS NOT NEW.agent_id AND EXISTS (SELECT 1 FROM tenant_deletions WHERE tenant_id=OLD.id)
BEGIN
    SELECT RAISE(ABORT, 'tenant deletion requires its assigned agent');
END;

CREATE TRIGGER tenant_deletion_release_name BEFORE INSERT ON tenants
BEGIN
    UPDATE tenants SET client_name='[deleted tenant ' || id || ']'
    WHERE client_name=NEW.client_name AND status='deleted' AND id IN
        (SELECT tenant_id FROM tenant_deletions WHERE reserved_until>0 AND reserved_until<=unixepoch());
END;

CREATE TRIGGER tenant_deletion_blocks_manual_retry BEFORE UPDATE OF status ON jobs
WHEN OLD.status='dead' AND NEW.status='pending' AND NEW.type<>'tenant_deletion'
     AND EXISTS (SELECT 1 FROM tenant_deletions WHERE tenant_id=NEW.tenant_id)
BEGIN
    SELECT RAISE(ABORT, 'tenant deletion in progress or complete');
END;

DROP TRIGGER billing_tenant_status;
CREATE TRIGGER billing_tenant_status AFTER UPDATE OF status ON tenants
WHEN OLD.status <> NEW.status AND (
    NEW.status IN ('suspended','deleted') OR (OLD.status='suspended' AND NEW.status NOT IN ('deleting','deletion_failed','deleted'))
)
BEGIN
    INSERT INTO billing_outbox(event_id,event_type,tenant_id,occurred_at)
    VALUES (
        CASE WHEN NEW.status='deleted' THEN 'tenant.deleted:' || NEW.system_id
             ELSE 'tenant.status:' || NEW.system_id || ':' || NEW.service_status_job_id || ':' || NEW.status END,
        CASE NEW.status WHEN 'deleted' THEN 'tenant.deleted' WHEN 'suspended' THEN 'tenant.suspended' ELSE 'tenant.unsuspended' END,
        NEW.id,unixepoch()
    ) ON CONFLICT(event_id) DO NOTHING;
END;
