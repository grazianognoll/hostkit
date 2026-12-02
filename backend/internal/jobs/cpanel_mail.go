package jobs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/emanuele/hostkit/backend/internal/agentclient"
	"github.com/emanuele/hostkit/backend/internal/cpanel"
	"github.com/emanuele/hostkit/backend/internal/storage/repository"
)

func (w *Worker) restoreCPanelMail(ctx context.Context, client *agentclient.Client, tenant repository.Tenant,
	item repository.CPanelImport, job repository.Job, plan cpanel.Plan, checkpoint int,
	advance func(int, string, func(context.Context) error) error) error {
	execute := func(action string, raw json.RawMessage) (string, bool) {
		res, err := client.Execute(ctx, agentclient.ExecuteRequest{Action: action, Tenant: tenant.SystemID, JobID: job.ID, Payload: raw})
		return res.Output, err == nil && res.Status == "ok"
	}
	item, err := w.store.CPanelImports().ByID(ctx, item.ID)
	if err != nil {
		return errors.New("could not load cPanel mail progress")
	}
	var report []string
	if json.Unmarshal(item.RestoreReport, &report) != nil {
		return errors.New("invalid cPanel restore report")
	}
	limits, err := repository.EffectiveLimits(ctx, w.store, tenant.ID)
	if err != nil {
		return errors.New("could not load cPanel mail plan limits")
	}
	for _, hostname := range plan.MailDomains() {
		domain, err := w.store.MailcowDomains().ByDomainName(ctx, hostname)
		if err != nil || domain.TenantID != tenant.ID || !domain.OwnershipOverride {
			return errors.New("cPanel mail domain reservation is unavailable")
		}
		domainQuota, maxBoxQuota, maxBoxes, maxAliases := repository.MailDomainLimits(domain, limits)
		checkpoint++
		if item.Checkpoint < checkpoint {
			raw, _ := json.Marshal(map[string]any{"domain": hostname, "domain_id": domain.ID, "quota_mb": domainQuota,
				"mailbox_quota_mb": maxBoxQuota, "max_mailboxes": maxBoxes, "max_aliases": maxAliases})
			if _, ok := execute("mailcow_add_domain", raw); !ok {
				return fmt.Errorf("could not provision cPanel mail domain %s", hostname)
			}
			if err := advance(checkpoint, "cpanel.mail.domain", func(ctx context.Context) error {
				domain.MailcowActive = true
				_, err := w.store.MailcowDomains().Update(ctx, domain)
				return err
			}); err != nil {
				return errors.New("could not record cPanel mail domain")
			}
		}
		boxes, err := w.store.MailcowMailboxes().ListByDomainID(ctx, domain.ID)
		if err != nil {
			return errors.New("could not load cPanel mailbox reservations")
		}
		boxByLocal := make(map[string]repository.MailcowMailbox)
		for _, box := range boxes {
			if box.TenantID == tenant.ID && box.MailcowDomainID == domain.ID {
				boxByLocal[box.LocalPart] = box
			}
		}
		quotas := repository.PlanMailboxQuotas(boxes, domainQuota, maxBoxQuota)
		for _, source := range plan.Mailboxes {
			_, host, _ := strings.Cut(source.Address, "@")
			if host != hostname {
				continue
			}
			checkpoint++
			if item.Checkpoint >= checkpoint {
				continue
			}
			local, mappedHost, _ := strings.Cut(plan.MailboxMapping[source.Address], "@")
			box, ok := boxByLocal[local]
			quota := quotas[box.ID]
			if !ok || mappedHost != hostname || quota <= 0 {
				return errors.New("cPanel mailbox reservation is unavailable")
			}
			hash, err := cpanel.ReadMailShadow(tenant.SystemID, item.ID, source.Address)
			if err != nil {
				return errors.New("could not read cPanel mail credentials")
			}
			raw, _ := json.Marshal(map[string]any{
				"tenant_linux_user": tenant.SystemID, "unix_uid": tenant.UnixUID, "import_id": item.ID,
				"domain": hostname, "domain_id": domain.ID, "local_part": local, "mailbox_id": box.ID,
				"source": source.Address, "maildir": source.Maildir, "hash": hash, "quota_mb": quota,
			})
			result, ok := execute("cpanel_import_mailbox", raw)
			if !ok || result != "complete" && result != "reset required" {
				return fmt.Errorf("could not restore cPanel mailbox %s; check mail backend and import staging", plan.MailboxMapping[source.Address])
			}
			if result == "reset required" {
				report = append(report, "Set a new password for "+plan.MailboxMapping[source.Address]+".")
			}
			if err := advance(checkpoint, "cpanel.mail.mailbox", func(ctx context.Context) error {
				if err := w.store.MailcowMailboxes().ConfirmProvisioned(ctx, tenant.ID, domain.ID, box.ID); err != nil {
					return err
				}
				if err := w.store.MailcowMailboxes().SetCredentialReset(ctx, tenant.ID, box.ID, result == "reset required"); err != nil {
					return err
				}
				encoded, err := json.Marshal(report)
				if err != nil {
					return err
				}
				return w.store.CPanelImports().SetRestoreReport(ctx, item.ID, string(encoded))
			}); err != nil {
				return errors.New("could not record cPanel mailbox")
			}
		}
		checkpoint++
		if item.Checkpoint >= checkpoint {
			continue
		}
		raw, err := w.scopeAliasSync(ctx, domain)
		if err != nil {
			return errors.New("could not load cPanel forwarding rules")
		}
		output, ok := execute("mailcow_sync_aliases", raw)
		if !ok {
			return fmt.Errorf("could not provision forwarding rules for %s", hostname)
		}
		var result struct {
			Managed map[string]int `json:"managed_aliases"`
			Errors  []string       `json:"errors"`
		}
		if json.Unmarshal([]byte(output), &result) != nil || result.Managed == nil {
			return fmt.Errorf("could not confirm forwarding rules for %s", hostname)
		}
		encoded, _ := json.Marshal(map[string]any{"managed_aliases": result.Managed})
		persist := func(ctx context.Context) error {
			return w.confirmMailOperation(ctx, tenant.ID, JobPayload{Action: "mailcow_sync_aliases", Input: raw}, string(encoded))
		}
		if len(result.Errors) != 0 {
			// Keep successfully claimed aliases so a retry can reconcile
			// them without adopting an unmanaged provider resource.
			if err := w.store.WithDatabaseTransaction(ctx, tenant.ID, persist); err != nil {
				return errors.New("could not record completed cPanel mail aliases")
			}
			return fmt.Errorf("some forwarding rules need review for %s", hostname)
		}
		if err := advance(checkpoint, "cpanel.mail.aliases", persist); err != nil {
			return errors.New("could not record cPanel mail alias checkpoint")
		}
	}
	return nil
}
