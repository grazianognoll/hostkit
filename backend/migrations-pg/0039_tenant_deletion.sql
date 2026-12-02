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

CREATE FUNCTION tenant_deletion_blocks_new_jobs() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    PERFORM id FROM tenants WHERE id=NEW.tenant_id FOR UPDATE;
    IF NEW.type<>'tenant_backup_expiry' AND EXISTS (SELECT 1 FROM tenant_deletions WHERE tenant_id=NEW.tenant_id) THEN
        RAISE EXCEPTION 'tenant deletion in progress or complete';
    END IF;
    RETURN NEW;
END;
$$;
CREATE TRIGGER tenant_deletion_blocks_new_jobs BEFORE INSERT ON jobs
FOR EACH ROW EXECUTE FUNCTION tenant_deletion_blocks_new_jobs();

CREATE FUNCTION tenant_deletion_preserves_assignment() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF OLD.agent_id IS DISTINCT FROM NEW.agent_id AND EXISTS (SELECT 1 FROM tenant_deletions WHERE tenant_id=OLD.id) THEN
        RAISE EXCEPTION 'tenant deletion requires its assigned agent';
    END IF;
    RETURN NEW;
END;
$$;
CREATE TRIGGER tenant_deletion_preserves_assignment BEFORE UPDATE OF agent_id ON tenants
FOR EACH ROW EXECUTE FUNCTION tenant_deletion_preserves_assignment();

CREATE FUNCTION tenant_deletion_release_name() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    UPDATE tenants SET client_name='[deleted tenant ' || id || ']'
    WHERE client_name=NEW.client_name AND status='deleted' AND id IN
        (SELECT tenant_id FROM tenant_deletions WHERE reserved_until>0 AND reserved_until<=EXTRACT(EPOCH FROM now()));
    RETURN NEW;
END;
$$;
CREATE TRIGGER tenant_deletion_release_name BEFORE INSERT ON tenants
FOR EACH ROW EXECUTE FUNCTION tenant_deletion_release_name();

CREATE FUNCTION tenant_deletion_blocks_manual_retry() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF OLD.status='dead' AND NEW.status='pending' AND NEW.type<>'tenant_deletion' THEN
        PERFORM id FROM tenants WHERE id=NEW.tenant_id FOR UPDATE;
        IF EXISTS (SELECT 1 FROM tenant_deletions WHERE tenant_id=NEW.tenant_id) THEN
            RAISE EXCEPTION 'tenant deletion in progress or complete';
        END IF;
    END IF;
    RETURN NEW;
END;
$$;
CREATE TRIGGER tenant_deletion_blocks_manual_retry BEFORE UPDATE OF status ON jobs
FOR EACH ROW EXECUTE FUNCTION tenant_deletion_blocks_manual_retry();

CREATE OR REPLACE FUNCTION billing_tenant_lifecycle() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF TG_OP = 'INSERT' THEN
        INSERT INTO billing_outbox(event_id,event_type,tenant_id,occurred_at)
        VALUES ('tenant.created:' || NEW.system_id,'tenant.created',NEW.id,EXTRACT(EPOCH FROM clock_timestamp())::BIGINT);
    ELSIF TG_OP = 'DELETE' THEN
        INSERT INTO billing_outbox(event_id,event_type,tenant_id,occurred_at)
        VALUES ('tenant.deleted:' || OLD.system_id,'tenant.deleted',OLD.id,EXTRACT(EPOCH FROM clock_timestamp())::BIGINT);
    ELSIF NEW.status='deleted' AND OLD.status IS DISTINCT FROM NEW.status THEN
        INSERT INTO billing_outbox(event_id,event_type,tenant_id,occurred_at)
        VALUES ('tenant.deleted:' || NEW.system_id,'tenant.deleted',NEW.id,EXTRACT(EPOCH FROM clock_timestamp())::BIGINT)
        ON CONFLICT(event_id) DO NOTHING;
    ELSIF OLD.status IS DISTINCT FROM NEW.status AND (NEW.status = 'suspended' OR (OLD.status = 'suspended' AND NEW.status NOT IN ('deleting','deletion_failed','deleted'))) THEN
        INSERT INTO billing_outbox(event_id,event_type,tenant_id,occurred_at)
        VALUES ('tenant.status:' || NEW.system_id || ':' || NEW.service_status_job_id || ':' || NEW.status,
            CASE WHEN NEW.status = 'suspended' THEN 'tenant.suspended' ELSE 'tenant.unsuspended' END, NEW.id,EXTRACT(EPOCH FROM clock_timestamp())::BIGINT)
        ON CONFLICT(event_id) DO NOTHING;
    END IF;
    RETURN NULL;
END;
$$;

