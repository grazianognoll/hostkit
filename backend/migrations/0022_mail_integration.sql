ALTER TABLE mailcow_domains ADD COLUMN dns_provider TEXT NOT NULL DEFAULT 'manual' CHECK (dns_provider IN ('manual', 'cloudflare'));
ALTER TABLE mailcow_domains ADD COLUMN dns_token TEXT NOT NULL DEFAULT '';
ALTER TABLE mailcow_domains ADD COLUMN ownership_override INTEGER NOT NULL DEFAULT 0;

CREATE TABLE mailcow_managed_aliases (
    domain_id INTEGER NOT NULL REFERENCES mailcow_domains(id) ON DELETE CASCADE,
    source TEXT NOT NULL,
    mailcow_id INTEGER NOT NULL CHECK (mailcow_id > 0),
    PRIMARY KEY (domain_id, source),
    UNIQUE (domain_id, mailcow_id)
);
