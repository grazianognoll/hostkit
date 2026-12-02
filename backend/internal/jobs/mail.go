package jobs

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/emanuele/hostkit/backend/internal/storage/repository"
)

func (w *Worker) confirmMailOperation(ctx context.Context, tenantID int64, payload JobPayload, output string) error {
	var input struct {
		Domain         string `json:"domain"`
		MailboxID      int64  `json:"mailbox_id"`
		Mailbox        string `json:"mailbox"`
		Password       string `json:"password"`
		RecreateSource string `json:"recreate_source"`
	}
	if err := json.Unmarshal(payload.Input, &input); err != nil {
		return err
	}
	if payload.Action == "mailcow_sync_aliases" && input.Domain == "none" {
		return nil
	}
	repo := w.store.MailcowDomains()
	domain, err := repo.ByDomainName(ctx, input.Domain)
	if err != nil || domain.TenantID != tenantID {
		return fmt.Errorf("cannot confirm mail domain ownership")
	}
	switch payload.Action {
	case "mailcow_add_domain":
		domain.MailcowActive = true
		_, err = repo.Update(ctx, domain)
		return err
	case "mailcow_add_mailbox":
		if err := w.store.MailcowMailboxes().ConfirmProvisioned(ctx, tenantID, domain.ID, input.MailboxID); err != nil {
			return err
		}
		return w.store.Drift().ClearCredentialReset(ctx, tenantID, "mail", "mailbox:"+input.Mailbox, false)
	case "mailcow_edit_mailbox":
		if input.Password != "" {
			if err := w.store.MailcowMailboxes().SetCredentialReset(ctx, tenantID, input.MailboxID, false); err != nil {
				return err
			}
			return w.store.Drift().ClearCredentialReset(ctx, tenantID, "mail", "mailbox:"+input.Mailbox, false)
		}
	case "mailcow_delete_mailbox":
		if err := w.store.Drift().ClearCredentialReset(ctx, tenantID, "mail", "mailbox:"+input.Mailbox, false); err != nil {
			return err
		}
		if input.MailboxID != 0 {
			return w.store.MailcowMailboxes().DeleteByID(ctx, input.MailboxID)
		}
	case "mailcow_delete_domain":
		return repo.DeleteByID(ctx, domain.ID)
	case "mailcow_sync_aliases":
		var result struct {
			Managed map[string]int `json:"managed_aliases"`
			Errors  []string       `json:"errors"`
		}
		if json.Unmarshal([]byte(output), &result) != nil || result.Managed == nil {
			return fmt.Errorf("invalid alias reconciliation result")
		}
		for source, id := range result.Managed {
			_, host, _ := strings.Cut(source, "@")
			if host != domain.DomainName || id <= 0 {
				return fmt.Errorf("invalid managed alias in reconciliation result")
			}
		}
		if input.RecreateSource != "" {
			if len(result.Errors) != 0 || len(result.Managed) != 1 || result.Managed[input.RecreateSource] <= 0 {
				return fmt.Errorf("invalid alias recreation result")
			}
			return repo.ReplaceManagedAlias(ctx, tenantID, domain.ID, input.RecreateSource, result.Managed[input.RecreateSource])
		}
		if err := repo.SaveManagedAliases(ctx, tenantID, domain.ID, result.Managed); err != nil {
			return err
		}
		if len(result.Errors) != 0 {
			return fmt.Errorf("mailcow alias sync: %s", strings.Join(result.Errors, "; "))
		}
	}
	return nil
}

func (w *Worker) scopeAliasSync(ctx context.Context, domain repository.MailcowDomain) (json.RawMessage, error) {
	managed, err := w.store.MailcowDomains().ManagedAliases(ctx, domain.ID)
	if err != nil {
		return nil, err
	}
	rules, err := w.store.EmailForwardRules().ListByTenantID(ctx, domain.TenantID)
	if err != nil {
		return nil, err
	}
	var desired []map[string]any
	for _, rule := range rules {
		source := strings.ToLower(strings.TrimSpace(rule.Source))
		_, host, _ := strings.Cut(source, "@")
		if host != domain.DomainName {
			continue
		}
		desired = append(desired, map[string]any{"source": source, "destination": rule.Destination, "active": rule.Enabled})
	}
	return json.Marshal(map[string]any{"domain": domain.DomainName, "domain_id": domain.ID, "managed_aliases": managed, "aliases": desired})
}
