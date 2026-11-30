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
	case "site_deploy", "site_start", "site_stop", "site_delete", "set_disk_quota", "scaffold_tenant_files", "deploy_tenant_stack", "update_domain_routing", "set_container_limits", "collect_resource_usage", "create_linux_user", "delete_linux_user", "rotate_sftp_password", "set_sftp_password_auth", "sync_authorized_keys":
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
		switch payload.Action {
		case "site_deploy", "site_start", "site_stop", "site_delete", "update_domain_routing":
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
			}
			// Only the site ID is accepted from the job. Every tenant, runtime,
			// route and resource setting below comes from the database.
			clear(fields)
			if siteID > 0 {
				setField("site_id", siteID)
			}
		}
		if payload.Action == "deploy_tenant_stack" || payload.Action == "set_container_limits" {
			setField("site_id", 0)
		}
		setField("tenant_linux_user", tenant.SystemID)
		setField("unix_uid", tenant.UnixUID)
		switch payload.Action {
		case "site_deploy", "site_start", "create_linux_user", "set_disk_quota", "scaffold_tenant_files", "deploy_tenant_stack", "update_domain_routing", "set_container_limits", "collect_resource_usage":
			limits, err := repository.TenantResourceLimits(ctx, w.store, tenant.ID)
			if err != nil {
				return repository.Tenant{}, "", err
			}
			setField("disk_limit_mb", limits.DiskMB)
			if payload.Action == "deploy_tenant_stack" || payload.Action == "set_container_limits" || payload.Action == "update_domain_routing" ||
				payload.Action == "site_deploy" || payload.Action == "site_start" {
				sites, err := w.store.Sites().ListByTenantID(ctx, tenant.ID)
				if err != nil {
					return repository.Tenant{}, "", err
				}
				deployments := make([]siteDeployment, 0, len(sites))
				setField("has_panel_sites", len(sites) > 0)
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
		if err := w.scopeMailJob(ctx, tenant.ID, payload); err != nil {
			return repository.Tenant{}, "", err
		}
	}
	return tenant, tenant.SystemID, nil
}

func (w *Worker) scopeMailJob(ctx context.Context, tenantID int64, payload *JobPayload) error {
	var input struct {
		Domain  string            `json:"domain"`
		Mailbox string            `json:"mailbox"`
		Aliases []json.RawMessage `json:"aliases"`
	}
	if err := json.Unmarshal(payload.Input, &input); err != nil {
		return err
	}
	if payload.Action == "mailcow_sync_aliases" && input.Domain == "none" && len(input.Aliases) == 0 {
		return nil
	}
	legacyMailbox := input.Domain == "" && (payload.Action == "mailcow_edit_mailbox" || payload.Action == "mailcow_delete_mailbox")
	if legacyMailbox {
		_, domain, ok := strings.Cut(input.Mailbox, "@")
		if !ok || domain == "" {
			return fmt.Errorf("mailcow mailbox domain is required")
		}
		input.Domain = domain
	}

	domain, err := w.store.MailcowDomains().ByDomainName(ctx, input.Domain)
	// The API checks ownership before deleting the row and enqueuing the job.
	if payload.Action == "mailcow_delete_domain" && input.Domain != "" && input.Domain == payload.MailDomainToDelete && errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil || domain.TenantID != tenantID {
		return fmt.Errorf("mailcow domain does not belong to job tenant")
	}
	if legacyMailbox {
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(payload.Input, &fields); err != nil {
			return err
		}
		fields["domain"], _ = json.Marshal(domain.DomainName)
		payload.Input, err = json.Marshal(fields)
		return err
	}
	return nil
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
	ID             int64                               `json:"id"`
	Runtime        string                              `json:"runtime"`
	Version        string                              `json:"version"`
	Domains        []string                            `json:"domains"`
	Routing        map[string]repository.DomainRouting `json:"routing"`
	WithdrawRoutes bool                                `json:"withdraw_routes,omitempty"`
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
