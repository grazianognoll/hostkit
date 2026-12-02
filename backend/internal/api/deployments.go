package api

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/emanuele/hostkit/backend/internal/agentclient"
	"github.com/emanuele/hostkit/backend/internal/deployments"
	"github.com/emanuele/hostkit/backend/internal/jobs"
	"github.com/emanuele/hostkit/backend/internal/storage/repository"
)

const deploymentCollection = "/sites/{id}/deployments"

var deploymentUploads = make(chan struct{}, 4)

func (s *Server) ownsDeploymentSite(ctx context.Context, tenantID, siteID int64) error {
	site, err := s.store.Sites().ByID(ctx, siteID)
	if err == nil && site.TenantID != tenantID {
		return sql.ErrNoRows
	}
	return err
}

func writeDeploymentError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, sql.ErrNoRows):
		writeJSON(w, 404, map[string]string{"code": "not_found"})
	case errors.Is(err, repository.ErrDeployInProgress):
		writeJSON(w, 409, map[string]string{"code": "deploy_in_progress"})
	case errors.Is(err, repository.ErrDeployRate):
		w.Header().Set("Retry-After", "60")
		writeJSON(w, 429, map[string]string{"code": "rate_limited"})
	case errors.Is(err, repository.ErrJobChanged):
		writeJSON(w, 409, map[string]string{"code": "conflict"})
	default:
		writeJSON(w, 503, map[string]string{"code": "unavailable"})
	}
}

func (s *Server) uploadDeployment(w http.ResponseWriter, r *http.Request, route v1Route, tenantID, apiKeyID int64, wait time.Duration, page v1Page) {
	ctx := r.Context()
	siteID, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err := s.ownsDeploymentSite(ctx, tenantID, siteID); err != nil {
		status, code := 503, "unavailable"
		if errors.Is(err, sql.ErrNoRows) {
			status, code = 404, "not_found"
		}
		writeV1Error(w, status, code, nil)
		return
	}
	media, params, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	formats := map[string]string{"application/gzip": "tar.gz", "application/zip": "zip"}
	format := formats[media]
	if err != nil || len(params) != 0 || format == "" {
		writeV1Error(w, 400, "validation_failed", map[string]any{"param": "Content-Type"})
		return
	}
	limit := deployments.UploadLimit()
	if limit == 0 {
		writeV1Error(w, 503, "unavailable", nil)
		return
	}
	if r.ContentLength > limit {
		writeV1Error(w, 413, "artifact_too_large", nil)
		return
	}
	select {
	case deploymentUploads <- struct{}{}:
		defer func() { <-deploymentUploads }()
	default:
		w.Header().Set("Retry-After", "1")
		writeV1Error(w, 429, "rate_limited", nil)
		return
	}
	root, err := deployments.OpenSpool()
	if err != nil {
		writeV1Error(w, 503, "unavailable", nil)
		return
	}
	defer root.Close()
	file, err := os.CreateTemp(root.Name(), "artifact-")
	if err != nil {
		writeV1Error(w, 503, "unavailable", nil)
		return
	}
	ref := filepath.Base(file.Name())
	queued := false
	defer func() {
		if !queued {
			_ = root.Remove(ref)
		}
	}()
	hash := sha256.New()
	n, copyErr := io.Copy(io.MultiWriter(file, hash), http.MaxBytesReader(w, r.Body, limit))
	closeErr := file.Close()
	var oversized *http.MaxBytesError
	switch {
	case errors.As(copyErr, &oversized):
		writeV1Error(w, 413, "artifact_too_large", nil)
		return
	case copyErr != nil || closeErr != nil || n == 0:
		writeV1Error(w, 400, "invalid_request", nil)
		return
	}
	digest := fmt.Sprintf("%x", hash.Sum(nil))
	complete, ok := s.v1Reserve(w, r, tenantID, apiKeyID, []byte(format+":"+digest))
	if !ok {
		return
	}
	out := newV1Response()
	user := principalFromContext(ctx).User
	d := repository.SiteDeployment{SiteID: siteID, Operation: "deploy", Format: format, ArtifactRef: ref, Digest: digest}
	if err := s.queueDeployment(ctx, user, apiKeyID, &d, nil); err != nil {
		writeDeploymentError(out, err)
	} else {
		queued = true
		writeJSON(out, 202, map[string]any{"id": d.JobID, "job_id": d.JobID, "site_id": d.SiteID, "release_number": d.Number, "links": deploymentView(d)["links"]})
	}
	response := newV1Response()
	response.Header().Set("X-Request-ID", w.Header().Get("X-Request-ID"))
	s.v1Render(response, r, route, tenantID, wait, page, out)
	if complete != nil {
		complete(response)
	}
	for key, values := range response.Header() {
		w.Header()[key] = values
	}
	w.WriteHeader(response.status)
	_, _ = w.Write(response.body.Bytes())
}

func (s *Server) queueDeployment(ctx context.Context, user repository.User, keyID int64, d *repository.SiteDeployment, target *int64) error {
	d.CreatedAt = time.Now().Unix()
	trigger := "user"
	if keyID != 0 {
		trigger = "api_key"
	}
	return s.store.WithDatabaseTransaction(ctx, *user.TenantID, func(ctx context.Context) error {
		return s.queueDeploymentTx(ctx, user, keyID, d, target, trigger)
	})
}

func deploymentKeyID(p Principal) int64 {
	if p.APIKey != nil {
		return p.APIKey.ID
	}
	return 0
}

func (s *Server) queueDeploymentTx(ctx context.Context, user repository.User, keyID int64, d *repository.SiteDeployment, target *int64, trigger string) error {
	tenantID := *user.TenantID
	repo := s.store.Deployments()
	if err := s.ownsDeploymentSite(ctx, tenantID, d.SiteID); err != nil {
		return err
	}
	if _, err := s.store.WordPress().BySite(ctx, tenantID, d.SiteID); err == nil {
		return repository.ErrJobChanged
	} else if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if err := repo.Admit(ctx, tenantID, d.SiteID, d.CreatedAt-60); err != nil {
		return err
	}
	var err error
	action := jobs.RollbackReleaseAction
	if d.Operation == "deploy" {
		action = jobs.DeployReleaseAction
		release := repository.SiteRelease{CreatedAt: d.CreatedAt, ArtifactSHA256: d.Digest, TriggerKind: trigger}
		if keyID != 0 {
			release.TriggeredBy = &keyID
		}
		if d.Format == "git" {
			release.Source, release.GitURL, release.GitRef = "git", d.GitURL, d.GitRef
		}
		d.Number, err = repo.Reserve(ctx, d.SiteID, release)
	} else {
		d.Number, err = repo.RollbackTarget(ctx, tenantID, d.SiteID, target)
	}
	if err != nil {
		return err
	}
	job, err := s.enqueueAgentActionJob(ctx, user, action, &tenantID, map[string]any{"site_id": d.SiteID}, 1)
	if err != nil {
		return err
	}
	d.JobID = job.ID
	return repo.Create(ctx, *d)
}

func (s *Server) handleSiteDeployment(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	p := principalFromContext(ctx)
	tenantID := *p.User.TenantID
	siteID, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err := s.ownsDeploymentSite(ctx, tenantID, siteID); err != nil {
		writeDeploymentError(w, err)
		return
	}
	repo := s.store.Deployments()
	page, paginated := ctx.Value(v1PageKey).(v1Page)
	if !paginated {
		page = v1Page{limit: 50}
	}
	switch {
	case r.Method == POST && r.PathValue("dep") == "":
		var input struct {
			Release *int64 `json:"release"`
		}
		if decodeJSON(r, s.cfg.MaxBodyBytes, &input) != nil || (input.Release != nil && *input.Release < 0) {
			writeJSON(w, 400, map[string]string{"code": "validation_failed"})
			return
		}
		d := repository.SiteDeployment{SiteID: siteID, Operation: "rollback"}
		if err := s.queueDeployment(ctx, p.User, deploymentKeyID(p), &d, input.Release); err != nil {
			writeDeploymentError(w, err)
			return
		}
		writeJSON(w, 202, map[string]any{"id": d.JobID, "job_id": d.JobID, "site_id": d.SiteID, "release_number": d.Number, "links": deploymentView(d)["links"]})
	case r.Method == PUT:
		input := repository.DeploymentSettings{Preset: "none"}
		if decodeJSON(r, s.cfg.MaxBodyBytes, &input) != nil || input.Keep < 1 || input.Keep > 20 ||
			(input.Preset != "none" && input.Preset != "npm" && input.Preset != "composer") ||
			!deployments.ValidBuildPath(input.WorkingDir) || !deployments.ValidBuildPath(input.OutputDir) {
			writeJSON(w, 400, map[string]string{"code": "validation_failed"})
			return
		}
		err := s.store.WithDatabaseTransaction(ctx, tenantID, func(ctx context.Context) error {
			if err := s.ownsDeploymentSite(ctx, tenantID, siteID); err != nil {
				return err
			}
			return repo.SetSettings(ctx, siteID, input)
		})
		if err != nil {
			writeDeploymentError(w, err)
			return
		}
		writeJSON(w, 200, input)
	case r.PathValue("dep") != "":
		s.deploymentDetail(w, r, tenantID, siteID)
	case strings.HasSuffix(r.URL.Path, "/releases"):
		items, err := repo.Releases(ctx, tenantID, siteID, page.before(), page.limit+1)
		if err != nil {
			writeDeploymentError(w, err)
			return
		}
		if len(items) == 0 && page.cursor == "" {
			site, err := s.store.Sites().ByID(ctx, siteID)
			if err != nil || site.TenantID != tenantID {
				writeDeploymentError(w, sql.ErrNoRows)
				return
			}
			items = append(items, repository.SiteRelease{Number: 0, Source: "manual", Status: "active", CreatedAt: site.CreatedAt.Unix()})
		}
		views := make([]any, 0, len(items))
		for _, item := range items {
			var activated *time.Time
			if item.ActivatedAt != nil {
				value := time.UnixMilli(*item.ActivatedAt).UTC()
				activated = &value
			}
			view := map[string]any{"id": strconv.FormatInt(item.Number, 10), "number": item.Number, "source": item.Source,
				"artifact_sha256": item.ArtifactSHA256, "status": item.Status, "created_at": time.Unix(item.CreatedAt, 0).UTC(),
				"activated_at": activated, "git_url": item.GitURL, "git_ref": item.GitRef, "git_commit": item.GitCommit, "trigger_kind": item.TriggerKind, "size_bytes": item.Size, "triggered_by_api_key_id": item.TriggeredBy, "pruned": item.Pruned}
			if item.DeploymentID != nil {
				view["links"] = map[string]string{"logs": fmt.Sprintf("/api/v1/sites/%d/deployments/%d/logs", siteID, *item.DeploymentID)}
			}
			views = append(views, view)
		}
		writeJSON(w, 200, map[string]any{"items": views})
	default:
		items, err := repo.List(ctx, tenantID, siteID, page.before(), page.limit+1)
		if err != nil {
			writeDeploymentError(w, err)
			return
		}
		views := make([]any, 0, len(items))
		for _, item := range items {
			views = append(views, deploymentView(item))
		}
		writeJSON(w, 200, map[string]any{"items": views})
	}
}

func deploymentView(d repository.SiteDeployment) map[string]any {
	return map[string]any{"id": d.JobID, "site_id": d.SiteID, "operation": d.Operation, "release_number": d.Number,
		"created_at": time.Unix(d.CreatedAt, 0).UTC(), "status": d.Status,
		"links": map[string]string{"self": fmt.Sprintf("/api/v1/sites/%d/deployments/%d", d.SiteID, d.JobID),
			"job": fmt.Sprintf("/api/v1/jobs/%d", d.JobID), "logs": fmt.Sprintf("/api/v1/sites/%d/deployments/%d/logs", d.SiteID, d.JobID)}}
}

func (s *Server) deploymentDetail(w http.ResponseWriter, r *http.Request, tenantID, siteID int64) {
	ctx := r.Context()
	id, _ := strconv.ParseInt(r.PathValue("dep"), 10, 64)
	d, err := s.store.Deployments().Get(ctx, tenantID, siteID, id)
	if err != nil {
		writeDeploymentError(w, err)
		return
	}
	job, err := s.store.Jobs().ByID(ctx, id)
	if err != nil {
		writeDeploymentError(w, err)
		return
	}
	if r.Method == POST {
		err := s.store.Jobs().ChangeJob(ctx, job, repository.JobCanceled, "{}")
		if errors.Is(err, repository.ErrJobChanged) && d.Operation == "deploy" && job.Status == repository.JobRunning {
			s.cancelRunningDeployment(w, r, tenantID, d)
			return
		}
		if err != nil {
			writeDeploymentError(w, err)
			return
		}
		if d.ArtifactRef != "" {
			if root, err := deployments.OpenSpool(); err == nil {
				_ = root.Remove(d.ArtifactRef)
				root.Close()
			}
		}
		d.Status = repository.JobCanceled
		writeJSON(w, 200, deploymentView(d))
		return
	}
	events := []map[string]any{{"phase": "queued", "at": job.CreatedAt, "message": "Deployment queued."}}
	if job.StartedAt != nil {
		events = append(events, map[string]any{"phase": "processing", "at": job.StartedAt, "message": "Agent processing started."})
	}
	if job.FinishedAt != nil {
		var phases []agentclient.DeploymentPhase
		if json.Unmarshal([]byte(d.PhasesJSON), &phases) == nil {
			for _, phase := range phases {
				message := map[string]string{"clone": "Fetching the Git revision in isolation.", "extract": "Extracting the verified archive.", "build": "Running the isolated build preset.",
					"activate": "Switching the active release.", "healthcheck": "Checking recreated runtime services."}[phase.Name]
				if message != "" {
					events = append(events, map[string]any{"phase": phase.Name, "at": time.UnixMilli(phase.At).UTC(), "message": message})
				}
			}
		}
		message := "Deployment failed. Check artifact limits, build configuration and site runtime health."
		if d.Format == "git" {
			message = "Deployment failed. Check repository access, agent Git configuration, archive limits and runtime health."
		}
		switch job.Status {
		case repository.JobSucceeded:
			message = "Release activated."
		case repository.JobCanceled:
			message = "Deployment canceled."
		}
		events = append(events, map[string]any{"phase": job.Status, "at": job.FinishedAt, "message": message})
	}
	if !strings.HasSuffix(r.URL.Path, "/logs") {
		view := deploymentView(d)
		view["phases"] = events
		writeJSON(w, 200, view)
		return
	}
	var cursor int
	if raw := r.URL.Query().Get("cursor"); raw != "" {
		cursor, err = strconv.Atoi(raw)
		if err != nil || cursor < 0 || cursor > len(events) {
			writeJSON(w, 400, map[string]string{"code": "invalid_request"})
			return
		}
	}
	writeJSON(w, 200, map[string]any{"entries": events[cursor:], "next_cursor": strconv.Itoa(len(events)), "done": job.FinishedAt != nil})
}

func (s *Server) cancelRunningDeployment(w http.ResponseWriter, r *http.Request, tenantID int64, d repository.SiteDeployment) {
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	tenant, err := s.store.Tenants().ByID(ctx, tenantID)
	if err != nil {
		writeDeploymentError(w, err)
		return
	}
	client, err := agentclient.ForTenant(ctx, s.store, s.cfg.AgentClient, tenant)
	if err != nil {
		writeDeploymentError(w, err)
		return
	}
	out, err := client.Execute(ctx, agentclient.ExecuteRequest{Action: "cancel_deploy_release", Tenant: tenant.SystemID, JobID: d.JobID, Payload: []byte("{}")})
	if err != nil || out.Status != "canceling" {
		writeDeploymentError(w, repository.ErrJobChanged)
		return
	}
	view := deploymentView(d)
	view["cancel_requested"] = true
	view["job_id"] = d.JobID
	writeJSON(w, 202, view)
}
