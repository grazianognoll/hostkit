package jobs

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"regexp"
	"time"

	"github.com/emanuele/hostkit/backend/internal/agentclient"
	"github.com/emanuele/hostkit/backend/internal/deployments"
	"github.com/emanuele/hostkit/backend/internal/storage/repository"
)

const (
	DeployReleaseAction   = "deploy_release"
	RollbackReleaseAction = "rollback_release"
)

func (w *Worker) deployRelease(ctx context.Context, job repository.Job, payload JobPayload) error {
	fail := func(message string) error { return w.finish(ctx, job, repository.JobFailed, message) }
	if job.TenantID == nil {
		return fail("deployment tenant unavailable")
	}
	tenantID := *job.TenantID
	var input struct {
		SiteID int64 `json:"site_id"`
	}
	if json.Unmarshal(payload.Input, &input) != nil || input.SiteID <= 0 {
		return fail("deployment site unavailable")
	}
	d, err := w.store.Deployments().Get(ctx, tenantID, input.SiteID, job.ID)
	if err != nil {
		return fail("deployment site unavailable")
	}
	tenant, err := w.store.Tenants().ByID(ctx, tenantID)
	if err != nil || tenant.Status != "active" {
		return fail("deployment tenant unavailable")
	}
	settings, err := w.store.Deployments().Settings(ctx, d.SiteID)
	if err != nil {
		return fail("deployment retention unavailable")
	}
	if settings.Keep == 0 {
		settings.Keep, err = w.store.Deployments().PlanRetention(ctx, tenantID)
		if err != nil {
			return fail("deployment retention unavailable")
		}
	}
	active, err := w.store.Deployments().ActiveNumber(ctx, d.SiteID)
	if err != nil {
		return fail("active release metadata unavailable")
	}
	client, err := agentclient.ForTenant(ctx, w.store, w.defaultAgent, tenant)
	if err != nil {
		return fail("deployment agent unavailable")
	}
	// Agent requests are constructed entirely from tenant-owned records.
	inputFields := map[string]any{"site_id": d.SiteID, "tenant_linux_user": tenant.SystemID,
		"unix_uid": tenant.UnixUID, "number": d.Number, "format": d.Format, "keep": settings.Keep, "expected_active": active}
	if d.Operation == "deploy" {
		build := map[string]any{"preset": settings.Preset, "working_dir": settings.WorkingDir, "output_dir": settings.OutputDir}
		if d.BuildOverride != "" {
			settings.Preset = d.BuildOverride
			build["preset"] = settings.Preset
		}
		if settings.Preset != "none" || d.Format == "git" {
			limits, err := repository.TenantResourceLimits(ctx, w.store, tenantID)
			if err != nil {
				return fail("deployment build budget unavailable")
			}
			build["cpu"], build["memory"], build["pids"] = min(limits.CPU, limits.TotalCPU), min(limits.MemoryMB, limits.TotalMemory), min(limits.PIDs, limits.TotalPIDs)
		}
		inputFields["build"] = build
	}
	if d.Format == "git" {
		source := deployments.GitSource{Type: "git", URL: d.GitURL, Ref: d.GitRef, Subdir: d.GitSubdir}
		if !source.Normalize() {
			return fail("invalid stored Git source")
		}
		var secret []byte
		credential, err := w.store.Deployments().Credential(ctx, tenantID, d.SiteID)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return fail("Git credential unavailable")
		}
		if err == nil && credential.URL == source.URL {
			secret, err = w.secrets.Open(credential.Envelope, deployments.CredentialAAD(tenantID, d.SiteID, credential.Kind, credential.URL))
			if err != nil {
				return fail("Git credential unavailable")
			}
		}
		inputFields["git"] = map[string]any{"source": source, "credential": string(secret)}
	}
	payloadRaw, err := json.Marshal(inputFields)
	if err != nil {
		return fail("deployment metadata unavailable")
	}
	req := agentclient.ExecuteRequest{Tenant: tenant.SystemID, JobID: job.ID, Payload: payloadRaw}
	callCtx, cancel := context.WithTimeout(ctx, 18*time.Minute)
	defer cancel()
	var response agentclient.ExecuteResponse
	var cleanupArtifact func()
	switch d.Operation {
	case "deploy":
		req.Action = DeployReleaseAction
		if d.Format == "git" {
			response, err = client.Execute(callCtx, req)
			if err != nil {
				return fail("Git deployment agent unavailable")
			}
			break
		}
		root, err := deployments.OpenSpool()
		if err != nil {
			return fail("deployment spool unavailable")
		}
		defer root.Close()
		file, err := deployments.OpenArtifact(root, d.ArtifactRef)
		if err != nil {
			return fail("deployment artifact unavailable")
		}
		defer file.Close()
		info, err := file.Stat()
		if err != nil {
			return fail("deployment artifact unavailable")
		}
		cleanupArtifact = func() { _ = root.Remove(d.ArtifactRef) }
		response, err = client.Deploy(callCtx, req, d.Digest, file, info.Size())
		if err != nil {
			if finishErr := fail("deployment agent transport or artifact verification failed"); finishErr != nil {
				return finishErr
			}
			cleanupArtifact()
			return nil
		}
	case "rollback":
		req.Action = RollbackReleaseAction
		response, err = client.Execute(callCtx, req)
		if err != nil {
			return fail("release activation failed")
		}
	default:
		return fail("unsupported deployment operation")
	}
	phases := safeDeploymentPhases(response.Phases)
	finish := func(status repository.JobStatus, detail string, activate func(context.Context) error) error {
		err := w.store.WithDatabaseTransaction(ctx, tenantID, func(ctx context.Context) error {
			if activate != nil {
				if err := activate(ctx); err != nil {
					return err
				}
			}
			if err := w.store.Deployments().SetPhases(ctx, job.ID, phases); err != nil {
				return err
			}
			return w.finish(ctx, job, status, detail)
		})
		if err == nil && cleanupArtifact != nil {
			cleanupArtifact()
		}
		return err
	}
	switch response.Status {
	case "canceled":
		return finish(repository.JobCanceled, "deployment canceled", nil)
	case "failed":
		return finish(repository.JobFailed, "deployment failed during fetch, extraction, build or activation", nil)
	}
	var result struct {
		Number    *int64  `json:"number"`
		Previous  *int64  `json:"previous"`
		Size      int64   `json:"size"`
		Pruned    []int64 `json:"pruned"`
		GitCommit string  `json:"git_commit"`
	}
	if json.Unmarshal([]byte(response.Output), &result) != nil || result.Number == nil || *result.Number != d.Number ||
		result.Previous == nil || *result.Previous != active || result.Size < 0 || len(result.Pruned) > 20000 || (d.Format == "git" && (!deploymentCommit.MatchString(result.GitCommit) || (deploymentCommit.MatchString(d.GitRef) && result.GitCommit != d.GitRef))) {
		return finish(repository.JobFailed, "invalid deployment confirmation", nil)
	}
	return finish(repository.JobSucceeded, "release activated", func(ctx context.Context) error {
		if d.Format == "git" {
			if err := w.store.Deployments().SetGitCommit(ctx, d, result.GitCommit); err != nil {
				return err
			}
		}
		return w.store.Deployments().Activate(ctx, d, *result.Previous, result.Size, result.Pruned, time.Now().UnixMilli())
	})
}

var deploymentCommit = regexp.MustCompile(`^([0-9a-f]{40}|[0-9a-f]{64})$`)

func safeDeploymentPhases(input []agentclient.DeploymentPhase) string {
	known := map[string]int{"clone": 1, "extract": 2, "build": 3, "activate": 4, "healthcheck": 5}
	phases := []agentclient.DeploymentPhase{}
	var ordinal int
	for _, phase := range input {
		rank := known[phase.Name]
		if rank <= ordinal || phase.At <= 0 {
			continue
		}
		phases = append(phases, phase)
		ordinal = rank
	}
	encoded, _ := json.Marshal(phases)
	return string(encoded)
}
