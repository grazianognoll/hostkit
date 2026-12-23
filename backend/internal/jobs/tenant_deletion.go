package jobs

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/emanuele/hostkit/backend/internal/agentclient"
	"github.com/emanuele/hostkit/backend/internal/cpanel"
	"github.com/emanuele/hostkit/backend/internal/dnsprovider"
	"github.com/emanuele/hostkit/backend/internal/placement"
	"github.com/emanuele/hostkit/backend/internal/secretbox"
	"github.com/emanuele/hostkit/backend/internal/storage/repository"
)

type SubscriptionCanceler interface {
	CancelTenantSubscription(context.Context, repository.StripeState, bool) error
}

func (w *Worker) ConfigureTenantDeletion(cooldown time.Duration, billing SubscriptionCanceler, atPeriodEnd bool) {
	w.deletionCooldown, w.deletionBilling, w.deletionAtPeriodEnd = cooldown, billing, atPeriodEnd
}

type tenantCleanupStep struct {
	name string
	run  func(context.Context) error
}

func (w *Worker) deleteTenant(ctx context.Context, job repository.Job) error {
	if job.TenantID == nil {
		return w.finish(ctx, job, repository.JobDead, "tenant deletion requires a tenant")
	}
	repo := w.store.Deletions()
	d, err := repo.Get(ctx, *job.TenantID)
	if err != nil {
		return err
	}
	if d.JobID != job.ID {
		return w.finish(ctx, job, repository.JobDead, "tenant deletion job does not own the operation")
	}
	fail := func(step string, err error) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		w.logger.Error("tenant deletion step failed", "tenant", *job.TenantID, "job", job.ID, "step", step, "error", err)
		d.FailedStep = step
		return repo.Record(ctx, job, d)
	}
	tenant, err := w.store.Tenants().ByID(ctx, *job.TenantID)
	if err != nil {
		return fail("load tenant", err)
	}
	if tenant.Status != "deleting" {
		return fail("load tenant", errors.New("tenant is not deleting"))
	}
	if job.Attempts > job.MaxAttempts {
		return fail("worker lease", errors.New("worker lease expired on the final attempt"))
	}
	execute := func(ctx context.Context, action string, fields any) error {
		input, err := json.Marshal(fields)
		if err != nil {
			return err
		}
		client, err := agentclient.ForTenant(ctx, w.store, w.defaultAgent, tenant)
		if err != nil {
			return err
		}
		result, err := client.Execute(ctx, agentclient.ExecuteRequest{Tenant: tenant.SystemID, JobID: job.ID, Action: action, Payload: input})
		if err != nil {
			return err
		}
		if result.Status != "ok" {
			return errors.New("agent did not confirm the operation")
		}
		return nil
	}
	steps := []tenantCleanupStep{
		{"suspend services", func(ctx context.Context) error {
			input, _, err := w.suspensionInput(ctx, tenant, job.ID, suspensionRequest{Status: "suspended"})
			if err != nil {
				return err
			}
			return execute(ctx, "tenant_deletion_suspend", input)
		}},
		{"cron jobs", func(ctx context.Context) error {
			return repo.DeleteCron(ctx, job)
		}},
		{"notifications", func(ctx context.Context) error {
			tick := time.NewTicker(time.Second)
			defer tick.Stop()
			for {
				draining, err := repo.DeleteNotifications(ctx, job, time.Now().Unix())
				if err != nil || !draining {
					return err
				}
				select {
				case <-ctx.Done():
					return ctx.Err()
				case <-tick.C:
				}
			}
		}},
		{"backups", func(ctx context.Context) error {
			if d.Backups == "keep" {
				return nil
			}
			password, err := backupPassword(ctx, w.store, w.secrets, tenant, false)
			if errors.Is(err, sql.ErrNoRows) {
				return nil
			}
			if err != nil {
				return err
			}
			return execute(ctx, "backup_purge", map[string]string{"repository_password": password})
		}},
		{"managed DNS", func(ctx context.Context) error {
			_, err := TenantDeletionDNS(ctx, w.store, w.secrets, tenant.ID, true)
			return err
		}},
		{"mail", func(ctx context.Context) error {
			domains, err := w.store.MailcowDomains().ListByTenantID(ctx, tenant.ID)
			if err != nil {
				return err
			}
			for _, domain := range domains {
				if domain.TenantID != tenant.ID {
					return errors.New("mail domain ownership mismatch")
				}
				aliases, err := w.store.MailcowDomains().ManagedAliases(ctx, domain.ID)
				if err != nil {
					return err
				}
				boxes, err := w.store.MailcowMailboxes().ConfirmedLocalParts(ctx, tenant.ID, domain.ID)
				if err != nil {
					return err
				}
				for i := range boxes {
					boxes[i] += "@" + domain.DomainName
				}
				if err := execute(ctx, "mailcow_delete_domain", map[string]any{"domain": domain.DomainName, "domain_id": domain.ID, "managed_aliases": aliases, "managed_mailboxes": boxes}); err != nil {
					return fmt.Errorf("mail domain %d: %w", domain.ID, err)
				}
			}
			return nil
		}},
		{"databases", func(ctx context.Context) error {
			databases, err := w.store.ManagedDatabases().ListByTenantID(ctx, tenant.ID)
			if err != nil {
				return err
			}
			for _, db := range databases {
				if err := w.deleteDatabaseResource(ctx, tenant.ID, DatabaseTarget{Kind: "database", ID: db.ID}, db.Engine+"_drop_database", execute); err != nil {
					return err
				}
			}
			users, err := w.store.ManagedDatabaseUsers().ListByTenantID(ctx, tenant.ID)
			if err != nil {
				return err
			}
			for _, user := range users {
				if err := w.deleteDatabaseResource(ctx, tenant.ID, DatabaseTarget{Kind: "user", ID: user.ID}, user.Engine+"_drop_user", execute); err != nil {
					return err
				}
			}
			return nil
		}},
		{"billing", func(ctx context.Context) error {
			state, err := w.store.Billing().StripeState(ctx, tenant.ID)
			if err != nil || (state.SubscriptionID == "" && (state.CheckoutKey == "" || state.CustomerID == "")) {
				return err
			}
			if w.deletionBilling == nil || (state.SubscriptionID != "" && state.Provider != "stripe") {
				return errors.New("configure the linked billing provider to cancel the subscription")
			}
			return w.deletionBilling.CancelTenantSubscription(ctx, state, w.deletionAtPeriodEnd)
		}},
		{"cPanel import artifacts", func(ctx context.Context) error {
			ids, err := repo.CPanelImports(ctx, tenant.ID)
			if err != nil {
				return err
			}
			for _, id := range ids {
				if err := cpanel.RemoveTenantImport(tenant.SystemID, id); err != nil {
					return fmt.Errorf("remove cPanel import %s: %w", id, err)
				}
			}
			return nil
		}},
		{"host resources", func(ctx context.Context) error {
			sites, err := w.store.Sites().ListByTenantID(ctx, tenant.ID)
			if err != nil {
				return err
			}
			var ids []int64
			for _, site := range sites {
				if site.TenantID != tenant.ID {
					return errors.New("site ownership mismatch")
				}
				ids = append(ids, site.ID)
			}
			return execute(ctx, "tenant_erase_host", map[string]any{"tenant_linux_user": tenant.SystemID, "unix_uid": tenant.UnixUID, "job_id": job.ID, "sites": ids})
		}},
	}
	for _, step := range steps {
		if slices.Contains(d.Completed, step.name) {
			continue
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		timeout := agentCallTimeout
		if step.name == "backups" {
			timeout = 122 * time.Minute
		}
		stepCtx, cancel := context.WithTimeout(ctx, timeout)
		err := step.run(stepCtx)
		cancel()
		if err != nil {
			return fail(step.name, err)
		}
		d.Completed = append(d.Completed, step.name)
		d.FailedStep = ""
		if err := repo.Record(ctx, job, d); err != nil {
			return err
		}
	}
	cooldown := w.deletionCooldown
	if cooldown <= 0 {
		cooldown = 30 * 24 * time.Hour
	}
	now := time.Now()
	if d.Backups == "keep" {
		_, err := w.store.Backups().Password(ctx, tenant.ID)
		if err == nil {
			policy, err := BackupPolicyFor(ctx, w.store, tenant.ID)
			if err != nil {
				return fail("backup retention", err)
			}
			days := max(1, policy.KeepDaily, 7*policy.KeepWeekly, 31*policy.KeepMonthly)
			d.BackupsExpireAt = now.AddDate(0, 0, days).Unix()
		} else if !errors.Is(err, sql.ErrNoRows) {
			return fail("backup retention", err)
		}
	} else {
		d.BackupsPurgedAt = now.Unix()
	}
	if err := repo.Finalize(ctx, job, d, now.Add(cooldown).Unix()); err != nil {
		return fail("finalize", err)
	}
	if err := placement.ReleaseTenant(ctx, w.store, tenant.ID); err != nil {
		return fail("release placement", err)
	}
	return nil
}

func (w *Worker) deleteDatabaseResource(ctx context.Context, tenantID int64, target DatabaseTarget, action string, execute func(context.Context, string, any) error) error {
	switch action {
	case "mysql_drop_database", "mysql_drop_user", "postgres_drop_database", "postgres_drop_user":
	default:
		return errors.New("unsupported database deletion action")
	}
	input, err := target.Input(ctx, w.store, tenantID, action)
	if err != nil {
		return err
	}
	return execute(ctx, action, input)
}

// TenantDeletionDNS uses only verified reservations and rechecks the provider's
// managed marker on the actual record before deleting it.
func TenantDeletionDNS(ctx context.Context, store repository.Store, box *secretbox.Box, tenantID int64, remove bool) ([]string, error) {
	domains, err := store.MailcowDomains().ListByTenantID(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	items := []string{}
	for _, domain := range domains {
		if domain.TenantID != tenantID {
			return nil, errors.New("DNS provider domain ownership mismatch")
		}
		if domain.DNSProvider != "cloudflare" {
			continue
		}
		if _, err := store.DNSZones().VerifiedClaim(ctx, tenantID, domain.DomainName); err != nil {
			return nil, fmt.Errorf("verify Cloudflare zone %d: %w", domain.ID, err)
		}
		token := os.Getenv("HOSTKIT_CLOUDFLARE_TOKEN")
		if domain.DNSToken != "" {
			if box == nil {
				return nil, errors.New("DNS credentials are unavailable")
			}
			raw, err := box.Open(domain.DNSToken, []byte(fmt.Sprintf("mail-dns-token:%d:%s", tenantID, domain.DomainName)))
			if err != nil || len(raw) == 0 {
				return nil, errors.New("open Cloudflare credential")
			}
			token = string(raw)
		}
		if token == "" {
			return nil, errors.New("Cloudflare credential is missing")
		}
		check := func(name string) (bool, error) {
			if _, err := store.DNSZones().VerifiedClaim(ctx, tenantID, domain.DomainName); err != nil {
				return false, err
			}
			name = strings.ToLower(strings.TrimSuffix(name, "."))
			if name != domain.DomainName && !strings.HasSuffix(name, "."+domain.DomainName) {
				return false, errors.New("record is outside the verified Cloudflare zone")
			}
			for current := name; current != domain.DomainName; {
				foreign, err := store.CPanelImports().ForeignDNSName(ctx, tenantID, current)
				if err != nil || foreign {
					return false, err
				}
				_, current, _ = strings.Cut(current, ".")
			}
			return true, nil
		}
		found, err := managedDeletionRecords(ctx, dnsprovider.NewCloudflare(token), domain.DomainName, remove, check)
		if err != nil {
			return nil, err
		}
		items = append(items, found...)
	}
	return items, nil
}

type managedDNSDeletionProvider interface {
	ListRecords(context.Context, string) ([]dnsprovider.Record, error)
	DeleteManagedRecord(context.Context, string, string, func(string) (bool, error)) error
}

func managedDeletionRecords(ctx context.Context, provider managedDNSDeletionProvider, zone string, remove bool, owned func(string) (bool, error)) ([]string, error) {
	records, err := provider.ListRecords(ctx, zone)
	if err != nil {
		return nil, err
	}
	var items []string
	for _, record := range records {
		if !dnsprovider.MailManaged(record) {
			continue
		}
		allowed, err := owned(record.Name)
		if err != nil {
			return nil, err
		}
		if !allowed {
			continue
		}
		if !dnsprovider.ValidRecordID(record.ID) {
			return nil, errors.New("invalid managed DNS record identifier")
		}
		items = append(items, record.Type+" "+record.Name+" ("+record.ID+")")
		if remove {
			if err := provider.DeleteManagedRecord(ctx, zone, record.ID, owned); err != nil {
				return nil, err
			}
		}
	}
	return items, nil
}

func (w *Worker) RunTenantBackupExpiry(ctx context.Context) {
	w.loop(ctx, time.Minute, func(ctx context.Context) error {
		return w.store.Deletions().ScheduleBackupExpiry(ctx, time.Now().Unix())
	})
}

func (w *Worker) expireTenantBackups(ctx context.Context, job repository.Job) error {
	if job.TenantID == nil {
		return w.finish(ctx, job, repository.JobDead, "backup expiration requires a tenant")
	}
	d, err := w.store.Deletions().Get(ctx, *job.TenantID)
	if err != nil {
		return err
	}
	tenant, err := w.store.Tenants().ByID(ctx, *job.TenantID)
	if err != nil {
		return err
	}
	now := time.Now().Unix()
	if tenant.Status != "deleted" || d.Backups != "keep" || d.BackupsExpireAt == 0 || d.BackupsExpireAt > now || d.BackupsPurgedAt != 0 {
		return w.finish(ctx, job, repository.JobDead, "backup expiration is outside the tombstone retention window")
	}
	password, err := backupPassword(ctx, w.store, w.secrets, tenant, false)
	if err == nil {
		callCtx, cancel := context.WithTimeout(ctx, 122*time.Minute)
		defer cancel()
		_, err = runBackupAgent(callCtx, w.store, w.defaultAgent, tenant, "backup_purge", job.ID, map[string]any{"repository_password": password})
	}
	if err != nil {
		w.logger.Error("expire deleted tenant backups", "tenant", tenant.ID, "job", job.ID, "error", err)
		message := "Backup expiration failed. Check the agent and backup targets. The worker retries daily."
		return w.store.Jobs().MarkRetry(ctx, job.ID, job.Attempts, 24*time.Hour, &message)
	}
	return w.store.Deletions().FinishBackupExpiry(ctx, job, now)
}

func TenantDeletionBackupInventory(ctx context.Context, store repository.Store, box *secretbox.Box, agent *agentclient.Client, tenant repository.Tenant) (map[string][]string, error) {
	password, err := backupPassword(ctx, store, box, tenant, false)
	if errors.Is(err, sql.ErrNoRows) {
		return map[string][]string{}, nil
	}
	if err != nil {
		return nil, err
	}
	raw, err := runBackupAgent(ctx, store, agent, tenant, "backup_deletion_inventory", 0, map[string]any{"repository_password": password})
	if err != nil {
		return nil, err
	}
	var items map[string][]string
	err = json.Unmarshal([]byte(raw), &items)
	return items, err
}

func TenantDeletionHostInventory(ctx context.Context, store repository.Store, agent *agentclient.Client, tenant repository.Tenant) (map[string][]string, error) {
	client, err := agentclient.ForTenant(ctx, store, agent, tenant)
	if err != nil {
		return nil, err
	}
	raw, err := json.Marshal(map[string]any{"tenant_linux_user": tenant.SystemID, "unix_uid": tenant.UnixUID})
	if err != nil {
		return nil, err
	}
	result, err := client.Execute(ctx, agentclient.ExecuteRequest{Tenant: tenant.SystemID, Action: "tenant_deletion_inventory", Payload: raw})
	if err != nil {
		return nil, err
	}
	var items map[string][]string
	if result.Status != "ok" || json.Unmarshal([]byte(result.Output), &items) != nil || items == nil {
		return nil, errors.New("agent host inventory unavailable")
	}
	return items, nil
}
