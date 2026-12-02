package jobs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/emanuele/hostkit/backend/internal/agentclient"
	"github.com/emanuele/hostkit/backend/internal/cpanel"
	"github.com/emanuele/hostkit/backend/internal/storage/repository"
)

func (w *Worker) restoreCPanelMySQL(ctx context.Context, client *agentclient.Client, tenant repository.Tenant,
	item repository.CPanelImport, job repository.Job, plan cpanel.Plan, checkpoint int,
	advance func(int, string, func(context.Context) error) error) error {
	execute := func(action string, input map[string]any) (string, bool) {
		input["tenant_linux_user"], input["unix_uid"], input["import_id"] = tenant.SystemID, tenant.UnixUID, item.ID
		raw, err := json.Marshal(input)
		if err != nil {
			return "", false
		}
		res, err := client.Execute(ctx, agentclient.ExecuteRequest{Action: action, Tenant: tenant.SystemID, JobID: job.ID, Payload: raw})
		return res.Output, err == nil && res.Status == "ok"
	}
	limits, err := repository.EffectiveLimits(ctx, w.store, tenant.ID)
	if err != nil || len(plan.Databases) > limits.Get("max_databases") || len(plan.DatabaseUsers) > limits.Get("max_database_users") {
		return errors.New("cPanel MySQL inventory exceeds current plan limits")
	}
	for _, source := range plan.Databases {
		checkpoint++
		if item.Checkpoint >= checkpoint {
			continue
		}
		target := plan.DatabaseMapping[source]
		if _, ok := execute("cpanel_import_mysql", map[string]any{"source": source, "db_name": target}); !ok {
			return fmt.Errorf("could not restore MySQL database %s; review the staging state", target)
		}
		if err := advance(checkpoint, "cpanel.mysql.database", func(ctx context.Context) error {
			_, err := w.store.ManagedDatabases().CreateWithinLimit(ctx, repository.ManagedDatabase{
				TenantID: tenant.ID, Engine: "mysql", DBName: target, Status: "active", SizeLimitMB: min(256, limits.Get("max_database_size_mb")),
			}, limits.Get("max_databases"))
			return err
		}); err != nil {
			return fmt.Errorf("could not record restored MySQL database %s", target)
		}
	}
	if len(plan.DatabaseUsers) == 0 || item.Checkpoint >= checkpoint+len(plan.DatabaseUsers) {
		return nil
	}
	databases, err := w.store.ManagedDatabases().ListByTenantID(ctx, tenant.ID)
	if err != nil {
		return errors.New("could not load restored MySQL databases")
	}
	dbIDs := make(map[string]int64)
	for _, db := range databases {
		if db.TenantID == tenant.ID && db.Engine == "mysql" && db.Status == "active" {
			dbIDs[db.DBName] = db.ID
		}
	}
	accounts, err := cpanel.ReadMySQLAccounts(tenant.SystemID, item.ID)
	if err != nil {
		return errors.New("could not read staged MySQL account metadata")
	}
	var report []string
	if json.Unmarshal(item.RestoreReport, &report) != nil {
		return errors.New("invalid cPanel restore report")
	}
	for _, source := range plan.DatabaseUsers {
		checkpoint++
		if item.Checkpoint >= checkpoint {
			continue
		}
		target := plan.DatabaseUserMapping[source]
		account := accounts[source]
		result, ok := execute("cpanel_mysql_user", map[string]any{"username": target, "plugin": account.Plugin, "hash": account.Hash})
		if !ok || result != "complete" && result != "reset required" {
			return fmt.Errorf("could not provision MySQL user %s; review the staging state", target)
		}
		if result == "reset required" {
			report = append(report, "Set a new MySQL password for "+target+".")
		}
		grants := make(map[string]string)
		for _, grant := range account.Grants {
			db := plan.DatabaseMapping[grant.Database]
			if dbIDs[db] == 0 {
				continue
			}
			if prior, exists := grants[db]; exists && prior != grant.Privilege {
				grants[db] = ""
			} else {
				grants[db] = grant.Privilege
			}
		}
		if len(grants) == 0 {
			report = append(report, "Review archived MySQL grants for "+target+".")
		}
		for db, privilege := range grants {
			if privilege == "" {
				report = append(report, "Review multiple MySQL privileges for "+target+" on "+db+".")
				continue
			}
			if _, ok := execute("mysql_grant", map[string]any{"username": target, "db_name": db, "privilege": privilege}); !ok {
				return fmt.Errorf("could not grant MySQL access for %s", target)
			}
		}
		if err := advance(checkpoint, "cpanel.mysql.user", func(ctx context.Context) error {
			user, err := w.store.ManagedDatabaseUsers().Create(ctx, repository.ManagedDatabaseUser{
				TenantID: tenant.ID, Engine: "mysql", Username: target, Status: "active", CredentialsResetRequired: result == "reset required",
			})
			if err != nil {
				return err
			}
			for db, privilege := range grants {
				if privilege == "" {
					continue
				}
				if _, err := w.store.ManagedDatabaseGrants().Create(ctx, repository.ManagedDatabaseGrant{
					DatabaseID: dbIDs[db], UserID: user.ID, Privilege: privilege, Status: "active",
				}); err != nil {
					return err
				}
			}
			raw, err := json.Marshal(report)
			if err != nil {
				return err
			}
			return w.store.CPanelImports().SetRestoreReport(ctx, item.ID, string(raw))
		}); err != nil {
			return fmt.Errorf("could not record MySQL user %s", target)
		}
	}
	return nil
}
