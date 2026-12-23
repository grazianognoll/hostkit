CREATE TABLE resellers (
    id TEXT PRIMARY KEY,
    slug TEXT NOT NULL UNIQUE,
    display_name TEXT NOT NULL,
    status TEXT NOT NULL DEFAULT 'active' CHECK (status IN ('active', 'suspended', 'closing')),
    max_tenants BIGINT NOT NULL DEFAULT 0,
    max_sites BIGINT NOT NULL DEFAULT 0,
    max_disk_mb BIGINT NOT NULL DEFAULT 0,
    max_db_mb BIGINT NOT NULL DEFAULT 0,
    max_mail_mb BIGINT NOT NULL DEFAULT 0,
    max_ram_mb BIGINT NOT NULL DEFAULT 0,
    max_cpu_millicores BIGINT NOT NULL DEFAULT 0,
    allowed_features_json TEXT NOT NULL DEFAULT '[]',
    billing_ref TEXT NOT NULL DEFAULT '',
    branding_ref TEXT NOT NULL DEFAULT '',
    created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
);

INSERT INTO resellers (id, slug, display_name, status) VALUES ('operator', 'operator', 'Operator', 'active');

CREATE TABLE reseller_memberships (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    user_id INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    reseller_id TEXT NOT NULL REFERENCES resellers(id) ON DELETE RESTRICT,
    role TEXT NOT NULL CHECK (role IN ('owner', 'admin')),
    created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    UNIQUE (user_id, reseller_id)
);

CREATE TABLE reseller_allocation_reservations (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    reseller_id TEXT NOT NULL REFERENCES resellers(id) ON DELETE RESTRICT,
    tenant_id INTEGER NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
    sites_reserved BIGINT NOT NULL DEFAULT 0,
    disk_mb_reserved BIGINT NOT NULL DEFAULT 0,
    db_mb_reserved BIGINT NOT NULL DEFAULT 0,
    mail_mb_reserved BIGINT NOT NULL DEFAULT 0,
    ram_mb_reserved BIGINT NOT NULL DEFAULT 0,
    cpu_millicores_reserved BIGINT NOT NULL DEFAULT 0,
    status TEXT NOT NULL DEFAULT 'active' CHECK (status IN ('active', 'released')),
    created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
);
CREATE UNIQUE INDEX reseller_allocation_active_tenant ON reseller_allocation_reservations(tenant_id) WHERE status = 'active';
CREATE INDEX reseller_allocation_reseller ON reseller_allocation_reservations(reseller_id, status);

ALTER TABLE tenants ADD COLUMN reseller_id TEXT NOT NULL DEFAULT 'operator';
UPDATE tenants SET reseller_id = 'operator' WHERE reseller_id IS NULL OR reseller_id = '';
CREATE INDEX tenants_reseller_id ON tenants(reseller_id, id);
CREATE TRIGGER tenants_reseller_insert BEFORE INSERT ON tenants
WHEN NEW.reseller_id IS NULL OR NEW.reseller_id = '' OR NOT EXISTS (SELECT 1 FROM resellers WHERE id = NEW.reseller_id)
BEGIN
    SELECT RAISE(ABORT, 'invalid tenant reseller');
END;
CREATE TRIGGER tenants_reseller_update BEFORE UPDATE OF reseller_id ON tenants
WHEN NEW.reseller_id IS NULL OR NEW.reseller_id = '' OR NOT EXISTS (SELECT 1 FROM resellers WHERE id = NEW.reseller_id)
BEGIN
    SELECT RAISE(ABORT, 'invalid tenant reseller');
END;
CREATE TRIGGER resellers_restrict_delete BEFORE DELETE ON resellers
WHEN EXISTS (SELECT 1 FROM tenants WHERE reseller_id = OLD.id) OR EXISTS (SELECT 1 FROM plans WHERE reseller_id = OLD.id)
BEGIN
    SELECT RAISE(ABORT, 'reseller still owns tenants or plans');
END;

ALTER TABLE plans ADD COLUMN reseller_id TEXT NOT NULL DEFAULT 'operator';
UPDATE plans SET reseller_id = 'operator' WHERE reseller_id IS NULL OR reseller_id = '';
CREATE INDEX plans_reseller_id ON plans(reseller_id, id);
CREATE TRIGGER plans_reseller_insert BEFORE INSERT ON plans
WHEN NEW.reseller_id IS NULL OR NEW.reseller_id = '' OR NOT EXISTS (SELECT 1 FROM resellers WHERE id = NEW.reseller_id)
BEGIN
    SELECT RAISE(ABORT, 'invalid plan reseller');
END;
CREATE TRIGGER plans_reseller_update BEFORE UPDATE OF reseller_id ON plans
WHEN NEW.reseller_id IS NULL OR NEW.reseller_id = '' OR NOT EXISTS (SELECT 1 FROM resellers WHERE id = NEW.reseller_id)
BEGIN
    SELECT RAISE(ABORT, 'invalid plan reseller');
END;
