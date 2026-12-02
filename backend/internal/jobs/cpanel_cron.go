package jobs

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/emanuele/hostkit/backend/internal/cpanel"
	"github.com/emanuele/hostkit/backend/internal/cronjobs"
	"github.com/emanuele/hostkit/backend/internal/storage/repository"
)

func (w *Worker) restoreCPanelCron(ctx context.Context, tenant repository.Tenant, importID string, actor int64, account string, websites map[int64]string, raw []byte) error {
	record, err := w.store.CPanelImports().ByID(ctx, importID)
	if err != nil {
		return err
	}
	var report []string
	if json.Unmarshal(record.RestoreReport, &report) != nil {
		return fmt.Errorf("invalid cPanel restore report")
	}
	roots := make(map[string]int64)
	seen := make(map[string]bool)
	for id, root := range websites {
		site, err := w.store.Sites().ByID(ctx, id)
		if err != nil || site.TenantID != tenant.ID || site.DeploymentStatus != "draft" {
			return fmt.Errorf("cPanel cron destination must be a draft site of the import tenant")
		}
		if seen[root] {
			roots[root] = 0
		} else if site.Runtime == "php" || site.Runtime == "node" {
			roots[root] = id
		}
		seen[root] = true
	}
	limits, err := repository.EffectiveLimits(ctx, w.store, tenant.ID)
	if err != nil {
		return err
	}
	repo := w.store.Cron()
	count, err := repo.Count(ctx, tenant.ID)
	if err != nil {
		return err
	}
	now := time.Now()
	entries, followup := cpanel.ConvertCrontab(raw, account, roots, now, max(0, limits.Get("max_cron_jobs")-count))
	for _, entry := range entries {
		command, err := w.secrets.Seal([]byte(entry.Command), cronjobs.CommandAAD(tenant.ID))
		if err != nil {
			return err
		}
		item, err := repo.Create(ctx, repository.CronJob{
			TenantID: tenant.ID, SiteID: &entry.SiteID, Schedule: entry.Schedule, Command: command,
			Timezone: "UTC", Timeout: 60, NextAt: entry.NextAt, CreatedAt: now.Unix(),
		})
		if err != nil {
			return err
		}
		_, err = w.store.AuditLogs().Create(ctx, repository.AuditLog{
			ActorID: actor, ActorRole: repository.RoleAdmin, TenantID: &tenant.ID, Action: "cron.create",
			Target: fmt.Sprint(item.ID), Result: "success", Metadata: fmt.Sprintf(`{"crontab_line":%d}`, entry.Line),
		})
		if err != nil {
			return err
		}
	}
	encoded, err := json.Marshal(append(report, followup...))
	if err != nil {
		return err
	}
	return w.store.CPanelImports().SetRestoreReport(ctx, importID, string(encoded))
}
