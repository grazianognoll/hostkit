package api

import (
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"unicode"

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
	if r.Method != http.MethodPatch {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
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
	err = s.store.Sites().UpdateRuntime(r.Context(), *user.TenantID, id, input.Runtime, input.Version)
	if errors.Is(err, sql.ErrNoRows) {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "site not found"})
		return
	}
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "update site runtime failed"})
		return
	}
	_ = s.audit(r.Context(), &user, "me.sites.runtime", fmt.Sprintf("site:%d", id), "success", "{}")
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
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "save verification failed"})
		return
	}
	user := principalFromContext(ctx).User
	_ = s.audit(ctx, &user, "admin.domains.verification", fmt.Sprintf("domain:%d", domain.ID), "success", fmt.Sprintf(`{"verified":%t}`, *input.Verified))
	s.queueSites(w, r, user, site.TenantID, "update_domain_routing")
}

func (s *Server) queueSites(w http.ResponseWriter, r *http.Request, user repository.User, tenantID int64, action string) {
	job, err := s.enqueueAgentActionJob(r.Context(), user, action, &tenantID, map[string]any{})
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "enqueue deployment failed"})
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]any{"job_id": job.ID, "job_status": job.Status})
}
