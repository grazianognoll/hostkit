ALTER TABLE managed_databases ADD COLUMN last_job_id BIGINT NOT NULL DEFAULT 0;
ALTER TABLE managed_databases ADD COLUMN last_error TEXT NOT NULL DEFAULT '';
ALTER TABLE managed_database_users ADD COLUMN last_job_id BIGINT NOT NULL DEFAULT 0;
ALTER TABLE managed_database_users ADD COLUMN last_error TEXT NOT NULL DEFAULT '';
ALTER TABLE managed_database_grants ADD COLUMN status TEXT NOT NULL DEFAULT 'active';
ALTER TABLE managed_database_grants ADD COLUMN last_job_id BIGINT NOT NULL DEFAULT 0;
ALTER TABLE managed_database_grants ADD COLUMN last_error TEXT NOT NULL DEFAULT '';
CREATE TRIGGER managed_grant_scope_insert BEFORE INSERT ON managed_database_grants
WHEN NOT EXISTS (
    SELECT 1 FROM managed_databases d JOIN managed_database_users u
    ON u.tenant_id=d.tenant_id AND u.engine=d.engine
    WHERE d.id=NEW.database_id AND u.id=NEW.user_id AND d.tenant_id=NEW.tenant_id AND d.engine=NEW.engine
)
BEGIN SELECT RAISE(ABORT, 'invalid managed grant scope'); END;
CREATE TRIGGER managed_grant_scope_update BEFORE UPDATE ON managed_database_grants
WHEN NOT EXISTS (
    SELECT 1 FROM managed_databases d JOIN managed_database_users u
    ON u.tenant_id=d.tenant_id AND u.engine=d.engine
    WHERE d.id=NEW.database_id AND u.id=NEW.user_id AND d.tenant_id=NEW.tenant_id AND d.engine=NEW.engine
)
BEGIN SELECT RAISE(ABORT, 'invalid managed grant scope'); END;
CREATE TRIGGER managed_databases_grant_cleanup AFTER DELETE ON managed_databases
BEGIN DELETE FROM managed_database_grants WHERE database_id=OLD.id; END;
CREATE TRIGGER managed_databases_scope_immutable BEFORE UPDATE OF tenant_id, engine, id ON managed_databases
WHEN OLD.tenant_id<>NEW.tenant_id OR OLD.engine<>NEW.engine OR OLD.id<>NEW.id
BEGIN SELECT RAISE(ABORT, 'immutable managed database scope'); END;
CREATE TRIGGER managed_database_users_grant_cleanup AFTER DELETE ON managed_database_users
BEGIN DELETE FROM managed_database_grants WHERE user_id=OLD.id; END;
CREATE TRIGGER managed_database_users_scope_immutable BEFORE UPDATE OF tenant_id, engine, id ON managed_database_users
WHEN OLD.tenant_id<>NEW.tenant_id OR OLD.engine<>NEW.engine OR OLD.id<>NEW.id
BEGIN SELECT RAISE(ABORT, 'immutable managed database scope'); END;
