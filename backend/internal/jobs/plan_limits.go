package jobs

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/emanuele/hostkit/backend/internal/agentclient"
	"github.com/emanuele/hostkit/backend/internal/storage/repository"
)

const PlanDatabaseQuotaAction = "tenant_plan_database_quota"
const PlanMailQuotaAction = "tenant_plan_mail_quota"

func (w *Worker) applyPlanDatabaseQuota(ctx context.Context, tenant repository.Tenant, client *agentclient.Client, payload JobPayload) error {
	var input struct {
		ID int64 `json:"database_id"`
	}
	if json.Unmarshal(payload.Input, &input) != nil || input.ID < 1 {
		return fmt.Errorf("invalid plan database target")
	}
	db, err := w.store.ManagedDatabases().ByID(ctx, input.ID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if db.TenantID != tenant.ID {
		return fmt.Errorf("plan database outside job tenant")
	}
	if tenant.Status == "suspended" && db.Engine == "mysql" {
		return nil
	}
	return w.measureDatabase(ctx, client, tenant, db, w.quotaResumePercent)
}

func (w *Worker) applyPlanMailQuota(ctx context.Context, tenant repository.Tenant, client *agentclient.Client, payload JobPayload) error {
	var input struct {
		ID int64 `json:"domain_id"`
	}
	if json.Unmarshal(payload.Input, &input) != nil || input.ID < 1 {
		return fmt.Errorf("invalid plan mail domain target")
	}
	domain, err := w.store.MailcowDomains().ByID(ctx, input.ID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if domain.TenantID != tenant.ID {
		return fmt.Errorf("plan mail domain outside job tenant")
	}
	verified, err := w.store.MailcowDomains().VerifiedOwnership(ctx, tenant.ID, domain.DomainName, false)
	if err != nil {
		return err
	}
	if !domain.MailcowActive || !verified {
		return nil
	}
	limits, err := repository.EffectiveLimits(ctx, w.store, tenant.ID)
	if err != nil {
		return err
	}
	boxes, err := w.store.MailcowMailboxes().ListByDomainID(ctx, domain.ID)
	if err != nil {
		return err
	}
	domainQuota, mailboxQuota, mailboxes, aliases := repository.MailDomainLimits(domain, limits)
	for _, box := range boxes {
		if box.TenantID != tenant.ID || box.MailcowDomainID != domain.ID {
			return fmt.Errorf("plan mailbox outside job domain")
		}
	}
	quotas := repository.PlanMailboxQuotas(boxes, domainQuota, mailboxQuota)
	applyBoxes := func(phase string) error {
		for _, box := range boxes {
			_, err := executeDatabaseReconcile(ctx, client, tenant.SystemID, "mailcow_apply_plan_quota", map[string]any{
				"domain": domain.DomainName, "domain_id": domain.ID, "mailbox": box.LocalPart + "@" + domain.DomainName,
				"quota_mb": quotas[box.ID], "phase": phase,
			})
			if err != nil {
				return err
			}
		}
		return nil
	}
	if err := applyBoxes("lower"); err != nil {
		return err
	}
	_, err = executeDatabaseReconcile(ctx, client, tenant.SystemID, "mailcow_apply_plan_quota", map[string]any{
		"domain": domain.DomainName, "domain_id": domain.ID, "quota_mb": max(domainQuota, len(boxes)),
		"mailbox_quota_mb": mailboxQuota, "max_mailboxes": mailboxes, "max_aliases": aliases,
	})
	if err != nil {
		return err
	}
	return applyBoxes("raise")
}

func PlanContainerInput() map[string]any {
	return map[string]any{"cpu_cores": 0, "memory_mb": 0, "plan_reapply": true}
}

func (w *Worker) enqueueDeferredPlan(ctx context.Context, tenant repository.Tenant, actor int64) error {
	pending, err := w.store.Plans().TakeDeferred(ctx, tenant.ID)
	if err != nil || !pending {
		return err
	}
	enqueue := func(action string, input any) error {
		raw, err := json.Marshal(input)
		if err != nil {
			return err
		}
		payload, err := json.Marshal(JobPayload{Action: action, Input: raw})
		if err != nil {
			return err
		}
		_, err = w.store.Jobs().Create(ctx, repository.Job{Type: "agent_action", ActorID: actor, TenantID: &tenant.ID,
			Payload: string(payload), Status: repository.JobPending, MaxAttempts: ActionMaxAttempts(action)})
		return err
	}
	if err := enqueue("set_container_limits", PlanContainerInput()); err != nil {
		return err
	}
	dbs, err := w.store.ManagedDatabases().ListByTenantID(ctx, tenant.ID)
	if err != nil {
		return err
	}
	for _, db := range dbs {
		if db.TenantID != tenant.ID {
			return fmt.Errorf("plan database outside job tenant")
		}
		if db.Engine == "mysql" && (db.Status == "active" || db.Status == "over_quota") {
			if err := enqueue(PlanDatabaseQuotaAction, map[string]any{"database_id": db.ID}); err != nil {
				return err
			}
		}
	}
	return nil
}

func (w *Worker) deferPlanJob(ctx context.Context, job repository.Job, tenant repository.Tenant) error {
	return w.store.WithDatabaseTransaction(ctx, tenant.ID, func(ctx context.Context) error {
		if err := w.store.Plans().DeferUntilResume(ctx, tenant.ID); err != nil {
			return err
		}
		return w.finish(ctx, job, repository.JobSucceeded, "plan updates deferred until tenant resumes")
	})
}
