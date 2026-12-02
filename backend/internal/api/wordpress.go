package api

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"

	"github.com/emanuele/hostkit/backend/internal/jobs"
	"github.com/emanuele/hostkit/backend/internal/storage/repository"
)

func (s *Server) siteWordPress(w http.ResponseWriter, r *http.Request, site repository.Site, claim bool) {
	ctx := r.Context()
	w.Header().Set("Cache-Control", "no-store")
	if claim {
		var password []byte
		err := s.store.WithDatabaseTransaction(ctx, site.TenantID, func(ctx context.Context) error {
			box, err := s.store.WordPress().ConsumeResult(ctx, site.TenantID, site.ID)
			if err != nil {
				return err
			}
			password, err = s.cfg.JobSecrets.Open(box, jobs.WordPressResultAAD(site.TenantID, site.ID))
			return err
		})
		switch {
		case errors.Is(err, sql.ErrNoRows):
			writeJSON(w, 404, map[string]string{"error": "password is unavailable or has already been shown"})
		case err != nil:
			writeJSON(w, 500, map[string]string{"error": "could not read the password"})
		default:
			writeJSON(w, 200, map[string]string{"password": string(password)})
		}
		return
	}
	if r.Method == http.MethodGet {
		item, err := s.store.WordPress().BySite(ctx, site.TenantID, site.ID)
		if errors.Is(err, sql.ErrNoRows) {
			writeJSON(w, 200, map[string]string{"status": "not_installed"})
			return
		}
		if err != nil {
			w.WriteHeader(500)
			return
		}
		job, err := s.store.Jobs().ByID(ctx, item.JobID)
		if err != nil || job.TenantID == nil || *job.TenantID != site.TenantID {
			w.WriteHeader(500)
			return
		}
		isStaging := job.Type == jobs.WordPressStagingAction
		switch job.Status {
		case repository.JobSucceeded:
			job.Error = nil
		case repository.JobFailed, repository.JobDead, repository.JobCanceled:
			item.Status = "failed"
		}
		writeJSON(w, 200, struct {
			repository.WordPressInstall
			Staging   bool                 `json:"staging,omitempty"`
			JobStatus repository.JobStatus `json:"job_status"`
			Error     *string              `json:"error,omitempty"`
		}{item, isStaging, job.Status, job.Error})
		return
	}
	var input jobs.WordPressInput
	if err := decodeJSON(r, s.cfg.MaxBodyBytes, &input); err != nil {
		writeJSON(w, 400, map[string]string{"error": "invalid install request"})
		return
	}
	if err := input.Validate(); err != nil {
		writeJSON(w, 400, map[string]string{"error": err.Error()})
		return
	}
	user := principalFromContext(ctx).User
	var job repository.Job
	err := s.store.WithDatabaseTransaction(ctx, site.TenantID, func(ctx context.Context) error {
		current, err := s.store.Sites().ByID(ctx, site.ID)
		if err != nil {
			return err
		}
		if current.TenantID != site.TenantID || current.Runtime != "php" || current.DeploymentStatus != "active" {
			return databaseRequestError{"WordPress requires an active PHP site", 409}
		}
		link, err := s.store.WordPress().Staging(ctx, site.TenantID, site.ID)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if link.SiteID == site.ID {
			return databaseRequestError{"Manage the staging clone from its live site", 409}
		}
		previous, err := s.store.WordPress().BySite(ctx, site.TenantID, site.ID)
		if err == nil {
			if err := s.replaceUnstartedWordPress(ctx, previous); err != nil {
				return err
			}
		} else if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		activeRelease, err := s.store.Deployments().ActiveNumber(ctx, current.ID)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if activeRelease != 0 {
			return databaseRequestError{"WordPress requires active release zero", 409}
		}
		hostname, err := jobs.WordPressHostname(ctx, s.store, current, "")
		if err != nil {
			return databaseRequestError{"WordPress requires an active verified domain", 409}
		}
		tenant, err := s.store.Tenants().ByID(ctx, current.TenantID)
		if err != nil {
			return err
		}
		if !s.tenantHasFeature(ctx, tenant.ID, "mysql") {
			return databaseRequestError{"database management is disabled for this tenant", 403}
		}
		limits, err := s.loadPlanLimits(ctx, tenant.ID)
		if err != nil {
			return err
		}
		if _, err := jobs.WordPressSitePHPSettings(ctx, s.store, current); err != nil {
			return databaseRequestError{"WordPress needs PHP settings that allow at least 64 MiB per worker within the site runtime budget", 409}
		}
		var suffix [5]byte
		rand.Read(suffix[:])
		name := "wp" + hex.EncodeToString(suffix[:])
		request := databaseRequest{Name: name, Engine: "mysql"}
		db, _, _, err := s.createDatabaseResource(ctx, tenant, "database", request, limits)
		if err != nil {
			return err
		}
		dbUser, _, _, err := s.createDatabaseResource(ctx, tenant, "user", request, limits)
		if err != nil {
			return err
		}
		grant, err := s.store.ManagedDatabaseGrants().Create(ctx, repository.ManagedDatabaseGrant{
			DatabaseID: db, UserID: dbUser, Privilege: "ALL", Status: "provisioning",
		})
		if err != nil {
			return err
		}
		raw, err := json.Marshal(jobs.WordPressJobInput{
			WordPressInput: input, SiteID: current.ID, DBPassword: rand.Text() + "a!", AdminPassword: rand.Text(),
		})
		if err != nil {
			return err
		}
		job, err = s.enqueueAgentJob(ctx, user, &tenant.ID, jobs.JobPayload{Action: jobs.WordPressInstallAction, Input: raw})
		if err != nil {
			return err
		}
		for kind, id := range map[string]int64{"database": db, "user": dbUser, "grant": grant.ID} {
			err := s.store.SetDatabaseOperation(ctx, kind, tenant.ID, id, repository.DatabaseOperation{Status: "provisioning", LastJobID: job.ID})
			if err != nil {
				return err
			}
		}
		err = s.store.WordPress().Create(ctx, repository.WordPressInstall{
			SiteID: current.ID, TenantID: tenant.ID, JobID: job.ID, DatabaseID: db, DatabaseUserID: dbUser, GrantID: grant.ID,
			Version: jobs.WordPressVersion, AdminUser: input.AdminUser, Hostname: hostname,
		})
		if err != nil {
			return err
		}
		return s.audit(ctx, &user, "wordpress.install", fmt.Sprintf("site:%d", current.ID), "queued", "{}")
	})
	var requestError databaseRequestError
	switch {
	case errors.As(err, &requestError):
		writeJSON(w, requestError.status, map[string]string{"error": requestError.message})
	case errors.Is(err, repository.ErrDatabaseLimit):
		writeJSON(w, 403, map[string]string{"error": "database limit reached"})
	case err != nil:
		writeJSON(w, 500, map[string]string{"error": "could not queue WordPress installation"})
	default:
		writeJSON(w, 202, map[string]any{"job_id": job.ID, "job_status": job.Status})
	}
}

func (s *Server) replaceUnstartedWordPress(ctx context.Context, item repository.WordPressInstall) error {
	if item.Phase != 0 {
		return databaseRequestError{"an installation already exists for this site", 409}
	}
	// No host database actions have run before checkpoint one. Verify each
	// reservation still belongs to this job before releasing its plan slot.
	for kind, id := range map[string]int64{"database": item.DatabaseID, "user": item.DatabaseUserID, "grant": item.GrantID} {
		op, err := s.store.DatabaseOperation(ctx, kind, item.TenantID, id)
		if err != nil || op.Status != "provisioning" || op.LastJobID != item.JobID {
			return databaseRequestError{"an installation already exists for this site", 409}
		}
	}
	if err := s.store.WordPress().RemoveUnstarted(ctx, item); err != nil {
		if errors.Is(err, repository.ErrJobChanged) {
			return databaseRequestError{"an installation already exists for this site", 409}
		}
		return err
	}
	if err := s.store.ManagedDatabaseGrants().DeleteByID(ctx, item.GrantID); err != nil {
		return err
	}
	if err := s.store.ManagedDatabaseUsers().DeleteByID(ctx, item.DatabaseUserID); err != nil {
		return err
	}
	return s.store.ManagedDatabases().DeleteByID(ctx, item.DatabaseID)
}

func (s *Server) resumeWordPress(w http.ResponseWriter, r *http.Request, site repository.Site) {
	w.Header().Set("Cache-Control", "no-store")
	user := principalFromContext(r.Context()).User
	var id int64
	err := s.store.WithDatabaseTransaction(r.Context(), site.TenantID, func(ctx context.Context) error {
		item, err := s.store.WordPress().BySite(ctx, site.TenantID, site.ID)
		if err != nil {
			return err
		}
		if item.Status == "installed" && item.UpdateStatus == "rollback_failed" && item.UpdateJobID != nil {
			job, err := s.store.Jobs().ByID(ctx, *item.UpdateJobID)
			if err != nil {
				return err
			}
			if job.Type != jobs.WordPressUpdateAction || job.TenantID == nil || *job.TenantID != site.TenantID || job.Status != repository.JobDead {
				return repository.ErrJobChanged
			}
			if err := s.store.Jobs().ChangeJob(ctx, job, repository.JobPending, job.Payload); err != nil {
				return err
			}
			if err := s.store.WordPress().ResumeUpdateRollback(ctx, item); err != nil {
				return err
			}
			id = job.ID
			return s.audit(ctx, &user, "wordpress.update.resume_rollback", fmt.Sprintf("site:%d", site.ID), "queued", "{}")
		}
		job, err := s.store.Jobs().ByID(ctx, item.JobID)
		if err != nil {
			return err
		}
		var payload jobs.JobPayload
		if item.Phase == 0 || item.Status != "installing" || job.Type != jobs.WordPressInstallAction ||
			job.TenantID == nil || *job.TenantID != site.TenantID || job.Status != repository.JobDead ||
			json.Unmarshal([]byte(job.Payload), &payload) != nil || !payload.SealedSecrets {
			return repository.ErrJobChanged
		}
		if err := s.store.Jobs().ChangeJob(ctx, job, repository.JobPending, job.Payload); err != nil {
			return err
		}
		id = job.ID
		return s.audit(ctx, &user, "wordpress.install.resume", fmt.Sprintf("site:%d", site.ID), "queued", "{}")
	})
	switch {
	case errors.Is(err, sql.ErrNoRows):
		writeJSON(w, 404, map[string]string{"error": "installation not found"})
	case errors.Is(err, repository.ErrJobChanged):
		writeJSON(w, 409, map[string]string{"error": "this WordPress operation cannot be resumed"})
	case err != nil:
		writeJSON(w, 500, map[string]string{"error": "could not resume WordPress operation"})
	default:
		writeJSON(w, 202, map[string]any{"job_id": id, "job_status": repository.JobPending})
	}
}
