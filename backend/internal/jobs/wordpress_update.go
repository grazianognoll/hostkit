package jobs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"

	"github.com/emanuele/hostkit/backend/internal/agentclient"
	"github.com/emanuele/hostkit/backend/internal/storage/repository"
)

const WordPressUpdateAction = "wordpress_update"

const rollbackFailureSuffix = ". Automatic restore did not complete. The snapshot is retained for recovery."

const (
	wpSnapshot = iota
	wpUpdate
	wpHealth
	wpRestore
	wpFinished
)

var managedWordPressVersion = regexp.MustCompile(`^[1-9][0-9]{0,2}\.[0-9]{1,3}(\.[0-9]{1,3})?$`)

type WordPressUpdateOptions struct {
	Core    string `json:"core"`
	Plugins bool   `json:"plugins"`
	Themes  bool   `json:"themes"`
}

func (in WordPressUpdateOptions) Validate() error {
	switch in.Core {
	case "minor", "major":
		return nil
	case "none":
		if in.Plugins || in.Themes {
			return nil
		}
		return errors.New("select at least one WordPress update")
	default:
		return errors.New("core must be minor, major or none")
	}
}

type WordPressUpdateInput struct {
	WordPressUpdateOptions
	SiteID int64 `json:"site_id"`
}

func (w *Worker) updateWordPress(ctx context.Context, job repository.Job, payload JobPayload) error {
	var input WordPressUpdateInput
	if job.TenantID == nil || json.Unmarshal(payload.Input, &input) != nil || input.SiteID <= 0 || input.Validate() != nil {
		return w.finish(ctx, job, repository.JobFailed, "Invalid WordPress update job")
	}
	item, err := w.store.WordPress().BySite(ctx, *job.TenantID, input.SiteID)
	if err != nil || item.UpdateJobID == nil || *item.UpdateJobID != job.ID || item.Status != "installed" {
		return w.finish(ctx, job, repository.JobFailed, "WordPress update reservation unavailable")
	}
	checkpoint := func(phase int, status, reason, version string, final repository.JobStatus) error {
		err := w.store.WithDatabaseTransaction(ctx, item.TenantID, func(ctx context.Context) error {
			if err := w.store.WordPress().CheckpointUpdate(ctx, item, phase, status, reason, version); err != nil {
				return err
			}
			_, err := w.store.AuditLogs().Create(ctx, repository.AuditLog{
				ActorRole: "worker", TenantID: &item.TenantID, Action: WordPressUpdateAction, Target: fmt.Sprintf("site:%d", item.SiteID),
				Result: status, Metadata: fmt.Sprintf(`{"job_id":%d,"phase":%d}`, job.ID, phase),
			})
			if err != nil || final == "" {
				return err
			}
			return w.finish(ctx, job, final, reason)
		})
		if err == nil {
			item.UpdatePhase, item.UpdateStatus, item.UpdateReason = phase, status, reason
		}
		return err
	}
	if item.UpdatePhase == wpFinished {
		return w.finish(ctx, job, repository.JobFailed, "WordPress update already finalized")
	}
	execute, err := w.scopedWordPressUpdate(ctx, job, item, input)
	if err != nil {
		if item.UpdatePhase == wpSnapshot {
			return checkpoint(wpFinished, "failed", "WordPress update scope is unavailable", "", repository.JobFailed)
		}
		if job.Attempts < job.MaxAttempts {
			_, retryErr := w.handleFailure(ctx, job, "WordPress update scope is unavailable")
			return retryErr
		}
		return checkpoint(wpRestore, "rollback_failed", "WordPress update scope is unavailable"+rollbackFailureSuffix, "", repository.JobDead)
	}

	if item.UpdatePhase == wpSnapshot {
		// Retry an ambiguous snapshot call with the same ID. Only a completed
		// atomic snapshot can acknowledge the phase and stop traffic.
		if out, err := execute("wordpress_snapshot"); err != nil || out != "snapshot" {
			if job.Attempts < job.MaxAttempts {
				_, retryErr := w.handleFailure(ctx, job, "Could not snapshot WordPress files and database")
				return retryErr
			}
			return checkpoint(wpFinished, "failed", "Could not snapshot WordPress files and database", "", repository.JobFailed)
		}
		if err := checkpoint(wpUpdate, "running", "", "", ""); err != nil {
			return err
		}
	}
	if item.UpdatePhase == wpUpdate {
		out, err := execute(WordPressUpdateAction)
		if err != nil || out != "updated" {
			if err := checkpoint(wpRestore, "running", "WordPress update failed", "", ""); err != nil {
				return err
			}
		} else if err := checkpoint(wpHealth, "running", "", "", ""); err != nil {
			return err
		}
	}
	if item.UpdatePhase == wpHealth {
		version, err := execute("wordpress_health")
		if err == nil && managedWordPressVersion.MatchString(version) {
			return checkpoint(wpFinished, "succeeded", "", version, repository.JobSucceeded)
		}
		if err := checkpoint(wpRestore, "running", "WordPress health check failed after the update", "", ""); err != nil {
			return err
		}
	}
	if item.UpdatePhase != wpRestore {
		return errors.New("invalid WordPress update checkpoint")
	}
	reason := strings.TrimSuffix(item.UpdateReason, rollbackFailureSuffix)
	out, err := execute("wordpress_restore")
	if err == nil && out == "restored" {
		return checkpoint(wpFinished, "rolled_back", reason, "", repository.JobFailed)
	}
	if job.Attempts < job.MaxAttempts {
		_, err := w.handleFailure(ctx, job, "Could not restore the WordPress snapshot")
		return err
	}
	return checkpoint(wpRestore, "rollback_failed", reason+rollbackFailureSuffix, "", repository.JobDead)
}

func (w *Worker) scopedWordPressUpdate(ctx context.Context, job repository.Job, item repository.WordPressInstall, input WordPressUpdateInput) (func(string) (string, error), error) {
	tenant, err := w.store.Tenants().ByID(ctx, item.TenantID)
	if err != nil || tenant.Status != "active" {
		return nil, errors.New("WordPress update tenant unavailable")
	}
	site, err := w.store.Sites().ByID(ctx, item.SiteID)
	if err != nil || site.TenantID != tenant.ID || site.Runtime != "php" || site.DeploymentStatus != "active" {
		return nil, errors.New("WordPress update site unavailable")
	}
	// Restore must still work if the domain changed after the snapshot.
	if item.UpdatePhase == wpSnapshot {
		if _, err := WordPressHostname(ctx, w.store, site, item.Hostname); err != nil {
			return nil, err
		}
	}
	grant, err := w.store.ManagedDatabaseGrants().ByID(ctx, item.GrantID)
	if err != nil || grant.DatabaseID != item.DatabaseID || grant.UserID != item.DatabaseUserID {
		return nil, errors.New("WordPress managed grant unavailable")
	}
	fields, err := (DatabaseTarget{"grant", item.GrantID}).Input(ctx, w.store, tenant.ID, "mysql_grant")
	if err != nil {
		return nil, err
	}
	client, err := agentclient.ForTenant(ctx, w.store, w.defaultAgent, tenant)
	if err != nil {
		return nil, err
	}
	raw, err := json.Marshal(map[string]any{
		"tenant_linux_user": tenant.SystemID, "unix_uid": tenant.UnixUID, "site_id": site.ID,
		"job_id": job.ID, "hostname": item.Hostname, "db_name": fields["db_name"], "username": fields["username"],
		"core": input.Core, "plugins": input.Plugins, "themes": input.Themes,
	})
	if err != nil {
		return nil, err
	}
	return func(action string) (string, error) {
		res, err := client.Execute(ctx, agentclient.ExecuteRequest{Action: action, Tenant: tenant.SystemID, JobID: job.ID, Payload: raw})
		if err != nil || res.Status != "ok" {
			return "", errors.New("agent did not confirm WordPress update phase")
		}
		return res.Output, nil
	}, nil
}
