ALTER TABLE tenants ADD COLUMN system_id TEXT;
ALTER TABLE tenants ADD COLUMN unix_uid BIGINT;
UPDATE tenants SET system_id = 't' || lpad(to_hex(id), 16, '0'), unix_uid = 19999 + id;
DO $$
BEGIN
  IF EXISTS (
    SELECT 1 FROM tenants t WHERE EXISTS (
      SELECT 1 FROM tenants legacy WHERE legacy.id <> t.id AND lower(legacy.linux_user) = t.system_id
      UNION ALL
      SELECT 1 FROM managed_databases d WHERE d.tenant_id <> t.id AND substr(lower(d.db_name), 1, 18) = t.system_id || '_'
      UNION ALL
      SELECT 1 FROM managed_database_users u WHERE u.tenant_id <> t.id AND substr(lower(u.username), 1, 18) = t.system_id || '_'
    )
  ) THEN
    RAISE EXCEPTION 'legacy tenant resource conflicts with a system ID';
  END IF;
END;
$$;
ALTER TABLE tenants ALTER COLUMN system_id SET NOT NULL, ALTER COLUMN unix_uid SET NOT NULL;
ALTER TABLE tenants ADD CHECK (system_id ~ '^t[0-9a-f]{16}$'), ADD CHECK (unix_uid >= 1000);
CREATE UNIQUE INDEX tenants_system_id_unique ON tenants(system_id);
CREATE UNIQUE INDEX tenants_unix_uid_unique ON tenants(unix_uid);
CREATE FUNCTION preserve_tenant_identity() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
  IF OLD.system_id IS DISTINCT FROM NEW.system_id OR OLD.unix_uid IS DISTINCT FROM NEW.unix_uid THEN
    RAISE EXCEPTION 'immutable tenant identity';
  END IF;
  RETURN NEW;
END;
$$;
CREATE TRIGGER tenants_identity_immutable BEFORE UPDATE OF system_id, unix_uid ON tenants
FOR EACH ROW EXECUTE FUNCTION preserve_tenant_identity();
