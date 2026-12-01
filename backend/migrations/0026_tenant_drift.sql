CREATE TABLE tenant_drift (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    tenant_id INTEGER NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
    kind TEXT NOT NULL,
    resource TEXT NOT NULL,
    expected TEXT NOT NULL,
    actual TEXT NOT NULL,
    detected_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    resolved_at DATETIME
);
CREATE UNIQUE INDEX tenant_drift_open ON tenant_drift(tenant_id,kind,resource) WHERE resolved_at IS NULL;
CREATE INDEX tenant_drift_history ON tenant_drift(tenant_id,id);
