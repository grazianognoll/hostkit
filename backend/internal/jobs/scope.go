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
		// Older jobs carried a snapshot of domain names. Deploy current state.
		payload.Input = json.RawMessage(`{}`)
	}
	switch payload.Action {
	case "set_disk_quota", "scaffold_tenant_files", "deploy_tenant_stack", "update_domain_routing", "set_container_limits", "collect_resource_usage", "create_linux_user", "delete_linux_user", "rotate_sftp_password", "set_sftp_password_auth", "sync_authorized_keys":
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
		setField("tenant_linux_user", tenant.SystemID)
		setField("unix_uid", tenant.UnixUID)
		switch payload.Action {
		case "create_linux_user", "set_disk_quota", "scaffold_tenant_files", "deploy_tenant_stack", "update_domain_routing", "set_container_limits", "collect_resource_usage":
			limits, err := repository.TenantResourceLimits(ctx, w.store, tenant.ID)
			if err != nil {
				return repository.Tenant{}, "", err
			}
			setField("disk_limit_mb", limits.DiskMB)
			if payload.Action == "deploy_tenant_stack" || payload.Action == "set_container_limits" || payload.Action == "update_domain_routing" {
				sites, err := w.store.Sites().ListByTenantID(ctx, tenant.ID)
				if err != nil {
					return repository.Tenant{}, "", err
				}
				deployments := make([]siteDeployment, 0, len(sites))
				for _, site := range sites {
					if site.TenantID != tenant.ID {
						return repository.Tenant{}, "", fmt.Errorf("site does not belong to job tenant")
					}
					domains, err := w.store.Domains().ListBySiteID(ctx, site.ID)
					if err != nil {
						return repository.Tenant{}, "", err
					}
					deployment := siteDeployment{ID: site.ID, Runtime: site.Runtime, Version: site.RuntimeVersion}
					for _, domain := range domains {
						if domain.SiteID == site.ID && domain.Active && domain.Verified {
							deployment.Domains = append(deployment.Domains, domain.Hostname)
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
	return nil
}

type siteDeployment struct {
	ID      int64    `json:"id"`
	Runtime string   `json:"runtime"`
	Version string   `json:"version"`
	Domains []string `json:"domains"`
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
