package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"

	"github.com/emanuele/hostkit/backend/internal/jobs"
	"github.com/emanuele/hostkit/backend/internal/storage/repository"
)

type wordpressUpdateRequest struct {
	jobs.WordPressUpdateOptions
	Confirm bool `json:"confirm"`
}

func (s *Server) queueWordPressUpdate(w http.ResponseWriter, r *http.Request, site repository.Site) {
	w.Header().Set("Cache-Control", "no-store")
	var request wordpressUpdateRequest
	if err := decodeJSON(r, s.cfg.MaxBodyBytes, &request); err != nil {
		writeJSON(w, 400, map[string]string{"error": "invalid WordPress update request"})
		return
	}
	if !request.Confirm {
		writeJSON(w, 400, map[string]string{"error": "WordPress update requires confirm: true"})
		return
	}
	if err := request.Validate(); err != nil {
		writeJSON(w, 400, map[string]string{"error": err.Error()})
		return
	}
	ctx := r.Context()
	user := principalFromContext(ctx).User
	var job repository.Job
	err := s.store.WithDatabaseTransaction(ctx, site.TenantID, func(ctx context.Context) error {
		current, err := s.store.Sites().ByID(ctx, site.ID)
		if err != nil {
			return err
		}
		if current.TenantID != site.TenantID || current.Runtime != "php" || current.DeploymentStatus != "active" {
			return databaseRequestError{"WordPress updates require an active PHP site", 409}
		}
		link, err := s.store.WordPress().Staging(ctx, site.TenantID, site.ID)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if err == nil {
			job, err := s.store.Jobs().ByID(ctx, link.JobID)
			if err != nil {
				return err
			}
			if job.Status == repository.JobPending || job.Status == repository.JobRunning ||
				jobs.StagingPushUnfinished(link) ||
				link.SiteID == site.ID && (!link.Ready || link.Operation == "delete") {
				return databaseRequestError{"A staging operation or rollback is in progress", 409}
			}
		}
		item, err := s.store.WordPress().BySite(ctx, site.TenantID, site.ID)
		if errors.Is(err, sql.ErrNoRows) || err == nil && item.Status != "installed" {
			return databaseRequestError{"WordPress must be installed before updating", 409}
		}
		if err != nil {
			return err
		}
		if item.UpdateStatus == "queued" || item.UpdateStatus == "running" {
			return databaseRequestError{"A WordPress update is already in progress", 409}
		}
		if item.UpdateStatus == "rollback_failed" {
			return databaseRequestError{"Resolve the previous WordPress rollback before updating", 409}
		}
		if _, err := jobs.WordPressHostname(ctx, s.store, current, item.Hostname); err != nil {
			return databaseRequestError{"WordPress requires its active verified domain", 409}
		}
		raw, err := json.Marshal(jobs.WordPressUpdateInput{WordPressUpdateOptions: request.WordPressUpdateOptions, SiteID: item.SiteID})
		if err != nil {
			return err
		}
		job, err = s.enqueueAgentJob(ctx, user, &item.TenantID, jobs.JobPayload{Action: jobs.WordPressUpdateAction, Input: raw})
		if err != nil {
			return err
		}
		if err := s.store.WordPress().QueueUpdate(ctx, item, job.ID); err != nil {
			return err
		}
		return s.audit(ctx, &user, jobs.WordPressUpdateAction, fmt.Sprintf("site:%d", item.SiteID), "queued", fmt.Sprintf(`{"job_id":%d}`, job.ID))
	})
	var requestError databaseRequestError
	switch {
	case errors.As(err, &requestError):
		writeJSON(w, requestError.status, map[string]string{"error": requestError.message})
	case errors.Is(err, repository.ErrJobChanged):
		writeJSON(w, 409, map[string]string{"error": "WordPress update state changed"})
	case err != nil:
		writeJSON(w, 500, map[string]string{"error": "could not queue WordPress update"})
	default:
		writeJSON(w, 202, map[string]any{"job_id": job.ID, "job_status": job.Status})
	}
}
