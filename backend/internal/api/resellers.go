package api

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/emanuele/hostkit/backend/internal/billing"

	"github.com/emanuele/hostkit/backend/internal/auth"
	"github.com/emanuele/hostkit/backend/internal/placement"
	"github.com/emanuele/hostkit/backend/internal/storage/repository"
)

var resellerSlug = regexp.MustCompile(`^[a-z0-9]+(?:-[a-z0-9]+)*$`)
var resellerIDPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{1,62}$`)

func (s *Server) registerResellers(mux *routeMux) {
	admin := func(handler http.HandlerFunc) http.Handler {
		return s.withAuth(s.withCSRF(s.requireRoles(handler, repository.RoleAdmin)))
	}
	reseller := func(handler http.HandlerFunc) http.Handler {
		return s.withAuth(s.withCSRF(s.requireRoles(s.requireActiveReseller(handler), repository.RoleReseller)))
	}
	mux.Handle("/api/admin/resellers", admin(s.handleAdminResellers), sessionOnly)
	mux.Handle("/api/admin/resellers/", admin(s.handleAdminResellerByID), sessionOnly)
	mux.Handle("/api/reseller/overview", reseller(s.handleResellerOverview), sessionOnly)
	mux.Handle("/api/reseller/customers", reseller(s.handleResellerCustomers), sessionOnly)
	mux.Handle("/api/reseller/customers/", reseller(s.handleResellerCustomerByID), sessionOnly)
	mux.Handle("/api/reseller/plans", reseller(s.handleResellerPlans), sessionOnly)
	mux.Handle("/api/reseller/plans/", reseller(s.handleResellerPlanByID), sessionOnly)
	mux.Handle("/api/reseller/audit", reseller(s.handleResellerAudit), sessionOnly)
	s.registerResellerPhase2(mux)
	s.registerStripeConnect(mux)
}

func (s *Server) requireActiveReseller(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		p := principalFromContext(r.Context())
		if p.ResellerID == "" || p.ResellerStatus != "active" {
			writeJSON(w, http.StatusForbidden, map[string]string{"error": "reseller unavailable"})
			return
		}
		next(w, r)
	}
}

func (s *Server) handleAdminResellers(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		items, err := s.store.Resellers().List(r.Context())
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "list resellers failed"})
			return
		}
		out := make([]repository.ResellerSummary, 0, len(items))
		for _, item := range items {
			usage, err := s.store.Resellers().Usage(r.Context(), item.ID)
			if err != nil {
				writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "load reseller usage failed"})
				return
			}
			out = append(out, repository.ResellerSummary{Reseller: item, Usage: usage, CustomerCount: usage.CustomerCount})
		}
		writeJSON(w, http.StatusOK, map[string]any{"resellers": out})
	case http.MethodPost:
		p := principalFromContext(r.Context())
		var req struct {
			DisplayName      string   `json:"display_name"`
			Slug             string   `json:"slug"`
			MaxTenants       int64    `json:"max_tenants"`
			MaxSites         int64    `json:"max_sites"`
			MaxDiskMB        int64    `json:"max_disk_mb"`
			MaxDBMB          int64    `json:"max_db_mb"`
			MaxMailMB        int64    `json:"max_mail_mb"`
			MaxRAMMB         int64    `json:"max_ram_mb"`
			MaxCPUMillicores int64    `json:"max_cpu_millicores"`
			AllowedFeatures  []string `json:"allowed_features"`
		}
		if err := decodeJSON(r, s.cfg.MaxBodyBytes, &req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		req.DisplayName = strings.TrimSpace(req.DisplayName)
		req.Slug = strings.ToLower(strings.TrimSpace(req.Slug))
		if req.DisplayName == "" || !resellerSlug.MatchString(req.Slug) || req.Slug == repository.OperatorResellerID {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "provide a display name and a unique slug"})
			return
		}
		created, err := s.store.Resellers().Create(r.Context(), repository.Reseller{
			ID: req.Slug, Slug: req.Slug, DisplayName: req.DisplayName, Status: "active",
			MaxTenants: req.MaxTenants, MaxSites: req.MaxSites, MaxDiskMB: req.MaxDiskMB, MaxDBMB: req.MaxDBMB,
			MaxMailMB: req.MaxMailMB, MaxRAMMB: req.MaxRAMMB, MaxCPUMillicores: req.MaxCPUMillicores,
			AllowedFeatures: req.AllowedFeatures,
		})
		if err != nil {
			writeJSON(w, http.StatusConflict, map[string]string{"error": "create reseller failed"})
			return
		}
		_ = s.audit(r.Context(), &p.User, "admin.reseller.create", "reseller:"+created.ID, "success", fmt.Sprintf(`{"slug":%q}`, created.Slug))
		writeJSON(w, http.StatusCreated, created)
	default:
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
	}
}

func (s *Server) handleAdminResellerByID(w http.ResponseWriter, r *http.Request) {
	path := strings.TrimPrefix(r.URL.Path, "/api/admin/resellers/")
	parts := strings.Split(strings.Trim(path, "/"), "/")
	if len(parts) == 0 || parts[0] == "" || !resellerIDPattern.MatchString(parts[0]) {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "reseller not found"})
		return
	}
	id := parts[0]
	switch {
	case len(parts) == 1 && r.Method == http.MethodGet:
		s.writeAdminReseller(w, r, id)
	case len(parts) == 1 && r.Method == http.MethodPatch:
		s.patchAdminReseller(w, r, id)
	case len(parts) == 2 && parts[1] == "members" && r.Method == http.MethodPost:
		s.addAdminResellerMember(w, r, id)
	case len(parts) == 3 && parts[1] == "members" && r.Method == http.MethodDelete:
		s.removeAdminResellerMember(w, r, id, parts[2])
	case s.handleAdminResellerPhase2(w, r, id, parts):
	default:
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "not found"})
	}
}

func (s *Server) writeAdminReseller(w http.ResponseWriter, r *http.Request, id string) {
	item, err := s.store.Resellers().ByID(r.Context(), id)
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "reseller not found"})
		return
	}
	members, err := s.store.Resellers().Members(r.Context(), id)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "load members failed"})
		return
	}
	usage, err := s.store.Resellers().Usage(r.Context(), id)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "load usage failed"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"reseller": item, "members": members, "usage": usage, "customer_count": usage.CustomerCount})
}

func (s *Server) patchAdminReseller(w http.ResponseWriter, r *http.Request, id string) {
	p := principalFromContext(r.Context())
	item, err := s.store.Resellers().ByID(r.Context(), id)
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "reseller not found"})
		return
	}
	var req struct {
		DisplayName      *string  `json:"display_name"`
		Status           *string  `json:"status"`
		MaxTenants       *int64   `json:"max_tenants"`
		MaxSites         *int64   `json:"max_sites"`
		MaxDiskMB        *int64   `json:"max_disk_mb"`
		MaxDBMB          *int64   `json:"max_db_mb"`
		MaxMailMB        *int64   `json:"max_mail_mb"`
		MaxRAMMB         *int64   `json:"max_ram_mb"`
		MaxCPUMillicores *int64   `json:"max_cpu_millicores"`
		AllowedFeatures  []string `json:"allowed_features"`
	}
	if err := decodeJSON(r, s.cfg.MaxBodyBytes, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	if req.DisplayName != nil {
		item.DisplayName = strings.TrimSpace(*req.DisplayName)
	}
	if req.Status != nil {
		status := strings.TrimSpace(*req.Status)
		if status != "active" && status != "suspended" {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "status must be active or suspended"})
			return
		}
		item.Status = status
	}
	assign := func(dst *int64, src *int64) {
		if src != nil {
			*dst = *src
		}
	}
	assign(&item.MaxTenants, req.MaxTenants)
	assign(&item.MaxSites, req.MaxSites)
	assign(&item.MaxDiskMB, req.MaxDiskMB)
	assign(&item.MaxDBMB, req.MaxDBMB)
	assign(&item.MaxMailMB, req.MaxMailMB)
	assign(&item.MaxRAMMB, req.MaxRAMMB)
	assign(&item.MaxCPUMillicores, req.MaxCPUMillicores)
	if req.AllowedFeatures != nil {
		item.AllowedFeatures = req.AllowedFeatures
	}
	err = s.store.Resellers().WithLock(r.Context(), id, func(ctx context.Context) error {
		usage, err := s.store.Resellers().Usage(ctx, id)
		if err != nil {
			return err
		}
		if err := repository.AllocationFits(item, usage); err != nil {
			return err
		}
		item, err = s.store.Resellers().Update(ctx, item)
		return err
	})
	if errors.Is(err, repository.ErrAllocationBelowCommit) {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "allocation is below outstanding commitments"})
		return
	}
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "update reseller failed"})
		return
	}
	if item.Status == "suspended" {
		s.invalidateResellerSessions(r, id)
		s.revokeResellerAPIKeys(r, id)
	}
	_ = s.audit(r.Context(), &p.User, "admin.reseller.update", "reseller:"+id, "success", fmt.Sprintf(`{"status":%q}`, item.Status))
	writeJSON(w, http.StatusOK, item)
}

func (s *Server) addAdminResellerMember(w http.ResponseWriter, r *http.Request, id string) {
	p := principalFromContext(r.Context())
	if _, err := s.store.Resellers().ByID(r.Context(), id); err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "reseller not found"})
		return
	}
	var req struct {
		Username string `json:"username"`
		Password string `json:"password"`
		UserID   int64  `json:"user_id"`
		Role     string `json:"role"`
	}
	if err := decodeJSON(r, s.cfg.MaxBodyBytes, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	if req.Role == "" {
		req.Role = "admin"
	}
	if req.Role != "owner" && req.Role != "admin" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "role must be owner or admin"})
		return
	}
	var user repository.User
	var err error
	if req.UserID > 0 {
		user, err = s.store.Users().ByID(r.Context(), req.UserID)
		if err != nil || user.Role != repository.RoleReseller {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "reseller user not found"})
			return
		}
	} else {
		username := strings.TrimSpace(req.Username)
		if username == "" {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "username is required"})
			return
		}
		if err := strongPassword(req.Password); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		hash, err := auth.HashPassword(req.Password)
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "hash password failed"})
			return
		}
		user, err = s.store.Users().Create(r.Context(), repository.User{Role: repository.RoleReseller, Username: username, PasswordHash: hash, Status: "active"})
		if err != nil {
			writeJSON(w, http.StatusConflict, map[string]string{"error": "create reseller user failed"})
			return
		}
	}
	member, err := s.store.Resellers().AddMember(r.Context(), repository.ResellerMembership{UserID: user.ID, ResellerID: id, Role: req.Role})
	if err != nil {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "attach reseller member failed"})
		return
	}
	member.Username = user.Username
	_ = s.audit(r.Context(), &p.User, "admin.reseller.member.add", fmt.Sprintf("reseller:%s/user:%d", id, user.ID), "success", "{}")
	writeJSON(w, http.StatusCreated, member)
}

func (s *Server) removeAdminResellerMember(w http.ResponseWriter, r *http.Request, id, rawUser string) {
	p := principalFromContext(r.Context())
	userID, err := strconv.ParseInt(rawUser, 10, 64)
	if err != nil || userID < 1 {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "member not found"})
		return
	}
	if err := s.store.Resellers().RemoveMember(r.Context(), id, userID); err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "member not found"})
		return
	}
	_ = s.store.Sessions().DeleteByUserID(r.Context(), userID)
	_ = s.audit(r.Context(), &p.User, "admin.reseller.member.remove", fmt.Sprintf("reseller:%s/user:%d", id, userID), "success", "{}")
	writeJSON(w, http.StatusOK, map[string]string{"status": "removed"})
}

func (s *Server) invalidateResellerSessions(r *http.Request, resellerID string) {
	ids, err := s.store.Resellers().MemberUserIDs(r.Context(), resellerID)
	if err != nil {
		return
	}
	for _, id := range ids {
		_ = s.store.Sessions().DeleteByUserID(r.Context(), id)
	}
}

func (s *Server) revokeResellerAPIKeys(r *http.Request, resellerID string) {
	_, _ = s.store.APIKeys().Revoke(r.Context(), repository.APIKeyOwner{ResellerID: &resellerID}, 0, 0)
}

func (s *Server) handleResellerOverview(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	p := principalFromContext(r.Context())
	item, err := s.store.Resellers().ByID(r.Context(), p.ResellerID)
	if err != nil {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "reseller unavailable"})
		return
	}
	usage, err := s.store.Resellers().Usage(r.Context(), p.ResellerID)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "load usage failed"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"reseller": item, "usage": usage, "customer_count": usage.CustomerCount})
}

func (s *Server) handleResellerCustomers(w http.ResponseWriter, r *http.Request) {
	p := principalFromContext(r.Context())
	switch r.Method {
	case http.MethodGet:
		tenants, err := s.store.Resellers().ListTenants(r.Context(), p.ResellerID)
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "list customers failed"})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"customers": tenants})
	case http.MethodPost:
		s.createResellerCustomer(w, r, p)
	default:
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
	}
}

func (s *Server) createResellerCustomer(w http.ResponseWriter, r *http.Request, p Principal) {
	var req struct {
		ClientName string `json:"client_name"`
		Password   string `json:"password"`
		PlanID     int64  `json:"plan_id"`
	}
	if err := decodeJSON(r, s.cfg.MaxBodyBytes, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	clientName := strings.TrimSpace(req.ClientName)
	if clientName == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "client_name is required"})
		return
	}
	if err := strongPassword(req.Password); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	plan, err := s.resellerPlanForCreate(r, p.ResellerID, req.PlanID)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	hash, err := auth.HashPassword(req.Password)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "hash password failed"})
		return
	}
	var tenant repository.Tenant
	var user repository.User
	var job repository.Job
	err = s.store.Resellers().WithLock(r.Context(), p.ResellerID, func(ctx context.Context) error {
		var createErr error
		tenant, createErr = s.store.Tenants().Create(ctx, repository.Tenant{ClientName: clientName, Status: "provisioning", ResellerID: p.ResellerID})
		if createErr != nil {
			return createErr
		}
		if _, createErr = placement.PlaceTenant(ctx, s.store, tenant.ID, nil); createErr != nil {
			return createErr
		}
		user, createErr = s.store.Users().Create(ctx, repository.User{TenantID: &tenant.ID, Role: repository.RoleClient, Username: clientName, PasswordHash: hash, Status: "active"})
		if createErr != nil {
			return createErr
		}
		if createErr = s.store.Plans().Assign(ctx, tenant.ID, plan.ID); createErr != nil {
			return createErr
		}
		if _, createErr = s.store.Resellers().Reserve(ctx, p.ResellerID, tenant.ID, plan); createErr != nil {
			return createErr
		}
		job, createErr = s.enqueueAgentActionJob(ctx, p.User, "create_linux_user", &tenant.ID, map[string]any{"tenant_linux_user": tenant.SystemID})
		return createErr
	})
	if errors.Is(err, repository.ErrAllocationExceeded) {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "reseller allocation exceeded"})
		return
	}
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "create customer failed"})
		return
	}
	_ = s.audit(r.Context(), &p.User, "reseller.customer.create", fmt.Sprintf("tenant:%d", tenant.ID), "success", fmt.Sprintf(`{"reseller_id":%q,"plan_id":%d,"job_id":%d}`, p.ResellerID, plan.ID, job.ID))
	writeJSON(w, http.StatusAccepted, map[string]any{"customer": tenant, "user": map[string]any{"id": user.ID, "username": user.Username}, "job_id": job.ID})
}

func (s *Server) resellerPlanForCreate(r *http.Request, resellerID string, planID int64) (repository.Plan, error) {
	if planID > 0 {
		return s.store.Resellers().PlanByID(r.Context(), resellerID, planID)
	}
	plans, err := s.store.Resellers().ListPlans(r.Context(), resellerID)
	if err != nil {
		return repository.Plan{}, err
	}
	for _, plan := range plans {
		if plan.Active {
			return plan, nil
		}
	}
	return repository.Plan{}, errors.New("create a reseller plan before adding customers")
}

func (s *Server) handleResellerCustomerByID(w http.ResponseWriter, r *http.Request) {
	p := principalFromContext(r.Context())
	path := strings.TrimPrefix(r.URL.Path, "/api/reseller/customers/")
	parts := strings.Split(strings.Trim(path, "/"), "/")
	tenantID, err := strconv.ParseInt(parts[0], 10, 64)
	if err != nil || tenantID < 1 {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "customer not found"})
		return
	}
	tenant, err := s.store.Resellers().TenantByID(r.Context(), p.ResellerID, tenantID)
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "customer not found"})
		return
	}
	if len(parts) == 1 && r.Method == http.MethodGet {
		writeJSON(w, http.StatusOK, tenant)
		return
	}
	if len(parts) != 2 || r.Method != http.MethodPost {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "customer not found"})
		return
	}
	switch parts[1] {
	case "suspend":
		s.resellerCustomerStatus(w, r, p, tenant, "suspended")
	case "unsuspend":
		s.resellerCustomerStatus(w, r, p, tenant, "active")
	case "close":
		s.closeResellerCustomer(w, r, p, tenant)
	default:
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "customer not found"})
	}
}

func (s *Server) resellerCustomerStatus(w http.ResponseWriter, r *http.Request, p Principal, tenant repository.Tenant, status string) {
	if repository.TenantDeleting(tenant.Status) {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "customer deletion is in progress or complete"})
		return
	}
	job, err := s.enqueueAgentActionJob(r.Context(), p.User, "set_tenant_suspension", &tenant.ID, map[string]any{"status": status})
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "enqueue tenant status failed"})
		return
	}
	_ = s.audit(r.Context(), &p.User, "reseller.customer.status", fmt.Sprintf("tenant:%d", tenant.ID), "queued", fmt.Sprintf(`{"reseller_id":%q,"status":%q,"job_id":%d}`, p.ResellerID, status, job.ID))
	writeJSON(w, http.StatusAccepted, map[string]any{"customer": tenant, "job_id": job.ID})
}

func (s *Server) closeResellerCustomer(w http.ResponseWriter, r *http.Request, p Principal, tenant repository.Tenant) {
	if repository.TenantDeleting(tenant.Status) && tenant.Status != "deletion_failed" {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "customer deletion is in progress or complete"})
		return
	}
	deletion, err := s.store.Deletions().Begin(r.Context(), tenant.ID, p.User.ID, tenant.ClientName, "keep")
	if err != nil {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "could not queue customer closure"})
		return
	}
	_ = s.store.Resellers().Release(r.Context(), tenant.ID)
	_ = s.audit(r.Context(), &p.User, "reseller.customer.close", fmt.Sprintf("tenant:%d", tenant.ID), "queued", fmt.Sprintf(`{"reseller_id":%q,"job_id":%d}`, p.ResellerID, deletion.JobID))
	writeJSON(w, http.StatusAccepted, map[string]any{"customer": tenant, "deletion": deletion})
}

func (s *Server) handleResellerPlans(w http.ResponseWriter, r *http.Request) {
	p := principalFromContext(r.Context())
	switch r.Method {
	case http.MethodGet:
		plans, err := s.store.Resellers().ListPlans(r.Context(), p.ResellerID)
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "list plans failed"})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"plans": plans})
	case http.MethodPost:
		s.saveResellerPlan(w, r, p, 0)
	default:
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
	}
}

func (s *Server) handleResellerPlanByID(w http.ResponseWriter, r *http.Request) {
	p := principalFromContext(r.Context())
	if strings.HasSuffix(strings.Trim(r.URL.Path, "/"), "/stripe-sync") {
		s.handleResellerPlanStripeSync(w, r, p)
		return
	}
	id, err := strconv.ParseInt(strings.Trim(strings.TrimPrefix(r.URL.Path, "/api/reseller/plans/"), "/"), 10, 64)
	if err != nil || id < 1 {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "plan not found"})
		return
	}
	if r.Method != http.MethodPatch {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	s.saveResellerPlan(w, r, p, id)
}

func (s *Server) handleResellerPlanStripeSync(w http.ResponseWriter, r *http.Request, p Principal) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	if !s.stripeConnectEnabled() {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "Stripe Connect is disabled"})
		return
	}
	path := strings.Trim(strings.TrimPrefix(r.URL.Path, "/api/reseller/plans/"), "/")
	id, err := strconv.ParseInt(strings.TrimSuffix(path, "/stripe-sync"), 10, 64)
	if err != nil || id < 1 {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "plan not found"})
		return
	}
	plan, err := s.store.Resellers().PlanByID(r.Context(), p.ResellerID, id)
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "plan not found"})
		return
	}
	account, err := s.store.Resellers().ConnectAccount(r.Context(), p.ResellerID)
	if err != nil || !account.Active() {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "complete Stripe Connect onboarding first"})
		return
	}
	if plan.StripePriceID != "" {
		writeJSON(w, http.StatusOK, plan)
		return
	}
	if billing.RecurringInterval(plan.Interval) == "" || plan.PriceCents < 1 {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "plan must have a recurring price"})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	priceID, err := s.stripe().SyncPlanOnAccount(ctx, account.StripeAccountID, plan, rand.Text())
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": "Stripe could not complete the request"})
		return
	}
	plan.StripePriceID = priceID
	saved, err := s.store.Resellers().SavePlan(ctx, p.ResellerID, plan)
	if err != nil {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "save plan failed"})
		return
	}
	_ = s.audit(ctx, &p.User, "reseller.plan.synced", fmt.Sprintf("plan:%d", saved.ID), "success", fmt.Sprintf(`{"reseller_id":%q}`, p.ResellerID))
	writeJSON(w, http.StatusOK, saved)
}

func (s *Server) saveResellerPlan(w http.ResponseWriter, r *http.Request, p Principal, id int64) {
	reseller, err := s.store.Resellers().ByID(r.Context(), p.ResellerID)
	if err != nil {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "reseller unavailable"})
		return
	}
	var input struct {
		Name       string                    `json:"name"`
		Slug       string                    `json:"slug"`
		Active     *bool                     `json:"active"`
		PriceCents int64                     `json:"price_cents"`
		Currency   string                    `json:"currency"`
		Interval   string                    `json:"interval"`
		Limits     repository.LimitOverrides `json:"limits"`
		Features   []string                  `json:"features"`
	}
	if err := decodeJSON(r, s.cfg.MaxBodyBytes, &input); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid plan body"})
		return
	}
	input.Name = strings.TrimSpace(input.Name)
	if input.Currency == "" {
		input.Currency = "USD"
	}
	if input.Interval == "" {
		input.Interval = "monthly"
	}
	if input.Active == nil {
		active := true
		input.Active = &active
	}
	if input.Name == "" || !planSlug.MatchString(input.Slug) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid plan metadata"})
		return
	}
	if err := repository.ValidateOverrides(input.Limits); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	if !featuresAllowed(reseller.AllowedFeatures, input.Features) {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "plan features exceed the reseller grant"})
		return
	}
	plan := repository.Plan{ID: id, Name: input.Name, Slug: input.Slug, Active: *input.Active, PriceCents: input.PriceCents, Currency: input.Currency, Interval: input.Interval, Limits: repository.DefaultLimits(), ResellerID: p.ResellerID}
	if id > 0 {
		existing, err := s.store.Resellers().PlanByID(r.Context(), p.ResellerID, id)
		if err != nil {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "plan not found"})
			return
		}
		plan.Limits = existing.Limits
		plan.StripePriceID = existing.StripePriceID
	} else {
		clampResellerPlanDefaults(plan.Limits, input.Limits, reseller)
	}
	for key, value := range input.Limits {
		if value == nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "plan limits cannot be null"})
			return
		}
		plan.Limits[key] = *value
	}
	if err := repository.PlanWithinReseller(reseller, plan); err != nil {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "plan exceeds reseller allocation ceilings"})
		return
	}
	saved, err := s.store.Resellers().SavePlan(r.Context(), p.ResellerID, plan)
	if err != nil {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "save plan failed"})
		return
	}
	_ = s.audit(r.Context(), &p.User, "reseller.plan.save", fmt.Sprintf("plan:%d", saved.ID), "success", fmt.Sprintf(`{"reseller_id":%q}`, p.ResellerID))
	writeJSON(w, http.StatusOK, saved)
}

func clampResellerPlanDefaults(limits repository.Limits, specified repository.LimitOverrides, reseller repository.Reseller) {
	clamp := func(key string, ceiling int64) {
		if _, explicit := specified[key]; explicit || !repository.FiniteLimit(ceiling) {
			return
		}
		if limits[key] > ceiling {
			limits[key] = ceiling
		}
	}
	clamp("max_sites", reseller.MaxSites)
	clamp("max_disk_mb", reseller.MaxDiskMB)
	clamp("max_database_size_mb", reseller.MaxDBMB)
	clamp("mailcow_quota_mb", reseller.MaxMailMB)
	clamp("max_memory_mb", reseller.MaxRAMMB)
	if repository.FiniteLimit(reseller.MaxCPUMillicores) {
		cores := reseller.MaxCPUMillicores / 1000
		if cores < 1 {
			cores = 1
		}
		clamp("max_cpu_cores", cores)
	}
}

func featuresAllowed(allowed, requested []string) bool {
	if len(requested) == 0 {
		return true
	}
	set := map[string]bool{}
	for _, feature := range allowed {
		set[feature] = true
	}
	for _, feature := range requested {
		if !set[feature] {
			return false
		}
	}
	return true
}

func (s *Server) handleResellerAudit(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	p := principalFromContext(r.Context())
	logs, err := s.store.AuditLogs().ListRecent(r.Context(), 500)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "list audit logs failed"})
		return
	}
	tenants, err := s.store.Resellers().ListTenants(r.Context(), p.ResellerID)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "list customers failed"})
		return
	}
	owned := map[int64]bool{}
	for _, tenant := range tenants {
		owned[tenant.ID] = true
	}
	members, _ := s.store.Resellers().MemberUserIDs(r.Context(), p.ResellerID)
	memberSet := map[int64]bool{}
	for _, id := range members {
		memberSet[id] = true
	}
	out := make([]repository.AuditLog, 0)
	for _, log := range logs {
		if memberSet[log.ActorID] || (log.TenantID != nil && owned[*log.TenantID] && strings.HasPrefix(log.Action, "reseller.")) {
			out = append(out, log)
		}
		if len(out) >= 100 {
			break
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"audit_logs": out})
}

func (s *Server) resolveResellerPrincipal(r *http.Request, user repository.User) (string, string, error) {
	if user.Role != repository.RoleReseller {
		return "", "", nil
	}
	_, reseller, err := s.store.Resellers().MembershipForUser(r.Context(), user.ID)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) || errors.Is(err, repository.ErrResellerNotFound) {
			return "", "", repository.ErrResellerNotFound
		}
		return "", "", err
	}
	return reseller.ID, reseller.Status, nil
}
