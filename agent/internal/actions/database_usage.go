package actions

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"
)

func (e *Executor) databaseUsage(action string, payload json.RawMessage) (string, error) {
	var req struct {
		Name string `json:"db_name"`
	}
	if json.Unmarshal(payload, &req) != nil || validateDBName(req.Name) != nil {
		return "", fmt.Errorf("invalid database name")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	var bytes int64
	switch action {
	case "mysql_database_usage":
		out, err := e.mysqlExecContext(ctx, "SET SESSION information_schema_stats_expiry=0; SELECT COALESCE(SUM(DATA_LENGTH + INDEX_LENGTH),0) FROM information_schema.TABLES WHERE BINARY TABLE_SCHEMA='"+req.Name+"';")
		if err != nil {
			return "", err
		}
		bytes, err = strconv.ParseInt(strings.TrimSpace(out), 10, 64)
		if err != nil || bytes < 0 {
			return "", fmt.Errorf("invalid MySQL storage measurement")
		}
	case "postgres_database_usage":
		if _, err := postgresIdentifier(req.Name); err != nil {
			return "", err
		}
		session, err := e.postgres.connect(ctx, postgresMaintenanceDB)
		if err != nil {
			return "", err
		}
		defer session.close(ctx)
		bytes, err = session.number(ctx, "SELECT pg_catalog.pg_database_size($1::name)", req.Name)
		if err != nil || bytes < 0 {
			return "", fmt.Errorf("invalid PostgreSQL storage measurement")
		}
	}
	return fmt.Sprintf(`{"usage_bytes":%d}`, bytes), nil
}

const mysqlQuotaDirtyACL = "(Insert_priv='Y' OR Update_priv='Y' OR Create_priv='Y' OR Alter_priv='Y' OR References_priv='Y' OR Index_priv='Y' OR Create_tmp_table_priv='Y' OR Lock_tables_priv='Y' OR Create_view_priv='Y' OR Show_view_priv='Y' OR Create_routine_priv='Y' OR Alter_routine_priv='Y' OR Execute_priv='Y' OR Event_priv='Y' OR Trigger_priv='Y')"

const mysqlQuotaRestrictedPrivileges = "INSERT, UPDATE, CREATE, ALTER, REFERENCES, INDEX, CREATE TEMPORARY TABLES, LOCK TABLES, CREATE VIEW, SHOW VIEW, CREATE ROUTINE, ALTER ROUTINE, EXECUTE, EVENT, TRIGGER"

func mysqlQuotaPrivilege(privilege string) string {
	switch privilege {
	case "ALL":
		return "SELECT, DELETE, DROP"
	case "SELECT", "DELETE", "DROP":
		return privilege
	default:
		return ""
	}
}

func (e *Executor) applyMySQLQuota(tenant string, payload json.RawMessage) (string, error) {
	var req struct {
		Name            string `json:"db_name"`
		Locked          *bool  `json:"over_quota"`
		ForceDisconnect bool   `json:"disconnect"`
		Grants          []struct {
			Username  string `json:"username"`
			Privilege string `json:"privilege"`
		} `json:"grants"`
	}
	if json.Unmarshal(payload, &req) != nil || validateDBName(req.Name) != nil || req.Locked == nil {
		return "", fmt.Errorf("invalid MySQL quota request")
	}
	prefix := tenant + "_"
	desired := make(map[string]string, len(req.Grants))
	for _, grant := range req.Grants {
		if !strings.HasPrefix(grant.Username, prefix) || len(grant.Username) <= len(prefix) || !mysqlUserPattern.MatchString(grant.Username) {
			return "", fmt.Errorf("MySQL quota grant does not match tenant prefix")
		}
		switch grant.Privilege {
		case "ALL", "SELECT", "INSERT", "UPDATE", "DELETE", "CREATE", "DROP", "ALTER":
		default:
			return "", fmt.Errorf("invalid MySQL quota privilege")
		}
		desired[grant.Username] = grant.Privilege
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	var sql strings.Builder
	target := "`" + mysqlGrantDatabase(req.Name) + "`.*"
	if *req.Locked {
		// Read the live ACL so partially applied or out-of-band grants cannot
		// be missed. The comparison is against MySQL's escaped grant key.
		raw, err := e.mysqlExecContext(ctx, "SELECT User, Host FROM mysql.db WHERE BINARY Db=0x"+hex.EncodeToString([]byte(mysqlGrantDatabase(req.Name)))+" AND "+mysqlQuotaDirtyACL+";")
		if err != nil {
			return "", err
		}
		for _, row := range strings.Split(strings.TrimSpace(raw), "\n") {
			if row == "" {
				continue
			}
			columns := strings.Split(row, "\t")
			if len(columns) != 2 || !strings.HasPrefix(columns[0], prefix) || len(columns[0]) <= len(prefix) {
				return "", fmt.Errorf("unexpected account in MySQL database ACL")
			}
			account, err := mysqlAccountAtHost(columns[0], columns[1])
			if err != nil {
				return "", err
			}
			// Remove writes and indirect privilege paths. Preserve existing
			// SELECT/DELETE continuously, including during failed retries.
			fmt.Fprintf(&sql, "REVOKE IF EXISTS %s ON %s FROM %s IGNORE UNKNOWN USER;\n", mysqlQuotaRestrictedPrivileges, target, account)
		}
	} else {
		for username, privilege := range desired {
			account, err := e.mysqlManagedAccountsContext(ctx, username)
			if err != nil {
				return "", err
			}
			fmt.Fprintf(&sql, "GRANT %s ON %s TO %s;\n", privilege, target, account)
		}
	}
	if sql.Len() != 0 {
		if _, err := e.mysqlExecContext(ctx, sql.String()); err != nil {
			return "", err
		}
	}
	if *req.Locked && (sql.Len() != 0 || req.ForceDisconnect) {
		predicate := fmt.Sprintf("BINARY DB = '%s' AND LEFT(BINARY USER, %d) = '%s'", req.Name, len(prefix), prefix)
		if err := e.killMySQLSessions(ctx, predicate); err != nil {
			return "", err
		}
	}
	return "MySQL quota permissions confirmed", nil
}
