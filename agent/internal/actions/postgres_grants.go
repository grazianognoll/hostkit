package actions

import "fmt"

// Tenant roles with CREATE own their objects. The database owner has a
// canonical copy of panel defaults so a newly enabled creator can inherit them.
func postgresObjectGrantSQL(owner, tenant, username, user, tables, action string) string {
	sequences := map[string]string{
		"SELECT, INSERT, UPDATE, DELETE": "SELECT, USAGE, UPDATE",
		"SELECT":                         "SELECT", "INSERT": "USAGE", "UPDATE": "USAGE, UPDATE",
	}[tables]
	verb, direction := "GRANT", "TO"
	if action == "postgres_revoke" {
		verb, direction, tables, sequences = "REVOKE", "FROM", "ALL", "ALL"
	}
	sql := ""
	for _, target := range []struct{ kind, privileges string }{{"TABLES", tables}, {"SEQUENCES", sequences}} {
		if target.privileges == "" {
			continue
		}
		sql += fmt.Sprintf("%s %s ON ALL %s IN SCHEMA public %s %s; ", verb, target.privileges, target.kind, direction, user)
		// Interpolated literals are validated lowercase managed names. Catalog
		// role names enter dynamic SQL only through format's identifier quoting.
		filter := "AND pg_catalog.has_schema_privilege(oid, 'public', 'CREATE')"
		if action == "postgres_revoke" {
			filter = ""
		}
		sql += fmt.Sprintf(`DO $hostkit$
			DECLARE creator name;
			BEGIN
				FOR creator IN SELECT rolname FROM pg_catalog.pg_roles
					WHERE rolname='%s' OR
						(rolname<> '%s' AND pg_catalog.starts_with(rolname,'%s_') %s)
					ORDER BY rolname
				LOOP
					EXECUTE pg_catalog.format('ALTER DEFAULT PRIVILEGES FOR ROLE %%I IN SCHEMA public %s %s ON %s %s %s', creator);
				END LOOP;
			END $hostkit$; `, owner, username, tenant, filter, verb, target.privileges, target.kind, direction, user)
	}
	if (tables == "SELECT, INSERT, UPDATE, DELETE" && action == "postgres_grant") || action == "postgres_revoke" {
		// Once CREATE is revoked, remove this former creator's tenant default
		// grants so they do not retain a dependency on an otherwise unused role.
		fromOwner, toOwner := owner, user
		if action == "postgres_revoke" {
			fromOwner, toOwner = username, user
		}
		sql += fmt.Sprintf(`DO $hostkit$
			DECLARE entry record;
			BEGIN
				FOR entry IN
					SELECT r.rolname, p.privilege_type,
						CASE d.defaclobjtype WHEN 'r' THEN 'TABLES' ELSE 'SEQUENCES' END AS kind
					FROM pg_catalog.pg_default_acl d
					CROSS JOIN LATERAL pg_catalog.aclexplode(d.defaclacl) p
					JOIN pg_catalog.pg_roles r ON r.oid=p.grantee
					WHERE d.defaclrole='%s'::pg_catalog.regrole
						AND d.defaclnamespace='public'::pg_catalog.regnamespace
						AND d.defaclobjtype IN ('r','S')
						AND pg_catalog.starts_with(r.rolname,'%s_') AND r.rolname<>'%s'
						AND ((d.defaclobjtype='r' AND p.privilege_type IN ('SELECT','INSERT','UPDATE','DELETE'))
						  OR (d.defaclobjtype='S' AND p.privilege_type IN ('SELECT','USAGE','UPDATE')))
					ORDER BY r.rolname, d.defaclobjtype, p.privilege_type
				LOOP
					EXECUTE pg_catalog.format('ALTER DEFAULT PRIVILEGES FOR ROLE %s IN SCHEMA public %s %%s ON %%s %s %%I',
						entry.privilege_type, entry.kind, entry.rolname);
				END LOOP;
			END $hostkit$; `, fromOwner, tenant, username, toOwner, verb, direction)
	}
	return sql
}
