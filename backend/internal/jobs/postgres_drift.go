package jobs

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/emanuele/hostkit/backend/internal/agentclient"
	"github.com/emanuele/hostkit/backend/internal/storage/repository"
)

const postgresObjectInventory = "postgres_objects"
const postgresObjectRepairAction = "tenant_postgres_object_grants"

type postgresObjectGrant struct {
	ID        int64
	Privilege string
}

func postgresObjectPrivileges(privilege, kind string) string {
	switch kind {
	case "sequence", "default_sequence":
		switch privilege {
		case "ALL":
			return "SELECT,UPDATE,USAGE"
		case "SELECT":
			return "SELECT"
		case "INSERT":
			return "USAGE"
		case "UPDATE":
			return "UPDATE,USAGE"
		}
	case "table", "default_table":
		switch privilege {
		case "ALL":
			return "DELETE,INSERT,SELECT,UPDATE"
		case "SELECT", "INSERT", "UPDATE", "DELETE":
			return privilege
		}
	}
	return "absent"
}

func postgresObjectGrantKey(resource string) (string, string, bool) {
	parts := strings.SplitN(resource, ":", 4)
	if len(parts) != 4 || parts[3] == "" || postgresObjectPrivileges("ALL", parts[2]) == "absent" {
		return "", "", false
	}
	return "grant:" + parts[0] + ":" + parts[1], parts[2], true
}

func postgresObjectRepair(desired inventoryTarget, d repository.Drift) (string, map[string]any) {
	key, _, ok := postgresObjectGrantKey(d.Resource)
	grant := desired.PostgresObjectGrants[key]
	if !ok || grant.ID <= 0 {
		return "", nil
	}
	actual := strings.Split(d.Actual, ",")
	for _, privilege := range strings.Split(d.Expected, ",") {
		if !slices.Contains(actual, privilege) {
			return postgresObjectRepairAction, map[string]any{"grant_id": grant.ID}
		}
	}
	return "", nil
}

func (w *Worker) repairPostgresObjects(ctx context.Context, tenant repository.Tenant, client *agentclient.Client, p JobPayload) error {
	var input struct {
		GrantID int64 `json:"grant_id"`
	}
	if p.ReconcileDriftID < 1 || json.Unmarshal(p.Input, &input) != nil || input.GrantID < 1 {
		return fmt.Errorf("invalid PostgreSQL object repair")
	}
	return w.store.WithDatabaseTransaction(ctx, tenant.ID, func(ctx context.Context) error {
		current, err := w.store.Tenants().ByID(ctx, tenant.ID)
		if err != nil {
			return err
		}
		if (current.Status != "active" && current.Status != "suspended") || !sameAgent(tenant.AgentID, current.AgentID) {
			return errRepairSuperseded
		}
		drift, err := w.store.Drift().ByID(ctx, tenant.ID, p.ReconcileDriftID)
		if err != nil {
			return err
		}
		grant, err := w.store.ManagedDatabaseGrants().ByID(ctx, input.GrantID)
		if errors.Is(err, sql.ErrNoRows) {
			return errRepairSuperseded
		}
		if err != nil {
			return err
		}
		if grant.Status != "active" || drift.Kind != postgresObjectInventory || drift.ResolvedAt != nil {
			return errRepairSuperseded
		}
		db, err := w.store.ManagedDatabases().ByID(ctx, grant.DatabaseID)
		if err != nil {
			return err
		}
		user, err := w.store.ManagedDatabaseUsers().ByID(ctx, grant.UserID)
		if err != nil {
			return err
		}
		key, kind, ok := postgresObjectGrantKey(drift.Resource)
		if !ok || key != "grant:"+db.DBName+":"+user.Username || db.TenantID != tenant.ID ||
			user.TenantID != tenant.ID || db.Engine != "postgres" || user.Engine != "postgres" ||
			(db.Status != "active" && db.Status != "over_quota") || user.Status != "active" ||
			drift.Expected != postgresObjectPrivileges(grant.Privilege, kind) {
			return errRepairSuperseded
		}
		_, err = executeDatabaseReconcile(ctx, client, current.SystemID, "postgres_repair_object_grants",
			map[string]any{"db_name": db.DBName, "username": user.Username, "privilege": grant.Privilege})
		return err
	})
}
