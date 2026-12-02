package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/emanuele/hostkit/backend/internal/agentclient"
	"github.com/emanuele/hostkit/backend/internal/jobs"
	"github.com/emanuele/hostkit/backend/internal/storage/repository"
)

type siteRuntimeInput struct {
	Runtime string `json:"runtime"`
	Version string `json:"runtime_version"`
}

func (r *siteRuntimeInput) validate() error {
	switch r.Runtime {
	case "", "static":
		r.Runtime = "static"
		if r.Version == "" {
			return nil
		}
	case "php":
		if r.Version == "" {
			r.Version = "8.4"
		}
		switch r.Version {
		case "8.2", "8.3", "8.4":
			return nil
		}
	case "node":
		if r.Version == "" {
			r.Version = "22"
		}
		if r.Version == "22" {
			return nil
		}
	}
	return fmt.Errorf("unsupported site runtime or version")
}

func validSiteName(name string) bool {
	return name != "" && len(name) <= 128 && name != "." && name != ".." &&
		!strings.ContainsAny(name, "/\\") && strings.IndexFunc(name, unicode.IsControl) < 0
}

func (s *Server) handleMeSiteSubpath(w http.ResponseWriter, r *http.Request) {
	if strings.HasSuffix(r.URL.Path, "/domains") {
		s.handleMeSiteDomains(w, r)
		return
	}
	parts := strings.Split(strings.TrimPrefix(r.URL.Path, "/api/me/sites/"), "/")
	if len(parts) == 2 && parts[1] == "files" {
		if r.Method != http.MethodPost {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		id, _ := strconv.ParseInt(parts[0], 10, 64)
		s.siteFiles(w, r, id)
		return
	}
	if len(parts) >= 2 && parts[1] == "env" {
		id, _ := strconv.ParseInt(parts[0], 10, 64)
		switch {
		case len(parts) == 2 && (r.Method == http.MethodGet || r.Method == http.MethodPost):
			s.siteEnvironment(w, r, id, "")
		case len(parts) == 3 && parts[2] != "" && (r.Method == http.MethodGet || r.Method == http.MethodPatch || r.Method == http.MethodDelete):
			s.siteEnvironment(w, r, id, parts[2])
		default:
			http.NotFound(w, r)
		}
		return
	}
	if len(parts) == 2 || isWordPressUpdatePath(r, parts) || wordpressStagingOperation(r, parts) != "" || r.Method == http.MethodDelete {
		s.handleSiteOperation(w, r, parts)
		return
	}
	if r.Method != http.MethodPatch {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	user := principalFromContext(r.Context()).User
	if user.TenantID == nil {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "tenant required"})
		return
	}
	id, err := strconv.ParseInt(strings.TrimPrefix(r.URL.Path, "/api/me/sites/"), 10, 64)
	if err != nil || id <= 0 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid site ID"})
		return
	}
	var input siteRuntimeInput
	if err := decodeJSON(r, s.cfg.MaxBodyBytes, &input); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	if input.Runtime == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "runtime is required"})
		return
	}
	if err := input.validate(); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	var job repository.Job
	err = s.store.WithDatabaseTransaction(r.Context(), *user.TenantID, func(ctx context.Context) error {
		sites, err := s.store.Sites().ListByTenantID(ctx, *user.TenantID)
		if err != nil {
			return err
		}
		for _, site := range sites {
			if site.ID != id {
				continue
			}
			if input.Runtime != "php" {
				if _, err := s.store.WordPress().BySite(ctx, site.TenantID, site.ID); err == nil {
					return withQuota(http.StatusConflict, "WordPress requires the PHP runtime", 0, 0)
				} else if !errors.Is(err, sql.ErrNoRows) {
					return err
				}
			}
			delta := repository.RuntimeServices(input.Runtime) - repository.RuntimeServices(site.Runtime)
			if delta > 0 {
				limits, err := s.loadPlanLimits(ctx, *user.TenantID)
				if err != nil {
					return err
				}
				if !limits.FitsSiteServices(repository.SiteServiceCount(sites) + delta) {
					return withQuota(http.StatusForbidden, "tenant runtime budget cannot accommodate the new runtime", int64(limits.SiteServiceCapacity()), int64(repository.SiteServiceCount(sites)))
				}
			}
			if err := s.store.Sites().UpdateRuntime(ctx, site.TenantID, id, input.Runtime, input.Version); err != nil {
				return err
			}
			if _, versioned := ctx.Value(v1PageKey).(v1Page); versioned {
				job, err = s.enqueueAgentActionJob(ctx, user, jobs.SiteApplyRuntime, &site.TenantID, map[string]any{"site_id": id})
				return err
			}
			return nil
		}
		return sql.ErrNoRows
	})
	if errors.Is(err, sql.ErrNoRows) {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "site not found"})
		return
	}
	if writeQuotaError(w, err, "update site runtime failed") {
		return
	}
	_ = s.audit(r.Context(), &user, "me.sites.runtime", fmt.Sprintf("site:%d", id), "success", "{}")
	if job.ID != 0 {
		writeJSON(w, http.StatusAccepted, map[string]any{"job_id": job.ID})
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleMeDeploySites(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	user := principalFromContext(r.Context()).User
	if user.TenantID == nil {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "tenant required"})
		return
	}
	sites, err := s.store.Sites().ListByTenantID(r.Context(), *user.TenantID)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "load sites failed"})
		return
	}
	if len(sites) == 0 {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "create a site first"})
		return
	}
	if writeQuotaError(w, s.checkSiteRuntimeBudget(r.Context(), *user.TenantID, sites), "load runtime budget failed") {
		return
	}
	s.queueSites(w, r, user, *user.TenantID, "deploy_tenant_stack")
}

func (s *Server) handleAdminDomainVerification(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	var input struct {
		ID       int64 `json:"domain_id"`
		Verified *bool `json:"verified"`
	}
	if err := decodeJSON(r, s.cfg.MaxBodyBytes, &input); err != nil || input.ID <= 0 || input.Verified == nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "domain_id and verified are required"})
		return
	}
	ctx := r.Context()
	domain, err := s.store.Domains().ByID(ctx, input.ID)
	if errors.Is(err, sql.ErrNoRows) {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "domain not found"})
		return
	}
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "load domain failed"})
		return
	}
	site, err := s.store.Sites().ByID(ctx, domain.SiteID)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "load site failed"})
		return
	}
	err = s.store.Domains().SetVerified(ctx, domain.ID, *input.Verified)
	if errors.Is(err, sql.ErrNoRows) {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "domain not found"})
		return
	}
	if errors.Is(err, repository.ErrDomainClaimConflict) {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "hostname already has a verified owner"})
		return
	}
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "save verification failed"})
		return
	}
	user := principalFromContext(ctx).User
	setAuditTenant(ctx, &site.TenantID)
	_ = s.audit(ctx, &user, "admin.domains.verification", fmt.Sprintf("domain:%d", domain.ID), "success", fmt.Sprintf(`{"verified":%t}`, *input.Verified))
	s.queueSiteRouting(w, r, user, site)
}

func (s *Server) queueSites(w http.ResponseWriter, r *http.Request, user repository.User, tenantID int64, action string) {
	job, err := s.enqueueAgentActionJob(r.Context(), user, action, &tenantID, map[string]any{})
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "enqueue deployment failed"})
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]any{"job_id": job.ID, "job_status": job.Status})
}

func (s *Server) updateDomainSettings(w http.ResponseWriter, r *http.Request, user repository.User, site repository.Site, domain repository.Domain) {
	var settings repository.DomainRouting
	if err := decodeJSON(r, s.cfg.MaxBodyBytes, &settings); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	if err := settings.Validate(); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	if settings.Canonical != "" {
		target := "www." + domain.Hostname
		if settings.Canonical == "apex" {
			target = strings.TrimPrefix(domain.Hostname, "www.")
		}
		domains, err := s.store.Domains().ListBySiteID(r.Context(), site.ID)
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "load canonical hostname failed"})
			return
		}
		found := false
		for _, candidate := range domains {
			if candidate.ID != domain.ID && candidate.Hostname == target && candidate.Active && candidate.Verified && candidate.Settings.Canonical == "" {
				found = true
				break
			}
		}
		if !found || !domain.Verified || (settings.Canonical == "www" && strings.HasPrefix(domain.Hostname, "www.")) {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "canonical destination must be another verified hostname on this site with canonical redirect disabled"})
			return
		}
	}
	raw, err := json.Marshal(settings)
	if err != nil || s.store.Domains().SetRouting(r.Context(), domain.ID, string(raw)) != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "save domain routing failed"})
		return
	}
	if domain.Verified {
		s.queueSiteRouting(w, r, user, site)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) queueSiteRouting(w http.ResponseWriter, r *http.Request, user repository.User, site repository.Site) {
	id, status, err := s.enqueueDomainRoutingRefresh(r.Context(), user, site.TenantID, site.ID)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "enqueue routing update failed"})
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]any{"job_id": id, "job_status": status})
}

func isWordPressUpdatePath(r *http.Request, parts []string) bool {
	return r.Method == http.MethodPost && len(parts) == 3 && parts[1] == "wordpress" && parts[2] == "update"
}

func (s *Server) handleSiteOperation(w http.ResponseWriter, r *http.Request, parts []string) {
	if len(parts) > 2 && !isWordPressUpdatePath(r, parts) && wordpressStagingOperation(r, parts) == "" {
		http.NotFound(w, r)
		return
	}
	id, err := strconv.ParseInt(parts[0], 10, 64)
	if err != nil || id <= 0 {
		http.NotFound(w, r)
		return
	}
	ctx := r.Context()
	user := principalFromContext(ctx).User
	site, err := s.store.Sites().ByID(ctx, id)
	if err != nil || user.TenantID == nil || site.TenantID != *user.TenantID {
		http.NotFound(w, r)
		return
	}

	if operation := wordpressStagingOperation(r, parts); operation != "" {
		s.siteWordPressStaging(w, r, site, operation)
		return
	}
	if isWordPressUpdatePath(r, parts) {
		s.queueWordPressUpdate(w, r, site)
		return
	}

	if len(parts) == 2 {
		switch {
		case parts[1] == "wordpress" && (r.Method == http.MethodGet || r.Method == http.MethodPost):
			s.siteWordPress(w, r, site, false)
			return
		case parts[1] == "wordpress-versions" && r.Method == http.MethodGet:
			s.siteWordPressVersions(w, r, site)
			return
		case parts[1] == "wordpress-resume" && r.Method == http.MethodPost:
			s.resumeWordPress(w, r, site)
			return
		case parts[1] == "wordpress-password" && r.Method == http.MethodPost:
			s.siteWordPress(w, r, site, true)
			return
		}
	}
	if len(parts) == 2 && parts[1] == "status" && r.Method == http.MethodGet {
		s.handleSiteStatus(w, r, site)
		return
	}
	if len(parts) == 2 && parts[1] == "logs" && r.Method == http.MethodGet {
		s.siteLogs(w, r, site)
		return
	}
	if len(parts) == 2 && parts[1] == "php" && (r.Method == http.MethodGet || r.Method == http.MethodPatch) {
		s.sitePHP(w, r, site)
		return
	}
	var action string
	if len(parts) == 1 && r.Method == http.MethodDelete {
		action = "site_delete"
	}
	if len(parts) == 2 && r.Method == http.MethodPost {
		switch parts[1] {
		case "deploy", "start", "stop", "restart":
			action = "site_" + parts[1]
		}
	}
	if action == "" {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	if action == "site_delete" {
		if _, err := s.store.WordPress().Staging(ctx, site.TenantID, site.ID); !errors.Is(err, sql.ErrNoRows) {
			writeJSON(w, 409, map[string]string{"error": "Remove the staging link from the live WordPress tab first"})
			return
		}
	}
	if action == "site_restart" && site.DeploymentStatus != "active" {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "restart requires an active site"})
		return
	}
	if action == "site_deploy" || action == "site_start" {
		sites, err := s.store.Sites().ListByTenantID(ctx, site.TenantID)
		if err == nil {
			err = s.checkSiteRuntimeBudget(ctx, site.TenantID, sites)
		}
		if writeQuotaError(w, err, "load runtime budget failed") {
			return
		}
	}
	job, err := s.enqueueAgentActionJob(ctx, user, action, &site.TenantID, map[string]any{"site_id": site.ID})
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "queue site operation failed"})
		return
	}
	_ = s.audit(ctx, &user, "me.sites."+action, fmt.Sprintf("site:%d", site.ID), "success", fmt.Sprintf(`{"job_id":%d}`, job.ID))
	writeJSON(w, http.StatusAccepted, map[string]any{"job_id": job.ID, "job_status": job.Status})
}

func (s *Server) handleSiteStatus(w http.ResponseWriter, r *http.Request, site repository.Site) {
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	tenant, err := s.store.Tenants().ByID(ctx, site.TenantID)
	if err != nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "tenant unavailable"})
		return
	}
	client, err := agentclient.ForTenant(ctx, s.store, s.cfg.AgentClient, tenant)
	if err != nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "tenant agent unavailable"})
		return
	}
	input, _ := json.Marshal(map[string]any{"tenant_linux_user": tenant.SystemID, "site_id": site.ID})
	response, err := client.Execute(ctx, agentclient.ExecuteRequest{Action: "site_status", Tenant: tenant.SystemID, Payload: input})
	var containers []struct {
		Service  string
		State    string
		Health   string
		ExitCode int
	}
	if err != nil || response.Status != "ok" || json.Unmarshal([]byte(response.Output), &containers) != nil || containers == nil {
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": "container status unavailable"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"deployment_status": site.DeploymentStatus, "containers": containers})
}

func (s *Server) handleMeSiteJob(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	id, err := strconv.ParseInt(strings.TrimPrefix(r.URL.Path, "/api/me/jobs/"), 10, 64)
	if err != nil || id <= 0 {
		http.NotFound(w, r)
		return
	}
	user := principalFromContext(r.Context()).User
	job, err := s.store.Jobs().ByID(r.Context(), id)
	if err != nil || job.TenantID == nil || user.TenantID == nil || *job.TenantID != *user.TenantID {
		http.NotFound(w, r)
		return
	}
	// A job payload can contain secrets. Expose only the state needed by the panel.
	result := map[string]any{"status": job.Status}
	if job.Status == repository.JobFailed || job.Status == repository.JobDead {
		result["error"] = "Operation failed. Contact your hosting administrator."
	}
	writeJSON(w, http.StatusOK, result)
}

func (s *Server) checkSiteRuntimeBudget(ctx context.Context, tenantID int64, sites []repository.Site) error {
	limits, err := s.loadPlanLimits(ctx, tenantID)
	if err != nil {
		return err
	}
	if !limits.FitsSiteServices(repository.SiteServiceCount(sites)) {
		return withQuota(http.StatusForbidden, "configured sites exceed the tenant runtime budget", int64(limits.SiteServiceCapacity()), int64(repository.SiteServiceCount(sites)))
	}
	return nil
}

func wordpressStagingOperation(r *http.Request, parts []string) string {
	if len(parts) < 3 || parts[1] != "wordpress" || parts[2] != "staging" {
		return ""
	}
	if len(parts) == 3 {
		switch r.Method {
		case http.MethodGet:
			return "status"
		case http.MethodPost:
			return "create"
		}
	}
	if len(parts) == 4 && r.Method == http.MethodPost {
		switch parts[3] {
		case "push", "delete", "resume", "password":
			return parts[3]
		}
	}
	return ""
}
