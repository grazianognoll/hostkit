package jobs

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/emanuele/hostkit/backend/internal/storage/repository"
)

type serviceMailbox struct {
	Address string `json:"address"`
	Active  bool   `json:"active"`
}

type serviceDomain struct {
	ID        int64            `json:"domain_id"`
	Name      string           `json:"name"`
	Active    bool             `json:"active"`
	Mailboxes []serviceMailbox `json:"mailboxes"`
}

type suspensionRequest struct {
	Status string `json:"status"`
	Reason string `json:"reason"`
}

func (w *Worker) suspensionInput(ctx context.Context, tenant repository.Tenant, jobID int64, req suspensionRequest) (json.RawMessage, string, error) {
	switch req.Status {
	case "active", "provisioning", "suspended":
	default:
		return nil, "", fmt.Errorf("invalid tenant service status")
	}
	domains, err := w.store.MailcowDomains().ListByTenantID(ctx, tenant.ID)
	if err != nil {
		return nil, "", err
	}
	boxes, err := w.store.MailcowMailboxes().ListByTenantID(ctx, tenant.ID)
	if err != nil {
		return nil, "", err
	}
	inventory := make([]serviceDomain, 0, len(domains))
	byID := make(map[int64]int, len(domains))
	for _, domain := range domains {
		if !domain.MailcowActive {
			byID[domain.ID] = -1
			continue
		}
		byID[domain.ID] = len(inventory)
		inventory = append(inventory, serviceDomain{ID: domain.ID, Name: domain.DomainName, Active: domain.MailcowActive})
	}
	for _, box := range boxes {
		i, ok := byID[box.MailcowDomainID]
		if !ok || box.TenantID != tenant.ID {
			return nil, "", fmt.Errorf("mailbox has inconsistent tenant ownership")
		}
		if i < 0 {
			continue
		}
		domain := &inventory[i]
		domain.Mailboxes = append(domain.Mailboxes, serviceMailbox{Address: box.LocalPart + "@" + domain.Name, Active: box.Active})
	}
	raw, err := json.Marshal(map[string]any{
		"tenant_linux_user": tenant.SystemID, "unix_uid": tenant.UnixUID,
		"job_id": jobID, "suspended": req.Status == "suspended", "domains": inventory,
	})
	return raw, req.Status, err
}

func (w *Worker) confirmBillingSuspension(ctx context.Context, tenant repository.Tenant, job repository.Job, status string, billing bool) error {
	store := w.store.Billing()
	state, err := store.StripeState(ctx, tenant.ID)
	if err != nil {
		return err
	}
	if !billing && !state.BillingSuspended(tenant) {
		return nil
	}
	state.SuspensionJob = 0
	if status == "suspended" {
		state.SuspensionJob = job.ID
	}
	if err := store.SaveStripeState(ctx, state); err != nil {
		return err
	}
	if !billing {
		return nil
	}
	const event = "billing.service.confirmed"
	data, err := json.Marshal(map[string]any{"job_id": job.ID, "status": status, "reason": "billing"})
	if err != nil {
		return err
	}
	now := time.Now().Unix()
	if _, err := w.store.AuditLogs().Create(ctx, repository.AuditLog{
		TenantID: &tenant.ID, ActorRole: "worker", ActorID: job.ActorID, Action: event, Target: fmt.Sprintf("job:%d", job.ID), Result: "success", Metadata: string(data),
	}); err != nil {
		return err
	}
	return store.Enqueue(ctx, repository.BillingEvent{ID: fmt.Sprintf("%s:%d", event, job.ID), Type: event, TenantID: tenant.ID, OccurredAt: now, Data: data})
}
