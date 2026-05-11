CREATE TABLE IF NOT EXISTS mailcow_domains (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    tenant_id INTEGER NOT NULL,
    domain_name TEXT NOT NULL UNIQUE,
    mailcow_active INTEGER NOT NULL DEFAULT 1,
    max_mailboxes INTEGER NOT NULL DEFAULT 10,
    max_aliases INTEGER NOT NULL DEFAULT 50,
    quota_mb INTEGER NOT NULL DEFAULT 1024,
    created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    FOREIGN KEY (tenant_id) REFERENCES tenants(id) ON DELETE CASCADE
);

CREATE TABLE IF NOT EXISTS mailcow_mailboxes (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    tenant_id INTEGER NOT NULL,
    mailcow_domain_id INTEGER NOT NULL,
    local_part TEXT NOT NULL,
    display_name TEXT NOT NULL DEFAULT '',
    quota_mb INTEGER NOT NULL DEFAULT 256,
    active INTEGER NOT NULL DEFAULT 1,
    created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    FOREIGN KEY (tenant_id) REFERENCES tenants(id) ON DELETE CASCADE,
    FOREIGN KEY (mailcow_domain_id) REFERENCES mailcow_domains(id) ON DELETE CASCADE,
    UNIQUE(mailcow_domain_id, local_part)
);

CREATE INDEX IF NOT EXISTS idx_mailcow_domains_tenant ON mailcow_domains(tenant_id);
CREATE INDEX IF NOT EXISTS idx_mailcow_mailboxes_tenant ON mailcow_mailboxes(tenant_id);
CREATE INDEX IF NOT EXISTS idx_mailcow_mailboxes_domain ON mailcow_mailboxes(mailcow_domain_id);
