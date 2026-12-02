package jobs

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/emanuele/hostkit/backend/internal/agentclient"
	"github.com/emanuele/hostkit/backend/internal/storage/repository"
)

const WordPressPublished = 6

type WordPressJobInput struct {
	WordPressInput
	SiteID        int64  `json:"site_id"`
	DBPassword    string `json:"db_password"`
	AdminPassword string `json:"admin_password"`
}

func WordPressResultAAD(tenantID, siteID int64) []byte {
	return fmt.Appendf(nil, "wordpress-install-result:%d:%d", tenantID, siteID)
}

func WordPressHostname(ctx context.Context, store repository.Store, site repository.Site, pinned string) (string, error) {
	domains, err := store.Domains().ListBySiteID(ctx, site.ID)
	if err != nil {
		return "", err
	}
	routing := make(map[string]repository.DomainRouting)
	for _, domain := range domains {
		if domain.SiteID == site.ID && domain.Active && domain.Verified && domain.VerificationStatus == "verified" {
			routing[domain.Hostname] = domain.Settings
		}
	}
	if len(routing) == 0 {
		return "", sql.ErrNoRows
	}
	hosts := make([]string, 0, len(routing))
	for host := range routing {
		hosts = append(hosts, host)
	}
	sort.Strings(hosts)
	host := hosts[0]
	if pinned != "" {
		if _, ok := routing[pinned]; !ok {
			return "", sql.ErrNoRows
		}
		host = pinned
	}
	// Match the ingress router's canonical-host selection.
	canonical := ""
	switch routing[host].Canonical {
	case "www":
		if !strings.HasPrefix(host, "www.") {
			canonical = "www." + host
		}
	case "apex":
		if value, ok := strings.CutPrefix(host, "www."); ok {
			canonical = value
		}
	}
	if target, ok := routing[canonical]; ok && target.Canonical == "" {
		if pinned != "" {
			return "", errors.New("WordPress hostname redirects to another domain")
		}
		host = canonical
	}
	return host, nil
}

func (w *Worker) installWordPress(ctx context.Context, job repository.Job, payload JobPayload) error {
	fail := func(detail string) error {
		_, err := w.handleFailure(ctx, job, detail)
		return err
	}
	if job.TenantID == nil {
		return fail("install tenant unavailable")
	}
	raw, _, err := payload.openSecrets(w.secrets, job.TenantID)
	var input WordPressJobInput
	if err != nil || json.Unmarshal(raw, &input) != nil || input.Validate() != nil || input.DBPassword == "" || input.AdminPassword == "" {
		return fail("invalid WordPress job input")
	}
	tenant, err := w.store.Tenants().ByID(ctx, *job.TenantID)
	if err != nil || tenant.Status != "active" {
		return fail("install tenant unavailable")
	}
	item, err := w.store.WordPress().BySite(ctx, tenant.ID, input.SiteID)
	if err != nil || item.JobID != job.ID || item.AdminUser != input.AdminUser {
		return fail("install reservation unavailable")
	}
	site, err := w.store.Sites().ByID(ctx, item.SiteID)
	if err != nil || site.TenantID != tenant.ID || site.Runtime != "php" || site.DeploymentStatus != "active" {
		return fail("install site unavailable")
	}
	hostname, err := WordPressHostname(ctx, w.store, site, item.Hostname)
	if err != nil {
		return fail("install site has no verified domain")
	}
	client, err := agentclient.ForTenant(ctx, w.store, w.defaultAgent, tenant)
	if err != nil {
		return fail("install agent unavailable")
	}
	execute := func(action string, fields any) (string, error) {
		raw, err := json.Marshal(fields)
		if err != nil {
			return "", err
		}
		res, err := client.Execute(ctx, agentclient.ExecuteRequest{Action: action, Tenant: tenant.SystemID, JobID: job.ID, Payload: raw})
		if err != nil || res.Status != "ok" {
			return "", errors.New("agent did not confirm WordPress phase")
		}
		return res.Output, nil
	}
	audit := func(ctx context.Context, phase int) error {
		_, err := w.store.AuditLogs().Create(ctx, repository.AuditLog{
			ActorRole: "system", TenantID: &tenant.ID, Action: "wordpress.install", Target: fmt.Sprintf("site:%d", item.SiteID),
			Result: "success", Metadata: fmt.Sprintf(`{"job_id":%d,"phase":%d}`, job.ID, phase),
		})
		return err
	}
	advance := func(effect func(context.Context) error) error {
		next := item.Phase + 1
		err := w.store.WithDatabaseTransaction(ctx, tenant.ID, func(ctx context.Context) error {
			if err := w.store.WordPress().Advance(ctx, item, next, ""); err != nil {
				return err
			}
			if effect != nil {
				if err := effect(ctx); err != nil {
					return err
				}
			}
			return audit(ctx, next)
		})
		if err == nil {
			item.Phase = next
		}
		return err
	}
	agentInput := struct {
		WordPressJobInput
		Tenant   string `json:"tenant_linux_user"`
		UID      int64  `json:"unix_uid"`
		JobID    int64  `json:"job_id"`
		Hostname string `json:"hostname"`
		Version  string `json:"version"`
		DBName   string `json:"db_name"`
		DBUser   string `json:"username"`
	}{input, tenant.SystemID, tenant.UnixUID, job.ID, hostname, item.Version, "", ""}
	if item.Phase == 0 {
		output, err := execute("wordpress_preflight", map[string]any{
			"tenant_linux_user": tenant.SystemID, "unix_uid": tenant.UnixUID, "site_id": item.SiteID, "confirm_overwrite": input.ConfirmOverwrite,
		})
		if err != nil {
			return fail("could not validate the WordPress webroot")
		}
		if output == "not_empty" {
			return w.finish(ctx, job, repository.JobFailed, "The webroot is not empty. Confirm replacement or clear the webroot before installing.")
		}
		if output != "ready" {
			return fail("the agent did not confirm the WordPress webroot")
		}
		if err := advance(nil); err != nil {
			return err
		}
	}
	operations := []struct {
		target DatabaseTarget
		action string
	}{
		{DatabaseTarget{"database", item.DatabaseID}, "mysql_create_database"},
		{DatabaseTarget{"user", item.DatabaseUserID}, "mysql_create_user"},
		{DatabaseTarget{"grant", item.GrantID}, "mysql_grant"},
	}
	for i, operation := range operations {
		if item.Phase >= i+2 {
			continue
		}
		target := operation.target
		op, err := w.store.DatabaseOperation(ctx, target.Kind, tenant.ID, target.ID)
		if err != nil || op.LastJobID != job.ID || op.Status != "provisioning" {
			return fail("WordPress database reservation unavailable")
		}
		fields, err := target.Input(ctx, w.store, tenant.ID, operation.action)
		if err != nil {
			return fail("WordPress database scope validation failed")
		}
		if target.Kind == "user" {
			fields["password"] = input.DBPassword
		}
		if _, err := execute(operation.action, fields); err != nil {
			return fail("could not provision the WordPress " + target.Kind)
		}
		if err := advance(func(ctx context.Context) error {
			return w.store.SetDatabaseOperation(ctx, target.Kind, tenant.ID, target.ID,
				repository.DatabaseOperation{Status: "active", LastJobID: job.ID})
		}); err != nil {
			return err
		}
	}
	apply := func() error {
		siteRaw, _ := json.Marshal(map[string]int64{"site_id": item.SiteID})
		runtime := JobPayload{Action: SiteApplyRuntime, Input: siteRaw}
		if _, _, err := w.scopeJob(ctx, job, &runtime); err != nil {
			return err
		}
		_, err := execute(runtime.Action, runtime.Input)
		return err
	}
	if item.Phase == 4 {
		if err := w.store.WithDatabaseTransaction(ctx, tenant.ID, func(ctx context.Context) error {
			settings, err := WordPressSitePHPSettings(ctx, w.store, site)
			if err != nil {
				return err
			}
			return w.store.Sites().SetPHPSettings(ctx, tenant.ID, item.SiteID, settings)
		}); err != nil {
			return fail("could not save WordPress PHP settings")
		}
		if err := apply(); err != nil {
			return fail("could not apply WordPress PHP settings")
		}
		if err := advance(nil); err != nil {
			return err
		}
	}
	if item.Phase == 5 {
		fields, err := (DatabaseTarget{"grant", item.GrantID}).Input(ctx, w.store, tenant.ID, "mysql_grant")
		if err != nil {
			return fail("WordPress database access unavailable")
		}
		agentInput.DBName, _ = fields["db_name"].(string)
		agentInput.DBUser, _ = fields["username"].(string)
		if output, err := execute(WordPressInstallAction, agentInput); err != nil || output != "installed" {
			return fail("could not install WordPress on the agent")
		}
		if err := advance(nil); err != nil {
			return err
		}
	}
	if err := apply(); err != nil {
		return fail("could not activate WordPress web routing")
	}
	result, err := w.secrets.Seal([]byte(input.AdminPassword), WordPressResultAAD(tenant.ID, item.SiteID))
	if err != nil {
		return fail("could not protect the WordPress install result")
	}
	return w.store.WithDatabaseTransaction(ctx, tenant.ID, func(ctx context.Context) error {
		if err := w.store.WordPress().Advance(ctx, item, item.Phase+1, result); err != nil {
			return err
		}
		if err := audit(ctx, item.Phase+1); err != nil {
			return err
		}
		return w.finish(ctx, job, repository.JobSucceeded, "WordPress installed")
	})
}
