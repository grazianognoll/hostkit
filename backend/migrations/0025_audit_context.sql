-- Audit identities are historical snapshots and must survive account deletion.
CREATE TABLE audit_log_snapshot (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    actor_id INTEGER NOT NULL,
    actor_role TEXT NOT NULL,
    tenant_id INTEGER,
    action TEXT NOT NULL,
    target TEXT NOT NULL,
    result TEXT NOT NULL,
    metadata TEXT NOT NULL DEFAULT '{}',
    created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    ip TEXT NOT NULL DEFAULT '',
    user_agent TEXT NOT NULL DEFAULT '',
    request_id TEXT NOT NULL DEFAULT ''
);
INSERT INTO audit_log_snapshot (id,actor_id,actor_role,tenant_id,action,target,result,metadata,created_at)
SELECT id,actor_id,actor_role,tenant_id,action,target,result,metadata,created_at FROM audit_logs;
DROP TABLE audit_logs;
ALTER TABLE audit_log_snapshot RENAME TO audit_logs;
CREATE INDEX idx_audit_logs_created_at ON audit_logs(created_at);
CREATE INDEX idx_audit_logs_tenant_id ON audit_logs(tenant_id,id);
CREATE INDEX idx_audit_logs_actor_id ON audit_logs(actor_id,id);
CREATE TRIGGER audit_logs_no_update BEFORE UPDATE ON audit_logs
BEGIN
    SELECT RAISE(ABORT,'audit logs are append-only');
END;
