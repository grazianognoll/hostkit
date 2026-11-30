package actions

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"
)

func postgresQuotaBlocked(ctx context.Context, admin postgresSession, dbName string) (bool, error) {
	return admin.boolean(ctx, `SELECT EXISTS (
		SELECT FROM pg_catalog.pg_db_role_setting s
		JOIN pg_catalog.pg_database d ON d.oid=s.setdatabase
		WHERE d.datname=$1 AND s.setrole=0
		AND 'default_transaction_read_only=on'=ANY(s.setconfig)
	)`, dbName)
}

func blockPostgresDatabase(ctx context.Context, admin postgresSession, tenant, dbName, db string) error {
	prefix := tenant + "_"
	roles, err := admin.tenantRoles(ctx, prefix)
	if err != nil {
		return err
	}
	// Include NOLOGIN roles so suspension cannot hide a CONNECT grant.
	grantees := []string{"PUBLIC"}
	for name := range roles {
		role, err := postgresIdentifier(name)
		if err != nil || !strings.HasPrefix(name, prefix) || len(name) <= len(prefix) {
			return fmt.Errorf("unexpected PostgreSQL tenant role")
		}
		grantees = append(grantees, role)
	}
	sort.Strings(grantees[1:])
	if err := admin.exec(ctx, "BEGIN; ALTER DATABASE "+db+" SET default_transaction_read_only = on; REVOKE CONNECT ON DATABASE "+db+" FROM "+strings.Join(grantees, ", ")+"; COMMIT"); err != nil {
		return err
	}
	// Commit the ACL first so disconnected clients cannot reconnect.
	terminated, err := admin.boolean(ctx, `SELECT COALESCE(bool_and(pg_catalog.pg_terminate_backend(pid, 1000)), true)
		FROM pg_catalog.pg_stat_activity
		WHERE datname=$1 AND pg_catalog.left(usename, pg_catalog.length($2))=$2
		AND pid<>pg_catalog.pg_backend_pid()`, dbName, prefix)
	if err != nil {
		return err
	}
	if !terminated {
		return fmt.Errorf("customer PostgreSQL session termination unconfirmed")
	}
	return nil
}

func (e *Executor) postgresQuota(ctx context.Context, tenant string, payload json.RawMessage) (string, error) {
	var req struct {
		Database string   `json:"db_name"`
		Blocked  *bool    `json:"over_quota"`
		Restore  bool     `json:"restore"`
		Roles    []string `json:"roles"`
	}
	if err := json.Unmarshal(payload, &req); err != nil || req.Blocked == nil {
		return "", fmt.Errorf("invalid PostgreSQL quota input")
	}
	db, err := postgresIdentifier(req.Database)
	if err != nil {
		return "", err
	}
	roles := make([]string, 0, len(req.Roles))
	prefix := tenant + "_"
	for _, name := range req.Roles {
		role, err := postgresIdentifier(name)
		if err != nil || !strings.HasPrefix(name, prefix) || len(name) <= len(prefix) {
			return "", fmt.Errorf("invalid PostgreSQL quota role")
		}
		roles = append(roles, role)
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	admin, err := e.postgres.connect(ctx, postgresMaintenanceDB)
	if err != nil {
		return "", err
	}
	defer admin.close(ctx)
	if *req.Blocked {
		err = blockPostgresDatabase(ctx, admin, tenant, req.Database, db)
	} else {
		// Check live state as well so reconciliation can recover after a
		// successful remote change followed by a failed panel commit.
		restore := req.Restore
		if !restore {
			restore, err = postgresQuotaBlocked(ctx, admin, req.Database)
		}
		if err == nil && restore {
			connect := ""
			if len(roles) > 0 {
				connect = "GRANT CONNECT ON DATABASE " + db + " TO " + strings.Join(roles, ", ") + "; "
			}
			err = admin.exec(ctx, "BEGIN; "+connect+"ALTER DATABASE "+db+" RESET default_transaction_read_only; COMMIT")
		}
	}
	if err != nil {
		return "", fmt.Errorf("customer PostgreSQL quota operation failed")
	}
	return "customer PostgreSQL quota confirmed", nil
}
