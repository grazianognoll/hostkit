package actions

import (
	"context"
	"fmt"
	"os"
	"strings"
)

func (e *Executor) applyPostgresSuspension(ctx context.Context, tenant string, suspend bool, state *suspensionState) error {
	if len(state.PostgresRoles) == 0 && (!suspend || os.Getenv("HOSTKIT_CUSTOMER_PG_PASSWORD") == "") {
		return nil
	}
	admin, err := e.postgres.connect(ctx, postgresMaintenanceDB)
	if err != nil {
		return err
	}
	defer admin.close(ctx)
	prefix := tenant + "_"
	roles, err := admin.tenantRoles(ctx, prefix)
	if err != nil {
		return fmt.Errorf("read customer PostgreSQL tenant roles failed")
	}
	if state.PostgresRoles == nil {
		state.PostgresRoles = make(map[string]bool)
	}
	for name, login := range roles {
		user, err := postgresIdentifier(name)
		if err != nil || !strings.HasPrefix(name, prefix) || len(name) <= len(prefix) {
			return fmt.Errorf("unexpected PostgreSQL tenant role")
		}
		if suspend {
			if _, known := state.PostgresRoles[name]; !known {
				state.PostgresRoles[name] = login
				if err := e.writeSuspension(*state); err != nil {
					return err
				}
			}
			if err := admin.exec(ctx, "ALTER ROLE "+user+" NOLOGIN"); err != nil {
				return fmt.Errorf("lock customer PostgreSQL role failed")
			}
		} else if state.PostgresRoles[name] {
			if err := admin.exec(ctx, "ALTER ROLE "+user+" LOGIN"); err != nil {
				return fmt.Errorf("unlock customer PostgreSQL role failed")
			}
		}
	}
	if suspend {
		if err := admin.exec(ctx, "SELECT pg_catalog.pg_terminate_backend(pid) FROM pg_catalog.pg_stat_activity WHERE pg_catalog.left(usename, pg_catalog.length($1))=$1", prefix); err != nil {
			return fmt.Errorf("terminate customer PostgreSQL sessions failed")
		}
	}
	return nil
}
