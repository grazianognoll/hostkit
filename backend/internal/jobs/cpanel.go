package jobs

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/emanuele/hostkit/backend/internal/agentclient"
	"github.com/emanuele/hostkit/backend/internal/cpanel"
	"github.com/emanuele/hostkit/backend/internal/storage/repository"
)

func (w *Worker) importCPanelWeb(ctx context.Context, job repository.Job, payload JobPayload) error {
	fail := func(detail string) error {
		_, err := w.handleFailure(ctx, job, detail)
		return err
	}
	var input struct {
		ID string `json:"import_id"`
	}
	if job.Type != cpanel.WebJob || job.TenantID == nil || json.Unmarshal(payload.Input, &input) != nil || !cpanel.ValidID(input.ID) {
		return w.finish(ctx, job, repository.JobFailed, "invalid cPanel import job")
	}
	imports := w.store.CPanelImports()
	item, err := imports.ByID(ctx, input.ID)
	if err != nil || item.Status != "queued" || item.JobID == nil || *item.JobID != job.ID || item.TenantID == nil || *item.TenantID != *job.TenantID {
		return w.finish(ctx, job, repository.JobFailed, "cPanel import does not belong to this job and tenant")
	}
	tenant, err := w.store.Tenants().ByID(ctx, *item.TenantID)
	if err != nil || tenant.Status != "provisioning" && tenant.Status != "active" {
		return fail("cPanel import tenant is unavailable")
	}
	client, err := agentclient.ForTenant(ctx, w.store, w.defaultAgent, tenant)
	if err != nil {
		return fail("cPanel import agent is unavailable")
	}
	limits, err := repository.TenantResourceLimits(ctx, w.store, tenant.ID)
	if err != nil {
		return fail("cPanel import resource limits are unavailable")
	}
	var plan cpanel.Plan
	var websites map[int64]string
	if json.Unmarshal(item.Plan, &plan) != nil || json.Unmarshal([]byte(item.Websites), &websites) != nil || len(websites) == 0 || item.Checkpoint > len(websites)+2+plan.RestoreSteps() || item.Checkpoint < 0 {
		return w.finish(ctx, job, repository.JobFailed, "invalid cPanel website inventory")
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Hour)
	defer cancel()
	execute := func(action string, site int64) bool {
		raw, err := json.Marshal(map[string]any{"tenant_linux_user": tenant.SystemID, "unix_uid": tenant.UnixUID,
			"site_id": site, "import_id": item.ID, "disk_limit_mb": limits.DiskMB})
		if err != nil {
			return false
		}
		res, err := client.Execute(ctx, agentclient.ExecuteRequest{Action: action, Tenant: tenant.SystemID, JobID: job.ID, Payload: raw})
		return err == nil && res.Status == "ok"
	}
	advance := func(checkpoint int, action string, persist func(context.Context) error) error {
		return w.store.WithDatabaseTransaction(ctx, tenant.ID, func(ctx context.Context) error {
			if err := imports.Advance(ctx, item.ID, job, checkpoint); err != nil {
				return err
			}
			if persist != nil {
				if err := persist(ctx); err != nil {
					return err
				}
			}
			_, err := w.store.AuditLogs().Create(ctx, repository.AuditLog{
				ActorID: job.ActorID, ActorRole: repository.RoleAdmin, TenantID: &tenant.ID, Action: action, Target: item.ID, Result: "success", Metadata: "{}",
			})
			return err
		})
	}
	if item.Checkpoint < 1 {
		if !execute("create_linux_user", 0) {
			return fail("could not provision cPanel import tenant")
		}
		if err := advance(1, "cpanel.tenant.provision", nil); err != nil {
			return err
		}
	}
	if item.Checkpoint < 2 {
		if err := cpanel.PrepareWeb(ctx, tenant.SystemID, item.ID, plan.Account, websites, limits.DiskMB<<20, plan); err != nil {
			return fail("could not stage cPanel docroots within the tenant limits")
		}
		if err := advance(2, "cpanel.web.stage", nil); err != nil {
			return err
		}
	}
	for i, siteID := range slices.Sorted(maps.Keys(websites)) {
		checkpoint := i + 3
		if item.Checkpoint >= checkpoint {
			continue
		}
		site, err := w.store.Sites().ByID(ctx, siteID)
		if err != nil || site.TenantID != tenant.ID || site.DeploymentStatus != "draft" {
			return fail("cPanel destination must be a draft site of the import tenant")
		}
		if !execute("cpanel_copy_web", siteID) {
			return fail(fmt.Sprintf("could not copy files into draft site %d", siteID))
		}
		if err := advance(checkpoint, "cpanel.web.copy", nil); err != nil {
			return err
		}
	}
	detail := "website files copied to draft sites"
	if plan.RestoreMySQL {
		if err := w.restoreCPanelMySQL(ctx, client, tenant, item, job, plan, len(websites)+2, advance); err != nil {
			return fail(err.Error())
		}
		detail = "website files copied and MySQL restore completed; review operator items"
	}
	if plan.RestoreMail {
		offset := len(websites) + 2
		if plan.RestoreMySQL {
			offset += len(plan.Databases) + len(plan.DatabaseUsers)
		}
		if err := w.restoreCPanelMail(ctx, client, tenant, item, job, plan, offset, advance); err != nil {
			return fail(err.Error())
		}
		detail = "cPanel restore completed; review operator items and cutover requirements"
	}
	if candidates := plan.TLSCandidates(); len(candidates) > 0 {
		offset := len(websites) + 2 + plan.RestoreSteps() - len(candidates)
		if plan.RestoreCron {
			offset--
		}
		if err := w.restoreCPanelTLS(ctx, client, tenant, item, job, websites, candidates, offset, advance); err != nil {
			return fail(err.Error())
		}
		detail = "cPanel restore completed; review operator items and cutover requirements"
	}
	if final := len(websites) + 2 + plan.RestoreSteps(); plan.RestoreCron && item.Checkpoint < final {
		raw, err := cpanel.ReadCrontab(item.ID)
		if err != nil {
			return fail("could not read the staged cPanel crontab")
		}
		if err := advance(final, "cpanel.cron.restore", func(ctx context.Context) error {
			return w.restoreCPanelCron(ctx, tenant, item.ID, job.ActorID, plan.Account, websites, raw)
		}); err != nil {
			return err
		}
		detail = "cPanel restore completed; review imported cron jobs and other operator items"
	}

	return w.store.WithDatabaseTransaction(ctx, tenant.ID, func(ctx context.Context) error {
		if err := w.store.Tenants().ConfirmServiceStatus(ctx, tenant.ID, job.ID, "active"); err != nil {
			return err
		}
		return w.finish(ctx, job, repository.JobSucceeded, detail)
	})
}
