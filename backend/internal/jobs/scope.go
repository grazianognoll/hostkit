package jobs

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/emanuele/hostkit/backend/internal/storage/repository"
)

// scopeJob resolves tenant identity from storage, never from the job's input.
func (w *Worker) scopeJob(ctx context.Context, job repository.Job, payload *JobPayload) (repository.Tenant, string, error) {
	if strings.HasPrefix(payload.Action, "backup_") {
		return repository.Tenant{}, "", fmt.Errorf("backup action requires a dedicated job")
	}
	if job.TenantID == nil {
		return repository.Tenant{}, "", fmt.Errorf("agent job requires a tenant")
	}
	tenant, err := w.store.Tenants().ByID(ctx, *job.TenantID)
	if err != nil {
		return repository.Tenant{}, "", fmt.Errorf("load job tenant: %w", err)
	}

	if payload.Action == "update_domain_routing" {
		if err := w.scopeRoutingJob(ctx, tenant.ID, payload.Input); err != nil {
			return repository.Tenant{}, "", err
		}
	}
	switch payload.Action {
	case SiteApplyEnvironment, SiteApplyRuntime, "site_deploy", "site_start", "site_stop", "site_restart", "site_delete", "set_disk_quota", "scaffold_tenant_files", "deploy_tenant_stack", "update_domain_routing", "set_container_limits", "collect_resource_usage", "create_linux_user", "delete_linux_user", "rotate_sftp_password", "set_sftp_password_auth", "sync_authorized_keys",
		"tenant_migration_stage", "tenant_migration_sync", "tenant_migration_verify", "tenant_migration_cutover", "tenant_migration_cleanup", "tenant_migration_rollback":
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(payload.Input, &fields); err != nil || fields == nil {
			return repository.Tenant{}, "", fmt.Errorf("invalid account job input")
		}
		setField := func(name string, value any) {
			for key := range fields {
				if strings.EqualFold(key, name) {
					delete(fields, key)
				}
			}
			fields[name], _ = json.Marshal(value)
		}
		if supplied, ok := fields["tenant_linux_user"]; ok {
			var user string
			if json.Unmarshal(supplied, &user) != nil || user != tenant.SystemID {
				return repository.Tenant{}, "", fmt.Errorf("account user does not match job tenant")
			}
		}
		var siteID int64
		var activeSite bool
		switch payload.Action {
		case SiteApplyEnvironment, SiteApplyRuntime, "site_deploy", "site_start", "site_stop", "site_restart", "site_delete", "update_domain_routing":
			if raw := fields["site_id"]; raw != nil {
				if err := json.Unmarshal(raw, &siteID); err != nil || siteID <= 0 {
					return repository.Tenant{}, "", fmt.Errorf("invalid site ID")
				}
			} else if payload.Action != "update_domain_routing" {
				return repository.Tenant{}, "", fmt.Errorf("site ID is required")
			}
			if siteID > 0 {
				site, err := w.store.Sites().ByID(ctx, siteID)
				if err != nil || site.TenantID != tenant.ID {
					return repository.Tenant{}, "", fmt.Errorf("site does not belong to job tenant")
				}
				activeSite = site.DeploymentStatus == "active"
				if payload.Action == "site_delete" && job.Type != WordPressStagingAction {
					if _, err := w.store.WordPress().Staging(ctx, tenant.ID, site.ID); !errors.Is(err, sql.ErrNoRows) {
						return repository.Tenant{}, "", errors.New("remove the WordPress staging link before deleting this site")
					}
				}
			}
			// Only the site ID is accepted from the job. Every tenant, runtime,
			// route and resource setting below comes from the database.
			clear(fields)
			if siteID > 0 {
				setField("site_id", siteID)
			}
		}
		if payload.Action == SiteApplyEnvironment || payload.Action == SiteApplyRuntime {
			setField("apply_live", activeSite)
		}
		if payload.Action == "site_deploy" {
			setField("retry", job.Attempts > 1)
		}
		if payload.Action == "deploy_tenant_stack" || payload.Action == "set_container_limits" {
			setField("site_id", 0)
		}
		setField("tenant_linux_user", tenant.SystemID)
		setField("unix_uid", tenant.UnixUID)
		switch payload.Action {
		case SiteApplyEnvironment, SiteApplyRuntime, "site_deploy", "site_start", "create_linux_user", "set_disk_quota", "scaffold_tenant_files", "deploy_tenant_stack", "update_domain_routing", "set_container_limits", "collect_resource_usage":
			limits, err := repository.TenantResourceLimits(ctx, w.store, tenant.ID)
			if err != nil {
				return repository.Tenant{}, "", err
			}
			setField("disk_limit_mb", limits.DiskMB)
			if payload.Action == "deploy_tenant_stack" || payload.Action == "set_container_limits" || payload.Action == "update_domain_routing" ||
				payload.Action == "site_deploy" || payload.Action == "site_start" || payload.Action == SiteApplyEnvironment || payload.Action == SiteApplyRuntime {
				sites, err := w.store.Sites().ListByTenantID(ctx, tenant.ID)
				if err != nil {
					return repository.Tenant{}, "", err
				}
				deployments := make([]siteDeployment, 0, len(sites))
				setField("has_panel_sites", len(sites) > 0)
				setField("runtime_services", repository.SiteServiceCount(sites))
				setField("runtime_slots", limits.RuntimeSlots)
				setField("total_cpu_cores", limits.TotalCPU)
				setField("total_memory_mb", limits.TotalMemory)
				setField("total_pids", limits.TotalPIDs)
				for _, site := range sites {
					if site.TenantID != tenant.ID {
						return repository.Tenant{}, "", fmt.Errorf("site does not belong to job tenant")
					}
					if siteID > 0 && site.ID != siteID {
						continue
					}
					if (payload.Action == "deploy_tenant_stack" || payload.Action == "set_container_limits") && site.DeploymentStatus == "stopped" {
						continue
					}
					if payload.Action == "set_container_limits" && site.DeploymentStatus == "draft" {
						continue
					}
					domains, err := w.store.Domains().ListBySiteID(ctx, site.ID)
					if err != nil {
						return repository.Tenant{}, "", err
					}
					deployment := siteDeployment{ID: site.ID, Runtime: site.Runtime, Version: site.RuntimeVersion, Routing: make(map[string]repository.DomainRouting)}
					if site.Runtime == "php" {
						version, settings, err := w.store.Sites().PHPSettings(ctx, tenant.ID, site.ID)
						if err != nil {
							return repository.Tenant{}, "", err
						}
						deployment.Version = version
						install, err := w.store.WordPress().BySite(ctx, tenant.ID, site.ID)
						if err != nil && !errors.Is(err, sql.ErrNoRows) {
							return repository.Tenant{}, "", err
						}
						deployment.WordPress = install.Phase >= WordPressPublished
						if err := json.Unmarshal([]byte(settings), &deployment.PHPSettings); err != nil {
							return repository.Tenant{}, "", err
						}
					}
					link, err := w.store.WordPress().Staging(ctx, tenant.ID, site.ID)
					if err != nil && !errors.Is(err, sql.ErrNoRows) {
						return repository.Tenant{}, "", err
					}
					if link.SiteID == site.ID {
						deployment.Staging = true
						deployment.StagingAuthHash = link.AuthHash
					}
					for _, domain := range domains {
						if domain.SiteID != site.ID {
							return repository.Tenant{}, "", fmt.Errorf("domain does not belong to site")
						}
						if domain.RoutingRevision > 0 && payload.Action == "update_domain_routing" {
							payload.routing = append(payload.routing, routeConfirmation{domain.ID, domain.RoutingRevision})
						}
						if payload.Action == "update_domain_routing" && domain.Verified && (!domain.Active || domain.VerificationStatus == "revoking") {
							deployment.WithdrawRoutes = true
						}
						if domain.Active && domain.Verified && domain.VerificationStatus == "verified" {
							if deployment.Staging {
								_, proofErr := StagingProof(ctx, w.store, link, domain.Hostname)
								if proofErr != nil && !errors.Is(proofErr, sql.ErrNoRows) {
									return repository.Tenant{}, "", proofErr
								}
								if !link.Ready || link.Operation == "delete" || domain.ID != link.DomainID || proofErr != nil {
									deployment.WithdrawRoutes = true
									continue
								}
							}
							deployment.Domains = append(deployment.Domains, domain.Hostname)
							deployment.Routing[domain.Hostname] = domain.Settings
						}
					}
					deployments = append(deployments, deployment)
				}
				setField("sites", deployments)
				setField("keep_lower_limits", fields["cpu_cores"] == nil && fields["memory_mb"] == nil)
				var cpu float64
				var memory int
				if payload.Action == "set_container_limits" {
					if value := fields["cpu_cores"]; value != nil && json.Unmarshal(value, &cpu) != nil {
						return repository.Tenant{}, "", fmt.Errorf("invalid CPU limit")
					}
					if value := fields["memory_mb"]; value != nil && json.Unmarshal(value, &memory) != nil {
						return repository.Tenant{}, "", fmt.Errorf("invalid memory limit")
					}
				}
				if cpu <= 0 {
					cpu = float64(limits.CPU)
				}
				if memory <= 0 {
					memory = limits.MemoryMB
				}
				setField("cpu_cores", max(.01, min(cpu, float64(limits.CPU))))
				setField("memory_mb", max(16, min(memory, limits.MemoryMB)))
				setField("pids_limit", limits.PIDs)
			}
		}
		payload.Input, err = json.Marshal(fields)
		if err != nil {
			return repository.Tenant{}, "", err
		}
	}
	if payload.Database != nil {
		return tenant, tenant.SystemID, w.scopeManagedDatabase(ctx, job, tenant, payload)
	}
	if strings.HasPrefix(payload.Action, "postgres_") {
		return repository.Tenant{}, "", fmt.Errorf("customer PostgreSQL requires a managed database target")
	}
	if strings.HasPrefix(payload.Action, "mysql_") {
		if err := w.scopeMySQLJob(ctx, tenant, payload); err != nil {
			return repository.Tenant{}, "", err
		}
		return tenant, tenant.SystemID, nil
	}
	if strings.HasPrefix(payload.Action, "mailcow_") {
		if err := w.scopeMailJob(ctx, tenant.ID, job.ActorID, payload); err != nil {
			return repository.Tenant{}, "", err
		}
	}
	return tenant, tenant.SystemID, nil
}

func (w *Worker) scopeMailJob(ctx context.Context, tenantID, actorID int64, payload *JobPayload) error {
	var input struct {
		Domain    string            `json:"domain"`
		DomainID  int64             `json:"domain_id"`
		MailboxID int64             `json:"mailbox_id"`
		Aliases   []json.RawMessage `json:"aliases"`
		Force     bool              `json:"force"`
	}
	if err := json.Unmarshal(payload.Input, &input); err != nil {
		return err
	}
	if payload.Action == "mailcow_sync_aliases" && input.Domain == "none" && len(input.Aliases) == 0 {
		return nil
	}

	repo := w.store.MailcowDomains()
	domain, err := repo.ByDomainName(ctx, input.Domain)
	if err != nil || domain.TenantID != tenantID || (input.DomainID != 0 && input.DomainID != domain.ID) {
		return fmt.Errorf("mailcow domain does not belong to job tenant")
	}
	force := payload.Action == "mailcow_delete_domain" && input.Force
	if force {
		actor, err := w.store.Users().ByID(ctx, actorID)
		if err != nil || actor.Role != repository.RoleAdmin {
			return fmt.Errorf("only an administrator can force mail domain deletion")
		}
	} else {
		verified, err := repo.VerifiedOwnership(ctx, tenantID, domain.DomainName, payload.Action == "mailcow_add_domain")
		if err != nil || !verified {
			return fmt.Errorf("mail domain ownership was not verified")
		}
	}
	switch payload.Action {
	case "mailcow_add_domain":
		limits, err := repository.EffectiveLimits(ctx, w.store, tenantID)
		if err != nil {
			return err
		}
		if limits["mailcow_mailbox_quota_mb"] <= 0 || limits["mailcow_quota_mb"] <= 0 || limits["mailcow_mailboxes"] <= 0 {
			return fmt.Errorf("mail quota is disabled")
		}
		domainQuota, quota, mailboxes, aliases := repository.MailDomainLimits(domain, limits)
		if quota <= 0 || domain.QuotaMB <= 0 {
			return fmt.Errorf("mail quota is disabled")
		}
		payload.Input, err = json.Marshal(map[string]any{
			"domain": domain.DomainName, "domain_id": domain.ID, "quota_mb": domainQuota,
			"mailbox_quota_mb": min(quota, domain.QuotaMB), "max_mailboxes": mailboxes, "max_aliases": aliases,
		})
		return err
	case "mailcow_delete_domain":
		if !domain.MailcowActive || input.DomainID != domain.ID {
			return fmt.Errorf("mail domain is not an active deletion target")
		}
		managed, err := repo.ManagedAliases(ctx, domain.ID)
		if err != nil {
			return err
		}
		boxes, err := w.store.MailcowMailboxes().ConfirmedLocalParts(ctx, tenantID, domain.ID)
		if err != nil {
			return err
		}
		for i := range boxes {
			boxes[i] += "@" + domain.DomainName
		}
		payload.Input, err = json.Marshal(map[string]any{
			"domain": domain.DomainName, "domain_id": domain.ID, "managed_aliases": managed,
			"managed_mailboxes": boxes, "force": force,
		})
		return err
	case "mailcow_sync_aliases":
		if !domain.MailcowActive {
			return fmt.Errorf("mail domain provisioning is pending")
		}
		payload.Input, err = w.scopeAliasSync(ctx, domain)
		return err
	case "mailcow_add_mailbox", "mailcow_edit_mailbox", "mailcow_delete_mailbox":
		if !domain.MailcowActive {
			return fmt.Errorf("mail domain provisioning is pending")
		}
		if input.MailboxID > 0 {
			box, err := w.store.MailcowMailboxes().ByID(ctx, input.MailboxID)
			if err != nil || box.TenantID != tenantID || box.MailcowDomainID != domain.ID {
				return fmt.Errorf("mailbox does not belong to job tenant")
			}
			fields := map[string]json.RawMessage{}
			if err := json.Unmarshal(payload.Input, &fields); err != nil {
				return err
			}
			set := func(key string, value any) {
				for supplied := range fields {
					if strings.EqualFold(supplied, key) {
						delete(fields, supplied)
					}
				}
				fields[key], _ = json.Marshal(value)
			}
			set("domain", domain.DomainName)
			set("domain_id", domain.ID)
			set("mailbox_id", box.ID)
			set("mailbox", box.LocalPart+"@"+domain.DomainName)
			set("local_part", box.LocalPart)
			set("name", box.DisplayName)
			set("active", box.Active)
			if payload.Action != "mailcow_delete_mailbox" {
				limits, err := repository.EffectiveLimits(ctx, w.store, tenantID)
				if err != nil {
					return err
				}
				domainQuota, cap, _, _ := repository.MailDomainLimits(domain, limits)
				boxes, err := w.store.MailcowMailboxes().ListByDomainID(ctx, domain.ID)
				if err != nil {
					return err
				}
				quotas := repository.PlanMailboxQuotas(boxes, domainQuota, cap)
				if payload.Action == "mailcow_add_mailbox" && (limits["mailcow_mailbox_quota_mb"] <= 0 || limits["mailcow_quota_mb"] <= 0 || limits["mailcow_mailboxes"] <= 0) {
					return fmt.Errorf("mail quota is disabled")
				}
				set("quota_mb", quotas[box.ID])
			}
			payload.Input, err = json.Marshal(fields)
			return err
		}
	default:
		return fmt.Errorf("unsupported mail job")
	}
	return fmt.Errorf("mailbox operation requires a tenant reservation")
}

// Require managed ownership where the action operates on stored resources.
func (w *Worker) scopeMySQLJob(ctx context.Context, tenant repository.Tenant, payload *JobPayload) error {
	var input struct {
		Database string `json:"db_name"`
		Username string `json:"username"`
	}
	if err := json.Unmarshal(payload.Input, &input); err != nil {
		return err
	}

	allowUnmanaged := payload.Action != "mysql_grant" && payload.Action != "mysql_revoke"
	switch payload.Action {
	case "mysql_create_database", "mysql_drop_database", "mysql_create_user", "mysql_drop_user", "mysql_grant", "mysql_revoke":
	default:
		return fmt.Errorf("administrative database operation requires the managed reconciler")
	}
	checkOwner := func(owner int64, err error) bool {
		if errors.Is(err, sql.ErrNoRows) {
			return allowUnmanaged
		}
		return err == nil && owner == tenant.ID
	}
	prefix := tenant.SystemID + "_"
	scoped := func(name string) bool { return strings.HasPrefix(name, prefix) && len(name) > len(prefix) }
	switch payload.Action {
	case "mysql_create_database", "mysql_drop_database", "mysql_grant", "mysql_revoke":
		if !scoped(input.Database) || !checkOwner(w.store.ManagedDatabases().TenantIDByName(ctx, input.Database)) {
			return fmt.Errorf("MySQL database does not belong to job tenant")
		}
	}
	switch payload.Action {
	case "mysql_create_user", "mysql_drop_user", "mysql_grant", "mysql_revoke":
		if !scoped(input.Username) || !checkOwner(w.store.ManagedDatabaseUsers().TenantIDByName(ctx, input.Username)) {
			return fmt.Errorf("MySQL user does not belong to job tenant")
		}
	}
	if payload.Action == "mysql_grant" {
		items, err := w.store.ManagedDatabases().ListByTenantID(ctx, tenant.ID)
		if err != nil {
			return err
		}
		for _, db := range items {
			if db.DBName != input.Database || db.Engine != "mysql" {
				continue
			}
			var fields struct {
				Database  string `json:"db_name"`
				Username  string `json:"username"`
				Privilege string `json:"privilege"`
				OverQuota bool   `json:"over_quota"`
			}
			if err := json.Unmarshal(payload.Input, &fields); err != nil {
				return err
			}
			fields.OverQuota = db.Status == "over_quota"
			payload.Input, err = json.Marshal(fields)
			return err
		}
		return fmt.Errorf("MySQL database does not belong to job engine")
	}
	return nil
}

type siteDeployment struct {
	Staging             bool                                `json:"staging,omitempty"`
	StagingAuthHash     string                              `json:"staging_auth_hash,omitempty"`
	WordPress           bool                                `json:"wordpress,omitempty"`
	PHPSettings         map[string]string                   `json:"php_settings,omitempty"`
	ID                  int64                               `json:"id"`
	Runtime             string                              `json:"runtime"`
	Version             string                              `json:"version"`
	Domains             []string                            `json:"domains"`
	Routing             map[string]repository.DomainRouting `json:"routing"`
	Environment         map[string]string                   `json:"environment,omitempty"`
	EnvironmentRevision string                              `json:"environment_revision,omitempty"`
	WithdrawRoutes      bool                                `json:"withdraw_routes,omitempty"`
}

func (w *Worker) scopeRoutingJob(ctx context.Context, tenantID int64, payload json.RawMessage) error {
	var input struct {
		Domains []string `json:"domains"`
	}
	if err := json.Unmarshal(payload, &input); err != nil {
		return err
	}
	if len(input.Domains) == 0 {
		return nil
	}
	owned, err := repository.ActiveTenantDomains(ctx, w.store, tenantID)
	if err != nil {
		return err
	}
	for _, domain := range input.Domains {
		if !slices.Contains(owned, domain) {
			return fmt.Errorf("routing domain does not belong to job tenant")
		}
	}
	return nil
}
