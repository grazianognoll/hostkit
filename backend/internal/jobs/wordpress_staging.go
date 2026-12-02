package jobs

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/emanuele/hostkit/backend/internal/agentclient"
	"github.com/emanuele/hostkit/backend/internal/storage/repository"
)

const WordPressStagingAction = "wordpress_staging"
const stagingRestorePhase = 3

func StagingPushUnfinished(link repository.WordPressStaging) bool {
	return link.Operation == "push" && link.Phase >= 1 && link.Phase <= stagingRestorePhase
}

type WordPressStagingInput struct {
	SiteID        int64  `json:"site_id"`
	Operation     string `json:"operation"`
	Scope         string `json:"scope,omitempty"`
	DBPassword    string `json:"db_password,omitempty"`
	BasicPassword string `json:"basic_password,omitempty"`
}

func StagingResultAAD(link repository.WordPressStaging) []byte {
	return fmt.Appendf(nil, "wordpress-staging-result:%d:%d:%d", link.TenantID, link.LiveID, link.SiteID)
}

func StagingProof(ctx context.Context, store repository.Store, link repository.WordPressStaging, hostname string) (repository.Domain, error) {
	proof, err := store.Domains().ByID(ctx, link.ProofID)
	if err != nil {
		return proof, err
	}
	if !proof.Active || !proof.Verified || proof.VerificationStatus != "verified" || !strings.HasSuffix(hostname, "."+proof.Hostname) {
		return proof, sql.ErrNoRows
	}
	site, err := store.Sites().ByID(ctx, proof.SiteID)
	if err != nil {
		return proof, err
	}
	if site.TenantID != link.TenantID {
		return proof, sql.ErrNoRows
	}
	return proof, nil
}

func (w *Worker) stageWordPress(ctx context.Context, job repository.Job, payload JobPayload) error {
	fail := func(detail string) error { _, err := w.handleFailure(ctx, job, detail); return err }
	if job.TenantID == nil {
		return w.finish(ctx, job, repository.JobFailed, "Invalid staging tenant")
	}
	raw, _, err := payload.openSecrets(w.secrets, job.TenantID)
	var input WordPressStagingInput
	if err != nil || json.Unmarshal(raw, &input) != nil || input.SiteID <= 0 {
		return w.finish(ctx, job, repository.JobFailed, "Invalid staging job input")
	}
	tenant, err := w.store.Tenants().ByID(ctx, *job.TenantID)
	if err != nil || tenant.Status != "active" {
		return fail("Staging tenant unavailable")
	}
	link, err := w.store.WordPress().Staging(ctx, tenant.ID, input.SiteID)
	if err != nil || link.LiveID != input.SiteID || link.JobID != job.ID || link.Operation != input.Operation {
		return w.finish(ctx, job, repository.JobFailed, "Staging reservation unavailable")
	}
	live, err := w.store.WordPress().BySite(ctx, tenant.ID, link.LiveID)
	if err != nil || live.Status != "installed" {
		return fail("Live WordPress installation unavailable")
	}
	stage, err := w.store.WordPress().BySite(ctx, tenant.ID, link.SiteID)
	if err != nil {
		return fail("Staging WordPress reservation unavailable")
	}
	client, err := agentclient.ForTenant(ctx, w.store, w.defaultAgent, tenant)
	if err != nil {
		return fail("Staging agent unavailable")
	}
	execute := func(action string, fields json.RawMessage) (string, error) {
		res, err := client.Execute(ctx, agentclient.ExecuteRequest{Action: action, Tenant: tenant.SystemID, JobID: job.ID, Payload: fields})
		if err != nil || res.Status != "ok" {
			return "", errors.New("agent did not confirm staging phase")
		}
		return res.Output, nil
	}
	run := func(action string, fields map[string]any) (string, error) {
		fields["tenant_linux_user"], fields["unix_uid"], fields["job_id"] = tenant.SystemID, tenant.UnixUID, job.ID
		body, err := json.Marshal(fields)
		if err != nil {
			return "", err
		}
		return execute(action, body)
	}
	siteAction := func(action string) error {
		body, _ := json.Marshal(map[string]int64{"site_id": stage.SiteID})
		p := JobPayload{Action: action, Input: body}
		if _, _, err := w.scopeJob(ctx, job, &p); err != nil {
			return err
		}
		if action == "site_delete" {
			_, err := run("wordpress_staging_delete", map[string]any{"site_id": stage.SiteID})
			return err
		}
		_, err := execute(action, p.Input)
		return err
	}
	checkpoint := func(next int, ready bool, result string, effect func(context.Context) error, final repository.JobStatus, detail string) error {
		err := w.store.WithDatabaseTransaction(ctx, tenant.ID, func(ctx context.Context) error {
			if err := w.store.WordPress().CheckpointStaging(ctx, link, next, ready, result); err != nil {
				return err
			}
			if effect != nil {
				if err := effect(ctx); err != nil {
					return err
				}
			}
			if _, err := w.store.AuditLogs().Create(ctx, repository.AuditLog{
				ActorRole: "worker", TenantID: &tenant.ID, Action: "wordpress.staging." + link.Operation,
				Target: fmt.Sprintf("site:%d", link.LiveID), Result: detail, Metadata: fmt.Sprintf(`{"job_id":%d,"phase":%d}`, job.ID, next),
			}); err != nil {
				return err
			}
			if final != "" {
				return w.finish(ctx, job, final, detail)
			}
			return nil
		})
		if err == nil {
			link.Phase, link.Ready = next, ready
		}
		return err
	}
	advance := func(effect func(context.Context) error) error {
		return checkpoint(link.Phase+1, link.Ready, "", effect, "", "running")
	}
	dbFields := func(item repository.WordPressInstall) (map[string]any, error) {
		grant, err := w.store.ManagedDatabaseGrants().ByID(ctx, item.GrantID)
		if err != nil || grant.DatabaseID != item.DatabaseID || grant.UserID != item.DatabaseUserID {
			return nil, errors.New("WordPress managed grant unavailable")
		}
		fields, err := (DatabaseTarget{"grant", item.GrantID}).Input(ctx, w.store, tenant.ID, "mysql_grant")
		if err != nil {
			return nil, err
		}
		fields["hostname"], fields["site_id"], fields["core"] = item.Hostname, item.SiteID, "minor"
		return fields, nil
	}
	transfer := func(src, dst repository.WordPressInstall, scope, password string) (string, error) {
		source, err := dbFields(src)
		if err != nil {
			return "", err
		}
		dest, err := dbFields(dst)
		if err != nil {
			return "", err
		}
		dest["source_site_id"], dest["source_hostname"] = source["site_id"], source["hostname"]
		dest["source_db_name"], dest["source_username"] = source["db_name"], source["username"]
		dest["scope"], dest["db_password"], dest["operation"] = scope, password, link.Operation
		return run("wordpress_staging_transfer", dest)
	}
	active := func(item repository.WordPressInstall) error {
		site, err := w.store.Sites().ByID(ctx, item.SiteID)
		if err != nil || site.TenantID != tenant.ID || site.Runtime != "php" || site.DeploymentStatus != "active" {
			return errors.New("WordPress site unavailable")
		}
		_, err = WordPressHostname(ctx, w.store, site, item.Hostname)
		return err
	}
	ops := []struct {
		target       DatabaseTarget
		create, drop string
	}{
		{DatabaseTarget{"database", stage.DatabaseID}, "mysql_create_database", "mysql_drop_database"},
		{DatabaseTarget{"user", stage.DatabaseUserID}, "mysql_create_user", "mysql_drop_user"},
		{DatabaseTarget{"grant", stage.GrantID}, "mysql_grant", "mysql_revoke"},
	}
	switch link.Operation {
	case "create":
		if input.DBPassword == "" || (link.Phase <= 4 && active(live) != nil) {
			return fail("Live WordPress or staging credentials unavailable")
		}
		if _, err := StagingProof(ctx, w.store, link, stage.Hostname); err != nil {
			return fail("Staging hostname proof unavailable")
		}
		domain, err := w.store.Domains().ByID(ctx, link.DomainID)
		if err != nil || domain.SiteID != stage.SiteID || !domain.Active || !domain.Verified || domain.VerificationStatus != "verified" {
			return fail("Staging domain reservation unavailable")
		}
		if link.Phase == 0 {
			if err := siteAction("site_deploy"); err != nil {
				return fail("Could not deploy staging PHP runtime")
			}
			if err := advance(func(ctx context.Context) error {
				return w.store.Sites().ConfirmDeployment(ctx, tenant.ID, stage.SiteID, "active")
			}); err != nil {
				return err
			}
		}
		for i, op := range ops {
			if link.Phase != i+1 {
				continue
			}
			state, err := w.store.DatabaseOperation(ctx, op.target.Kind, tenant.ID, op.target.ID)
			if err != nil || state.LastJobID != job.ID || state.Status != "provisioning" {
				return fail("Staging database reservation unavailable")
			}
			fields, err := op.target.Input(ctx, w.store, tenant.ID, op.create)
			if err != nil {
				return fail("Staging database scope unavailable")
			}
			if op.target.Kind == "user" {
				fields["password"] = input.DBPassword
			}
			if _, err := run(op.create, fields); err != nil {
				return fail("Could not provision staging " + op.target.Kind)
			}
			if err := advance(func(ctx context.Context) error {
				return w.store.SetDatabaseOperation(ctx, op.target.Kind, tenant.ID, op.target.ID, repository.DatabaseOperation{Status: "active", LastJobID: job.ID})
			}); err != nil {
				return err
			}
		}
		if link.Phase == 4 {
			out, err := transfer(live, stage, "both", input.DBPassword)
			if err != nil || out != "copied" {
				return fail("Could not clone WordPress to staging")
			}
			if err := advance(func(ctx context.Context) error {
				return w.store.WordPress().PublishStaging(ctx, stage, WordPressPublished)
			}); err != nil {
				return err
			}
		}
		if link.Phase == 5 {
			if err := siteAction(SiteApplyRuntime); err != nil {
				return fail("Could not apply staging WordPress runtime")
			}
			fields, err := dbFields(stage)
			if err != nil {
				return fail("Staging database unavailable")
			}
			if out, err := run("wordpress_staging_health", fields); err != nil || !managedWordPressVersion.MatchString(out) {
				return fail("Staging WordPress did not pass health checks")
			}
			if err := checkpoint(6, true, "", nil, "", "running"); err != nil {
				return err
			}
		}
		if _, err := StagingProof(ctx, w.store, link, stage.Hostname); err != nil {
			return fail("Staging hostname proof unavailable")
		}
		if err := siteAction("update_domain_routing"); err != nil {
			return fail("Could not publish staging routing")
		}
		var result string
		if input.BasicPassword != "" {
			result, err = w.secrets.Seal([]byte(input.BasicPassword), StagingResultAAD(link))
			if err != nil {
				return fail("Could not encrypt staging credentials")
			}
		}
		return checkpoint(7, true, result, nil, repository.JobSucceeded, "Staging clone created")
	case "push":
		if !link.Ready || (input.Scope != "files" && input.Scope != "database" && input.Scope != "both") {
			return w.finish(ctx, job, repository.JobFailed, "Invalid staging push")
		}
		fields, err := dbFields(live)
		if err != nil {
			return fail("Live database unavailable")
		}
		fields["include_uploads"] = true
		if link.Phase == 0 {
			if active(live) != nil || active(stage) != nil {
				return fail("Live or staging hostname unavailable")
			}
			if _, err := StagingProof(ctx, w.store, link, stage.Hostname); err != nil {
				return fail("Staging hostname proof unavailable")
			}
			if out, err := run("wordpress_snapshot", fields); err != nil || out != "snapshot" {
				return fail("Could not snapshot live WordPress")
			}
			if err := advance(nil); err != nil {
				return err
			}
		}
		if link.Phase == 1 {
			out, err := transfer(stage, live, input.Scope, "")
			next := 2
			if err != nil || out != "copied" {
				next = stagingRestorePhase
			}
			if err := checkpoint(next, true, "", nil, "", "running"); err != nil {
				return err
			}
		}
		if link.Phase == 2 {
			if out, err := run("wordpress_health", fields); err == nil && managedWordPressVersion.MatchString(out) {
				return checkpoint(4, true, "", nil, repository.JobSucceeded, "Staging pushed to live")
			}
			if err := advance(nil); err != nil {
				return err
			}
		}
		if out, err := run("wordpress_restore", fields); err != nil || out != "restored" {
			return fail("Live restore incomplete. Resume to retry the retained snapshot.")
		}
		return checkpoint(4, true, "", nil, repository.JobFailed, "Push failed and the live snapshot was restored")
	case "delete":
		if link.Phase == 0 {
			if err := siteAction("site_delete"); err != nil {
				return fail("Could not remove staging site")
			}
			if err := checkpoint(1, false, "", nil, "", "running"); err != nil {
				return err
			}
		}
		for i, op := range ops[:2] {
			if link.Phase != i+1 {
				continue
			}
			fields, err := op.target.Input(ctx, w.store, tenant.ID, op.drop)
			if err != nil {
				return fail("Staging database deletion scope unavailable")
			}
			if _, err := run(op.drop, fields); err != nil {
				return fail("Could not remove staging " + op.target.Kind)
			}
			if err := advance(nil); err != nil {
				return err
			}
		}
		return checkpoint(4, false, "", func(ctx context.Context) error {
			if err := w.store.ManagedDatabaseGrants().DeleteByID(ctx, stage.GrantID); err != nil {
				return err
			}
			if err := w.store.ManagedDatabaseUsers().DeleteByID(ctx, stage.DatabaseUserID); err != nil {
				return err
			}
			if err := w.store.ManagedDatabases().DeleteByID(ctx, stage.DatabaseID); err != nil {
				return err
			}
			return w.store.Sites().DeleteConfirmed(ctx, tenant.ID, stage.SiteID)
		}, repository.JobSucceeded, "Staging clone deleted")
	default:
		return w.finish(ctx, job, repository.JobFailed, "Invalid staging operation")
	}
}
