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

	if strings.HasPrefix(payload.Action, "mysql_") {
		if err := w.scopeMySQLJob(ctx, tenant.ID, payload); err != nil {
			return repository.Tenant{}, "", err
		}
		return tenant, tenant.ClientName, nil
	}
	if payload.Action == "update_domain_routing" {
		if err := w.scopeRoutingJob(ctx, tenant.ID, payload.Input); err != nil {
			return repository.Tenant{}, "", err
		}
	}
	if strings.HasPrefix(payload.Action, "mailcow_") {
		if err := w.scopeMailJob(ctx, tenant.ID, payload); err != nil {
			return repository.Tenant{}, "", err
		}
	}
	return tenant, tenant.LinuxUser, nil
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

// The agent checks the name prefix. The job worker also checks managed
// ownership because prefixes can overlap after normalization.
func (w *Worker) scopeMySQLJob(ctx context.Context, tenantID int64, payload *JobPayload) error {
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
		return err == nil && owner == tenantID
	}
	switch payload.Action {
	case "mysql_create_database", "mysql_drop_database", "mysql_grant", "mysql_revoke":
		if !checkOwner(w.store.ManagedDatabases().TenantIDByName(ctx, input.Database)) {
			return fmt.Errorf("MySQL database does not belong to job tenant")
		}
	}
	switch payload.Action {
	case "mysql_create_user", "mysql_drop_user", "mysql_grant", "mysql_revoke":
		if !checkOwner(w.store.ManagedDatabaseUsers().TenantIDByName(ctx, input.Username)) {
			return fmt.Errorf("MySQL user does not belong to job tenant")
		}
	}
	return nil
}

func (w *Worker) scopeRoutingJob(ctx context.Context, tenantID int64, payload json.RawMessage) error {
	var input struct {
		Domains []string `json:"domains"`
	}
	if err := json.Unmarshal(payload, &input); err != nil {
		return err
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
