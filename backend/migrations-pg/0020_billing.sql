CREATE TABLE usage_records (
    tenant_id BIGINT NOT NULL,
    usage_day TEXT NOT NULL,
    measured_at BIGINT NOT NULL,
    disk_bytes BIGINT,
    mysql_bytes BIGINT,
    postgres_bytes BIGINT,
    mail_bytes BIGINT,
    backup_bytes BIGINT,
    sites BIGINT NOT NULL,
    domains BIGINT NOT NULL,
    databases BIGINT NOT NULL,
    mailboxes BIGINT NOT NULL,
    PRIMARY KEY (tenant_id, usage_day)
);

CREATE TABLE billing_outbox (
    event_id TEXT PRIMARY KEY,
    event_type TEXT NOT NULL,
    tenant_id BIGINT NOT NULL,
    occurred_at BIGINT NOT NULL,
    data TEXT NOT NULL DEFAULT '{}',
    status TEXT NOT NULL DEFAULT 'pending',
    attempts BIGINT NOT NULL DEFAULT 0,
    next_attempt_at BIGINT NOT NULL DEFAULT 0,
    lease_until BIGINT NOT NULL DEFAULT 0,
    delivered_at BIGINT,
    last_error TEXT NOT NULL DEFAULT ''
);
CREATE INDEX billing_outbox_ready ON billing_outbox(next_attempt_at, event_id) WHERE status <> 'delivered';

CREATE FUNCTION billing_tenant_lifecycle() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF TG_OP = 'INSERT' THEN
        INSERT INTO billing_outbox(event_id,event_type,tenant_id,occurred_at)
        VALUES ('tenant.created:' || NEW.system_id,'tenant.created',NEW.id,EXTRACT(EPOCH FROM clock_timestamp())::BIGINT);
    ELSIF TG_OP = 'DELETE' THEN
        INSERT INTO billing_outbox(event_id,event_type,tenant_id,occurred_at)
        VALUES ('tenant.deleted:' || OLD.system_id,'tenant.deleted',OLD.id,EXTRACT(EPOCH FROM clock_timestamp())::BIGINT);
    ELSIF OLD.status IS DISTINCT FROM NEW.status AND (NEW.status = 'suspended' OR OLD.status = 'suspended') THEN
        INSERT INTO billing_outbox(event_id,event_type,tenant_id,occurred_at)
        VALUES ('tenant.status:' || NEW.system_id || ':' || NEW.service_status_job_id || ':' || NEW.status,
            CASE WHEN NEW.status = 'suspended' THEN 'tenant.suspended' ELSE 'tenant.unsuspended' END, NEW.id,EXTRACT(EPOCH FROM clock_timestamp())::BIGINT)
        ON CONFLICT(event_id) DO NOTHING;
    END IF;
    RETURN NULL;
END;
$$;

CREATE TRIGGER billing_tenant_lifecycle AFTER INSERT OR UPDATE OF status OR DELETE ON tenants
FOR EACH ROW EXECUTE FUNCTION billing_tenant_lifecycle();
