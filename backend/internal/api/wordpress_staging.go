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
	"os"
	"strings"

	"github.com/emanuele/hostkit/backend/internal/jobs"
	"github.com/emanuele/hostkit/backend/internal/storage/repository"
	"golang.org/x/crypto/bcrypt"
)

type wordpressStagingRequest struct {
	Confirm   bool   `json:"confirm"`
	Name      string `json:"name"`
	Hostname  string `json:"hostname"`
	Scope     string `json:"scope"`
	BasicAuth bool   `json:"basic_auth"`
}

func (s *Server) siteWordPressStaging(w http.ResponseWriter, r *http.Request, site repository.Site, operation string) {
	w.Header().Set("Cache-Control", "no-store")
	ctx := r.Context()
	if r.Method == http.MethodGet {
		link, err := s.store.WordPress().Staging(ctx, site.TenantID, site.ID)
		if errors.Is(err, sql.ErrNoRows) {
			writeJSON(w, 200, map[string]any{"ready": false})
			return
		}
		if err != nil {
			w.WriteHeader(500)
			return
		}
		job, err := s.store.Jobs().ByID(ctx, link.JobID)
		item, itemErr := s.store.WordPress().BySite(ctx, site.TenantID, link.SiteID)
		if err != nil || itemErr != nil || job.TenantID == nil || *job.TenantID != site.TenantID {
			w.WriteHeader(500)
			return
		}
		if job.Status == repository.JobSucceeded {
			job.Error = nil
		}
		writeJSON(w, 200, struct {
			repository.WordPressStaging
			BasicAuth bool                 `json:"basic_auth"`
			Hostname  string               `json:"hostname"`
			JobStatus repository.JobStatus `json:"job_status"`
			Reason    *string              `json:"reason,omitempty"`
		}{link, link.AuthHash != "", item.Hostname, job.Status, job.Error})
		return
	}
	var req wordpressStagingRequest
	if err := decodeJSON(r, s.cfg.MaxBodyBytes, &req); err != nil || !req.Confirm {
		writeJSON(w, 400, map[string]string{"error": "WordPress staging requires confirm: true"})
		return
	}
	user := principalFromContext(ctx).User
	var response any
	status := http.StatusAccepted
	err := s.store.WithDatabaseTransaction(ctx, site.TenantID, func(ctx context.Context) error {
		if err := s.requireTenantMutation(ctx, site.TenantID); err != nil {
			return err
		}
		current, err := s.store.Sites().ByID(ctx, site.ID)
		if err != nil || current.TenantID != site.TenantID {
			return sql.ErrNoRows
		}
		link, err := s.store.WordPress().Staging(ctx, site.TenantID, site.ID)
		if operation == "create" {
			if err == nil {
				return databaseRequestError{"This site already belongs to a staging pair", 409}
			}
			if !errors.Is(err, sql.ErrNoRows) {
				return err
			}
			response, err = s.createWordPressStaging(ctx, user, current, req)
			return err
		}
		if err != nil {
			return err
		}
		if link.LiveID != current.ID {
			return sql.ErrNoRows
		}
		if operation == "password" {
			if isV1DryRun(ctx) {
				return databaseRequestError{"Password claim does not support dry-run", 400}
			}
			box, err := s.store.WordPress().ConsumeStagingResult(ctx, site.TenantID, site.ID)
			if err != nil {
				return err
			}
			value, err := s.cfg.JobSecrets.Open(box, jobs.StagingResultAAD(link))
			status, response = 200, map[string]string{"username": "staging", "password": string(value)}
			return err
		}
		previous, err := s.store.Jobs().ByID(ctx, link.JobID)
		if err != nil || previous.TenantID == nil || *previous.TenantID != site.TenantID {
			return repository.ErrJobChanged
		}
		switch previous.Status {
		case repository.JobSucceeded, repository.JobFailed, repository.JobDead, repository.JobCanceled:
		default:
			return databaseRequestError{"A staging operation is still in progress", 409}
		}
		if operation == "resume" {
			if previous.Status != repository.JobDead || previous.Type != jobs.WordPressStagingAction {
				return repository.ErrJobChanged
			}
			if !isV1DryRun(ctx) {
				if err := s.store.Jobs().ChangeJob(ctx, previous, repository.JobPending, previous.Payload); err != nil {
					return err
				}
				if err := s.audit(ctx, &user, "wordpress.staging.resume", fmt.Sprintf("site:%d", link.LiveID), "queued", fmt.Sprintf(`{"job_id":%d}`, previous.ID)); err != nil {
					return err
				}
			}
			response = map[string]any{"job_id": previous.ID, "job_status": repository.JobPending}
			return nil
		}
		if jobs.StagingPushUnfinished(link) {
			return databaseRequestError{"Resume the incomplete live rollback first", 409}
		}
		if operation == "push" {
			if req.Name != current.Name || (req.Scope != "files" && req.Scope != "database" && req.Scope != "both") {
				return databaseRequestError{"Enter the live site name and choose files, database or both", 400}
			}
			if !link.Ready || link.Operation == "delete" || (link.Operation == "create" && previous.Status != repository.JobSucceeded) {
				return databaseRequestError{"The staging clone is unavailable", 409}
			}
			for _, id := range []int64{link.LiveID, link.SiteID} {
				item, err := s.store.WordPress().BySite(ctx, site.TenantID, id)
				if err != nil {
					return err
				}
				if stagingWordPressBusy(item) {
					return databaseRequestError{"A managed update or rollback is in progress", 409}
				}
			}
		} else if operation == "delete" {
			item, err := s.store.WordPress().BySite(ctx, site.TenantID, link.SiteID)
			if err != nil {
				return err
			}
			if stagingWordPressBusy(item) {
				return databaseRequestError{"A staging update or rollback is in progress", 409}
			}
		}
		response, err = s.queueStaging(ctx, user, link, operation, jobs.WordPressStagingInput{SiteID: site.ID, Scope: req.Scope})
		return err
	})
	var requestError databaseRequestError
	switch {
	case errors.As(err, &requestError):
		writeJSON(w, requestError.status, map[string]string{"error": requestError.message})
	case errors.Is(err, sql.ErrNoRows):
		writeJSON(w, 404, map[string]string{"error": "Staging clone or password is unavailable"})
	case errors.Is(err, repository.ErrDatabaseLimit):
		writeJSON(w, 403, map[string]string{"error": "Database limit reached"})
	case errors.Is(err, repository.ErrDomainClaimConflict), errors.Is(err, repository.ErrJobChanged), errors.Is(err, repository.ErrTenantDeletionConflict):
		writeJSON(w, 409, map[string]string{"error": "Staging state changed or hostname is already claimed"})
	case err != nil:
		writeJSON(w, 500, map[string]string{"error": "Could not process WordPress staging request"})
	default:
		writeJSON(w, status, response)
	}
}

func stagingWordPressBusy(item repository.WordPressInstall) bool {
	return item.UpdateStatus == "queued" || item.UpdateStatus == "running" || item.UpdateStatus == "rollback_failed"
}

func (s *Server) createWordPressStaging(ctx context.Context, user repository.User, site repository.Site, req wordpressStagingRequest) (any, error) {
	host, err := normalizeHostname(req.Hostname)
	if err != nil || len(host)+len(domainChallengePrefix) > 253 || host == os.Getenv("HOSTKIT_WEBMAIL_HOST") {
		return nil, databaseRequestError{"Invalid staging hostname", 400}
	}
	live, err := s.store.WordPress().BySite(ctx, site.TenantID, site.ID)
	if errors.Is(err, sql.ErrNoRows) || err == nil && (live.Status != "installed" || stagingWordPressBusy(live) || site.DeploymentStatus != "active") {
		return nil, databaseRequestError{"Staging requires an active managed WordPress site", 409}
	}
	if err != nil {
		return nil, err
	}
	if _, err := jobs.WordPressHostname(ctx, s.store, site, live.Hostname); err != nil {
		return nil, databaseRequestError{"Live WordPress requires its verified hostname", 409}
	}
	tenant, err := s.store.Tenants().ByID(ctx, site.TenantID)
	if err != nil {
		return nil, err
	}
	if tenant.Status != "active" || !s.tenantHasFeature(ctx, tenant.ID, "mysql") {
		return nil, databaseRequestError{"Staging requires an active tenant with database management", 403}
	}
	domains, err := repository.ActiveTenantDomains(ctx, s.store, tenant.ID)
	if err != nil {
		return nil, err
	}
	sites, err := s.store.Sites().ListByTenantID(ctx, tenant.ID)
	if err != nil {
		return nil, err
	}
	var proof repository.Domain
	for _, ownedSite := range sites {
		link, err := s.store.WordPress().Staging(ctx, tenant.ID, ownedSite.ID)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return nil, err
		}
		if link.SiteID == ownedSite.ID {
			continue
		}
		owned, err := s.store.Domains().ListBySiteID(ctx, ownedSite.ID)
		if err != nil {
			return nil, err
		}
		for _, domain := range owned {
			if domain.Active && domain.Verified && domain.VerificationStatus == "verified" && strings.HasSuffix(host, "."+domain.Hostname) && len(domain.Hostname) > len(proof.Hostname) {
				proof = domain
			}
		}
	}
	if proof.ID == 0 {
		return nil, databaseRequestError{"Staging hostname must be under an active verified tenant domain", 409}
	}
	limits, err := s.loadPlanLimits(ctx, tenant.ID)
	if err != nil {
		return nil, err
	}
	if len(sites) >= min(256, limits.Get("max_sites")) || len(domains) >= limits.Get("max_domains") ||
		!limits.FitsSiteServices(repository.SiteServiceCount(sites)+repository.RuntimeServices("php")) {
		return nil, databaseRequestError{"The plan cannot accommodate another PHP site or domain", 403}
	}
	if isV1DryRun(ctx) {
		return map[string]string{"hostname": host}, nil
	}
	var suffix [5]byte
	rand.Read(suffix[:])
	name := "wp" + hex.EncodeToString(suffix[:])
	stage, err := s.store.Sites().Create(ctx, repository.Site{TenantID: tenant.ID, Name: "Staging " + hex.EncodeToString(suffix[:]), Runtime: "php", RuntimeVersion: site.RuntimeVersion})
	if err != nil {
		return nil, err
	}
	settings, err := jobs.WordPressSitePHPSettings(ctx, s.store, stage)
	if err != nil {
		return nil, databaseRequestError{"The plan cannot accommodate WordPress PHP settings", 409}
	}
	if err := s.store.Sites().SetPHPSettings(ctx, tenant.ID, stage.ID, settings); err != nil {
		return nil, err
	}
	domain, err := s.store.Domains().Create(ctx, repository.Domain{SiteID: stage.ID, Hostname: host, Active: true, VerificationToken: newDomainToken(), DNSStatus: "unchecked"})
	if err != nil {
		return nil, err
	}
	if err := s.store.Domains().SetVerified(ctx, domain.ID, true); err != nil {
		return nil, err
	}
	db, _, _, err := s.createDatabaseResource(ctx, tenant, "database", databaseRequest{Name: name, Engine: "mysql"}, limits)
	if err != nil {
		return nil, err
	}
	dbUser, _, _, err := s.createDatabaseResource(ctx, tenant, "user", databaseRequest{Name: name, Engine: "mysql"}, limits)
	if err != nil {
		return nil, err
	}
	grant, err := s.store.ManagedDatabaseGrants().Create(ctx, repository.ManagedDatabaseGrant{DatabaseID: db, UserID: dbUser, Privilege: "ALL", Status: "provisioning"})
	if err != nil {
		return nil, err
	}
	link := repository.WordPressStaging{TenantID: tenant.ID, LiveID: site.ID, SiteID: stage.ID, DomainID: domain.ID, ProofID: proof.ID}
	input := jobs.WordPressStagingInput{SiteID: site.ID, DBPassword: rand.Text() + "a!"}
	if req.BasicAuth {
		input.BasicPassword = rand.Text()
		hash, err := bcrypt.GenerateFromPassword([]byte(input.BasicPassword), bcrypt.DefaultCost)
		if err != nil {
			return nil, err
		}
		link.AuthHash = string(hash)
	}
	job, err := s.newStagingJob(ctx, user, link, "create", input)
	if err != nil {
		return nil, err
	}
	for kind, id := range map[string]int64{"database": db, "user": dbUser, "grant": grant.ID} {
		if err := s.store.SetDatabaseOperation(ctx, kind, tenant.ID, id, repository.DatabaseOperation{Status: "provisioning", LastJobID: job.ID}); err != nil {
			return nil, err
		}
	}
	if err := s.store.WordPress().Create(ctx, repository.WordPressInstall{SiteID: stage.ID, TenantID: tenant.ID, JobID: job.ID,
		DatabaseID: db, DatabaseUserID: dbUser, GrantID: grant.ID, Version: live.Version, AdminUser: live.AdminUser, Hostname: host}); err != nil {
		return nil, err
	}
	link.JobID = job.ID
	if err := s.store.WordPress().CreateStaging(ctx, link); err != nil {
		return nil, err
	}
	return map[string]any{"job_id": job.ID, "job_status": job.Status, "staging_site_id": stage.ID}, nil
}

func (s *Server) newStagingJob(ctx context.Context, user repository.User, link repository.WordPressStaging, operation string, input jobs.WordPressStagingInput) (repository.Job, error) {
	input.Operation = operation
	raw, err := json.Marshal(input)
	if err != nil {
		return repository.Job{}, err
	}
	job, err := s.enqueueAgentJob(ctx, user, &link.TenantID, jobs.JobPayload{Action: jobs.WordPressStagingAction, Input: raw})
	if err != nil {
		return job, err
	}
	return job, s.audit(ctx, &user, "wordpress.staging."+operation, fmt.Sprintf("site:%d", link.LiveID), "queued", fmt.Sprintf(`{"job_id":%d}`, job.ID))
}

func (s *Server) queueStaging(ctx context.Context, user repository.User, link repository.WordPressStaging, operation string, input jobs.WordPressStagingInput) (any, error) {
	if isV1DryRun(ctx) {
		return map[string]string{"operation": operation}, nil
	}
	job, err := s.newStagingJob(ctx, user, link, operation, input)
	if err != nil {
		return nil, err
	}
	if err := s.store.WordPress().QueueStaging(ctx, link, job.ID, operation); err != nil {
		return nil, err
	}
	return map[string]any{"job_id": job.ID, "job_status": job.Status}, nil
}
