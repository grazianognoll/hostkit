package jobs

import (
	"context"
	"encoding/json"
	"fmt"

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

func (w *Worker) suspensionInput(ctx context.Context, tenant repository.Tenant, jobID int64, input json.RawMessage) (json.RawMessage, string, error) {
	var req struct {
		Status string `json:"status"`
	}
	if err := json.Unmarshal(input, &req); err != nil {
		return nil, "", err
	}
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
