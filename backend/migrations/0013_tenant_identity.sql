ALTER TABLE tenants ADD COLUMN system_id TEXT;
ALTER TABLE tenants ADD COLUMN unix_uid INTEGER;
UPDATE tenants SET system_id = printf('t%016x', id), unix_uid = 19999 + id;
CREATE TEMP TABLE tenant_identity_namespace_conflict (conflict INTEGER CHECK (conflict = 0));
INSERT INTO tenant_identity_namespace_conflict
SELECT 1 FROM tenants t WHERE EXISTS (
    SELECT 1 FROM tenants legacy WHERE legacy.id <> t.id AND lower(legacy.linux_user) = t.system_id
    UNION ALL
    SELECT 1 FROM managed_databases d WHERE d.tenant_id <> t.id AND substr(lower(d.db_name), 1, 18) = t.system_id || '_'
    UNION ALL
    SELECT 1 FROM managed_database_users u WHERE u.tenant_id <> t.id AND substr(lower(u.username), 1, 18) = t.system_id || '_'
);
DROP TABLE tenant_identity_namespace_conflict;
CREATE UNIQUE INDEX tenants_system_id_unique ON tenants(system_id);
CREATE UNIQUE INDEX tenants_unix_uid_unique ON tenants(unix_uid);
CREATE TRIGGER tenants_identity_insert BEFORE INSERT ON tenants
WHEN NEW.system_id IS NULL OR length(NEW.system_id) != 17 OR substr(NEW.system_id,1,1) != 't'
 OR substr(NEW.system_id,2) GLOB '*[^0-9a-f]*' OR NEW.unix_uid IS NULL OR NEW.unix_uid < 1000
BEGIN SELECT RAISE(ABORT, 'invalid tenant identity'); END;
CREATE TRIGGER tenants_identity_immutable BEFORE UPDATE OF system_id, unix_uid ON tenants
WHEN OLD.system_id IS NOT NEW.system_id OR OLD.unix_uid IS NOT NEW.unix_uid
BEGIN SELECT RAISE(ABORT, 'immutable tenant identity'); END;
