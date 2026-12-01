package actions

import (
	"context"
	"fmt"
	"strings"
)

type postgresObjectInventorySession interface {
	objectACL(context.Context, string, string, int) (inventorySection, error)
}

func (s pgxSession) objectACL(ctx context.Context, database, prefix string, limit int) (inventorySection, error) {
	rows, err := s.conn.Query(ctx, `
		WITH roles AS (
			SELECT oid, rolname FROM pg_catalog.pg_roles WHERE pg_catalog.starts_with(rolname,$1)
		), objects AS (
			SELECT c.oid, c.relowner, CASE c.relkind WHEN 'S' THEN 'sequence' ELSE 'table' END AS kind,
				pg_catalog.quote_ident(c.relname) AS name
			FROM pg_catalog.pg_class c
			JOIN pg_catalog.pg_namespace n ON n.oid=c.relnamespace
			WHERE n.nspname='public' AND c.relkind IN ('r','p','v','m','f','S')
		), creators AS (
			SELECT oid, rolname FROM roles WHERE pg_catalog.has_schema_privilege(oid,'public','CREATE')
			UNION ALL SELECT oid, rolname FROM pg_catalog.pg_roles WHERE rolname=$2
		)
		SELECT r.rolname, o.kind, o.name, COALESCE((
			SELECT string_agg(p, ',' ORDER BY p COLLATE "C")
			FROM unnest(CASE o.kind WHEN 'sequence' THEN ARRAY['SELECT','UPDATE','USAGE']
				ELSE ARRAY['DELETE','INSERT','REFERENCES','SELECT','TRIGGER','TRUNCATE','UPDATE'] END) base
			CROSS JOIN LATERAL unnest(ARRAY[base,base||' WITH GRANT OPTION']) p
			WHERE CASE o.kind WHEN 'sequence' THEN pg_catalog.has_sequence_privilege(r.oid,o.oid,p)
				ELSE pg_catalog.has_table_privilege(r.oid,o.oid,p) END
		), '-') AS privileges
		FROM roles r CROSS JOIN objects o WHERE r.oid<>o.relowner
		UNION ALL
		SELECT r.rolname, k.kind, c.rolname, COALESCE((
			SELECT string_agg(DISTINCT flag, ',' ORDER BY flag)
			FROM pg_catalog.pg_default_acl d
			CROSS JOIN LATERAL pg_catalog.aclexplode(d.defaclacl) p
			CROSS JOIN LATERAL unnest(CASE WHEN p.is_grantable
				THEN ARRAY[p.privilege_type,p.privilege_type||' WITH GRANT OPTION']
				ELSE ARRAY[p.privilege_type] END) flag
			WHERE d.defaclrole=c.oid AND d.defaclnamespace='public'::pg_catalog.regnamespace
				AND d.defaclobjtype=k.objtype AND p.grantee=r.oid
		), '-')
		FROM roles r CROSS JOIN creators c
		CROSS JOIN (VALUES ('default_table','r'::"char"), ('default_sequence','S'::"char")) k(kind,objtype)
		WHERE r.oid<>c.oid
		LIMIT $3`, prefix, postgresOwnerName(database), limit+1)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := inventorySection{}
	for rows.Next() {
		if len(out) >= limit {
			return nil, fmt.Errorf("PostgreSQL object inventory exceeds limit")
		}
		var role, kind, object, privileges string
		if err := rows.Scan(&role, &kind, &object, &privileges); err != nil {
			return nil, err
		}
		out[database+":"+role+":"+kind+":"+object] = privileges
	}
	return out, rows.Err()
}

func (e *Executor) inventoryPostgresObjects(ctx context.Context, tenant string, databases inventorySection, managed []string) (inventorySection, error) {
	if databases == nil {
		return nil, nil
	}
	prefix := tenant + "_"
	out := inventorySection{}
	const maxEntries = 12000
	for _, database := range managed {
		state, exists := databases["db:"+database]
		if !exists {
			continue
		}
		if _, err := postgresIdentifier(database); err != nil || !strings.HasPrefix(database, prefix) || state == "locked" {
			return nil, fmt.Errorf("scoped PostgreSQL database unavailable")
		}
		session, err := e.postgres.connect(ctx, database)
		if err != nil {
			return nil, err
		}
		probe, ok := session.(postgresObjectInventorySession)
		if !ok {
			session.close(ctx)
			return nil, fmt.Errorf("PostgreSQL object inventory unsupported")
		}
		objects, err := probe.objectACL(ctx, database, prefix, maxEntries-len(out))
		session.close(ctx)
		if err != nil {
			return nil, err
		}
		for key, value := range objects {
			out[key] = value
		}
	}
	return out, nil
}
