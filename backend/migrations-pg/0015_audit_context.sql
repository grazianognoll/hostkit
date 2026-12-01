ALTER TABLE audit_logs ADD COLUMN ip TEXT NOT NULL DEFAULT '';
ALTER TABLE audit_logs ADD COLUMN user_agent TEXT NOT NULL DEFAULT '';
ALTER TABLE audit_logs ADD COLUMN request_id TEXT NOT NULL DEFAULT '';
CREATE INDEX idx_audit_logs_tenant_id ON audit_logs(tenant_id,id);
CREATE INDEX idx_audit_logs_actor_id ON audit_logs(actor_id,id);
CREATE FUNCTION reject_audit_update() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    RAISE EXCEPTION 'audit logs are append-only';
END;
$$;
CREATE TRIGGER audit_logs_no_update BEFORE UPDATE ON audit_logs
FOR EACH ROW EXECUTE FUNCTION reject_audit_update();
