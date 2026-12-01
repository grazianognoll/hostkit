package actions

import (
	"context"
	"fmt"
	"os"
	"strconv"
	"strings"

	"github.com/emanuele/hostkit/agent/internal/mailcow"
)

func (e *Executor) inventoryMySQL(ctx context.Context, tenant string) (inventorySection, error) {
	if os.Getenv("HOSTKIT_MYSQL_ADMIN_PASSWORD") == "" {
		return nil, nil
	}
	prefix := tenant + "_"
	predicate := func(col string) string {
		return fmt.Sprintf("LEFT(BINARY %s, %d) = '%s'", col, len(prefix), prefix)
	}
	// The tenant name was validated before any SQL is assembled. Fixed schema
	// names and column lists keep the query away from passwords and hashes.
	queries := []struct {
		sql     string
		cols    int
		collect func(inventorySection, []string) error
	}{
		{"SELECT SCHEMA_NAME FROM information_schema.SCHEMATA WHERE " + predicate("SCHEMA_NAME"), 1, func(out inventorySection, row []string) error {
			if validateDBName(row[0]) != nil || !strings.HasPrefix(row[0], prefix) {
				return fmt.Errorf("unexpected MySQL database")
			}
			out["db:"+row[0]] = "present"
			return nil
		}},
		{"SELECT User, Host, account_locked FROM mysql.user WHERE " + predicate("User"), 3, func(out inventorySection, row []string) error {
			if !mysqlUserPattern.MatchString(row[0]) || !strings.HasPrefix(row[0], prefix) || row[1] == "" || (row[2] != "Y" && row[2] != "N") {
				return fmt.Errorf("unexpected MySQL account")
			}
			value := "login"
			if row[2] == "Y" {
				value = "locked"
			}
			out["user:"+row[0]+"@"+inventoryMySQLHost(row[1])] = value
			return nil
		}},
		{"SELECT Db, User, Host, CONCAT(Insert_priv,Update_priv,Create_priv,Alter_priv,References_priv,Index_priv,Create_tmp_table_priv,Lock_tables_priv,Create_view_priv,Show_view_priv,Create_routine_priv,Alter_routine_priv,Execute_priv,Event_priv,Trigger_priv) FROM mysql.db WHERE " + predicate("User"), 4, func(out inventorySection, row []string) error {
			if !mysqlUserPattern.MatchString(row[1]) || !strings.HasPrefix(row[1], prefix) {
				return fmt.Errorf("unexpected MySQL grant")
			}
			// MySQL stores '_' escaped in patterns used for database grants.
			db := strings.ReplaceAll(row[0], `\_`, "_")
			if !strings.HasPrefix(db, prefix) || validateDBName(db) != nil {
				out["grant_outside_tenant:"+row[1]+"@"+inventoryMySQLHost(row[2])] = "present"
			} else {
				privileges, err := mysqlInventoryPrivileges(row[3])
				if err != nil {
					return err
				}
				out["grant:"+db+":"+row[1]+"@"+inventoryMySQLHost(row[2])] = privileges
			}
			return nil
		}},
	}
	out := inventorySection{}
	for _, q := range queries {
		result, err := e.mysqlExecContext(ctx, q.sql+";")
		if err != nil {
			return nil, err
		}
		for _, line := range strings.Split(strings.TrimSuffix(result, "\n"), "\n") {
			if line == "" {
				continue
			}
			row := strings.Split(line, "\t")
			if len(row) != q.cols {
				return nil, fmt.Errorf("invalid MySQL inventory row")
			}
			if err := q.collect(out, row); err != nil {
				return nil, err
			}
		}
	}
	return out, nil
}

func mysqlInventoryPrivileges(flags string) (string, error) {
	names := []string{"INSERT", "UPDATE", "CREATE", "ALTER", "REFERENCES", "INDEX", "CREATE TEMPORARY TABLES", "LOCK TABLES",
		"CREATE VIEW", "SHOW VIEW", "CREATE ROUTINE", "ALTER ROUTINE", "EXECUTE", "EVENT", "TRIGGER"}
	if len(flags) != len(names) {
		return "", fmt.Errorf("invalid MySQL ACL flags")
	}
	var privileges []string
	for i, flag := range flags {
		switch flag {
		case 'Y':
			privileges = append(privileges, names[i])
		case 'N':
		default:
			return "", fmt.Errorf("invalid MySQL ACL flag")
		}
	}
	if len(privileges) == 0 {
		return "present", nil
	}
	return strings.Join(privileges, ","), nil
}

func inventoryMySQLHost(host string) string {
	internal := os.Getenv("HOSTKIT_MYSQL_INTERNAL_HOST")
	if internal == "" {
		internal = "172.30.%"
	}
	if host == internal && validMySQLNetworkHost(host) {
		return "internal"
	}
	return host
}

type postgresInventorySession interface {
	inventory(context.Context, string) (inventorySection, error)
}

func (s pgxSession) inventory(ctx context.Context, prefix string) (inventorySection, error) {
	rows, err := s.conn.Query(ctx, `
		SELECT 'db:' || datname, CASE WHEN datallowconn THEN 'present' ELSE 'locked' END
		FROM pg_catalog.pg_database WHERE pg_catalog.starts_with(datname,$1)
		UNION ALL
		SELECT 'quota:' || d.datname, CASE WHEN EXISTS (
			SELECT FROM pg_catalog.pg_db_role_setting s WHERE s.setdatabase=d.oid AND s.setrole=0
			AND 'default_transaction_read_only=on'=ANY(s.setconfig)
		) THEN 'locked' ELSE 'unlocked' END
		FROM pg_catalog.pg_database d WHERE pg_catalog.starts_with(d.datname,$1)
		UNION ALL
		SELECT 'user:' || rolname, CASE WHEN rolcanlogin THEN 'login' ELSE 'locked' END
		FROM pg_catalog.pg_roles WHERE pg_catalog.starts_with(rolname,$1)
		UNION ALL
		SELECT 'grant:' || d.datname || ':' || r.rolname, string_agg(p.privilege_type,',' ORDER BY p.privilege_type)
		FROM pg_catalog.pg_database d
		CROSS JOIN LATERAL pg_catalog.aclexplode(d.datacl) p
		JOIN pg_catalog.pg_roles r ON r.oid=p.grantee
		WHERE pg_catalog.starts_with(d.datname,$1) AND pg_catalog.starts_with(r.rolname,$1)
		GROUP BY d.datname,r.rolname`, prefix)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := inventorySection{}
	for rows.Next() {
		var key, value string
		if err := rows.Scan(&key, &value); err != nil {
			return nil, err
		}
		out[key] = value
	}
	return out, rows.Err()
}

func (e *Executor) inventoryPostgres(ctx context.Context, tenant string) (inventorySection, error) {
	if os.Getenv("HOSTKIT_CUSTOMER_PG_PASSWORD") == "" {
		return nil, nil
	}
	session, err := e.postgres.connect(ctx, postgresMaintenanceDB)
	if err != nil {
		return nil, err
	}
	defer session.close(ctx)
	probe, ok := session.(postgresInventorySession)
	if !ok {
		return nil, fmt.Errorf("PostgreSQL inventory unsupported")
	}
	return probe.inventory(ctx, tenant+"_")
}

type postgresSchemaInventorySession interface {
	schemaACL(context.Context, string, string) (inventorySection, error)
}

func (s pgxSession) schemaACL(ctx context.Context, database, prefix string) (inventorySection, error) {
	rows, err := s.conn.Query(ctx, `
		SELECT r.rolname, string_agg(acl.privilege_type,',' ORDER BY acl.privilege_type)
		FROM pg_catalog.pg_namespace n
		CROSS JOIN LATERAL pg_catalog.aclexplode(n.nspacl) acl
		JOIN pg_catalog.pg_roles r ON r.oid=acl.grantee
		WHERE n.nspname='public' AND pg_catalog.starts_with(r.rolname,$1)
		GROUP BY r.rolname`, prefix)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := inventorySection{}
	for rows.Next() {
		var role, privileges string
		if err := rows.Scan(&role, &privileges); err != nil {
			return nil, err
		}
		out["grant:"+database+":"+role] = privileges
	}
	return out, rows.Err()
}

func (e *Executor) inventoryPostgresSchemas(ctx context.Context, tenant string, databases inventorySection) (inventorySection, error) {
	if databases == nil {
		return nil, nil
	}
	prefix := tenant + "_"
	out := inventorySection{}
	for resource, state := range databases {
		database, ok := strings.CutPrefix(resource, "db:")
		if !ok {
			continue
		}
		if !strings.HasPrefix(database, prefix) || validateDBName(database) != nil || state == "locked" {
			return nil, fmt.Errorf("scoped PostgreSQL database unavailable")
		}
		session, err := e.postgres.connect(ctx, database)
		if err != nil {
			return nil, err
		}
		probe, ok := session.(postgresSchemaInventorySession)
		if !ok {
			session.close(ctx)
			return nil, fmt.Errorf("PostgreSQL schema inventory unsupported")
		}
		grants, err := probe.schemaACL(ctx, database, prefix)
		session.close(ctx)
		if err != nil {
			return nil, err
		}
		for resource, privileges := range grants {
			out[resource] = privileges
		}
	}
	return out, nil
}

func validateInventoryDomains(domains []inventoryDomain) error {
	seen := make(map[string]bool)
	for _, domain := range domains {
		if domain.ID < 1 || validateHostname(domain.Name) != nil || seen[domain.Name] {
			return fmt.Errorf("invalid inventory mail domain")
		}
		seen[domain.Name] = true
		for _, address := range domain.Mailboxes {
			if !addressInDomain(address, domain.Name, false) {
				return fmt.Errorf("inventory mailbox does not belong to domain")
			}
		}
		for address, id := range domain.Aliases {
			if id < 1 || !addressInDomain(address, domain.Name, true) {
				return fmt.Errorf("inventory alias does not belong to domain")
			}
		}
	}
	return nil
}

type mailInventoryReader interface {
	MailboxState(context.Context, string) (mailcow.MailboxState, error)
}

func inventoryDomainMarker(tenant string, id int64) string {
	return fmt.Sprintf("HostKit tenant %s domain %d", tenant, id)
}

func (e *Executor) inventoryMail(ctx context.Context, tenant string, domains []inventoryDomain) (inventorySection, error) {
	out := inventorySection{}
	if len(domains) == 0 {
		return out, nil
	}
	if err := e.requireMailcow(); err != nil {
		return nil, err
	}
	for _, domain := range domains {
		current, err := e.mailcow.GetDomain(ctx, domain.Name)
		if err != nil {
			return nil, err
		}
		if current == nil {
			return nil, fmt.Errorf("invalid Mailcow domain response")
		}
		if len(current) == 0 {
			continue
		}
		if current["domain_name"] != domain.Name || current["description"] != inventoryDomainMarker(tenant, domain.ID) {
			out["domain:"+domain.Name] = "ownership_unverified"
			continue
		}
		value, err := mailEnabled(current["active"])
		if err != nil {
			return nil, err
		}
		out["domain:"+domain.Name] = value
		for key, field := range map[string]string{"max_mailboxes": "max_num_mboxes_for_domain", "max_aliases": "max_num_aliases_for_domain", "quota_bytes": "max_quota_for_domain"} {
			switch v := current[field].(type) {
			case float64:
				if v >= 0 && v < float64(uint64(1)<<63) && v == float64(int64(v)) {
					out["domain:"+domain.Name+":"+key] = strconv.FormatInt(int64(v), 10)
				}
			case string:
				if n, err := strconv.ParseInt(v, 10, 64); err == nil && n >= 0 {
					out["domain:"+domain.Name+":"+key] = strconv.FormatInt(n, 10)
				}
			}
		}
		reader, ok := e.mailcow.(mailInventoryReader)
		if !ok && len(domain.Mailboxes) > 0 {
			return nil, fmt.Errorf("Mailcow mailbox inventory unsupported")
		}
		for _, address := range domain.Mailboxes {
			box, err := reader.MailboxState(ctx, address)
			if err != nil {
				return nil, err
			}
			if !box.Exists {
				continue
			}
			state := "inactive"
			if box.Active {
				state = "active"
			}
			out["mailbox:"+address] = state
			out["mailbox:"+address+":quota_bytes"] = strconv.FormatInt(box.Quota, 10)
		}
		aliases, err := e.mailcow.GetAliases(ctx, domain.Name)
		if err != nil {
			return nil, err
		}
		for _, alias := range aliases {
			address := strings.ToLower(alias.Address)
			if domain.Aliases[address] > 0 && domain.Aliases[address] != alias.ID && addressInDomain(address, domain.Name, true) {
				out["alias:"+address] = "ownership_unverified"
				continue
			}
			if alias.ID > 0 && domain.Aliases[address] == alias.ID && addressInDomain(address, domain.Name, true) {
				state := "inactive"
				if alias.Active == 1 {
					state = "active"
				}
				out["alias:"+address] = state
			}
		}
	}
	return out, nil
}

func mailEnabled(raw any) (string, error) {
	switch raw {
	case true, float64(1), "1":
		return "active", nil
	case false, float64(0), "0":
		return "inactive", nil
	default:
		return "", fmt.Errorf("invalid Mailcow active flag")
	}
}
