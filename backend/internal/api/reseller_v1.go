package api

import (
	"net/http"
	"strconv"
	"strings"

	"github.com/emanuele/hostkit/backend/internal/storage/repository"
)

func (s *Server) resellerAPIPrincipal(w http.ResponseWriter, r *http.Request) (Principal, bool) {
	p := principalFromContext(r.Context())
	if p.ResellerID == "" || p.ResellerStatus != "active" || p.User.Role != repository.RoleReseller {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "not found"})
		return Principal{}, false
	}
	return p, true
}

func (s *Server) v1ResellerOverview(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.resellerAPIPrincipal(w, r); !ok {
		return
	}
	s.handleResellerOverview(w, r)
}

func (s *Server) v1ResellerUsage(w http.ResponseWriter, r *http.Request) {
	p, ok := s.resellerAPIPrincipal(w, r)
	if !ok {
		return
	}
	s.writeResellerUsage(w, r, p.ResellerID)
}

func (s *Server) v1ResellerCustomers(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.resellerAPIPrincipal(w, r); !ok {
		return
	}
	s.handleResellerCustomers(w, r)
}

func (s *Server) v1ResellerCustomerByID(w http.ResponseWriter, r *http.Request) {
	p, ok := s.resellerAPIPrincipal(w, r)
	if !ok {
		return
	}
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id < 1 {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "customer not found"})
		return
	}
	tenant, err := s.store.Resellers().TenantByID(r.Context(), p.ResellerID, id)
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "customer not found"})
		return
	}
	writeJSON(w, http.StatusOK, tenant)
}

func (s *Server) v1ResellerPlans(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.resellerAPIPrincipal(w, r); !ok {
		return
	}
	s.handleResellerPlans(w, r)
}

func (s *Server) v1ResellerPlanByID(w http.ResponseWriter, r *http.Request) {
	p, ok := s.resellerAPIPrincipal(w, r)
	if !ok {
		return
	}
	id, err := strconv.ParseInt(strings.TrimSpace(r.PathValue("id")), 10, 64)
	if err != nil || id < 1 {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "plan not found"})
		return
	}
	plan, err := s.store.Resellers().PlanByID(r.Context(), p.ResellerID, id)
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "plan not found"})
		return
	}
	writeJSON(w, http.StatusOK, plan)
}

func (s *Server) v1ResellerBranding(w http.ResponseWriter, r *http.Request) {
	p, ok := s.resellerAPIPrincipal(w, r)
	if !ok {
		return
	}
	item, err := s.store.Resellers().Branding(r.Context(), p.ResellerID)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "load branding failed"})
		return
	}
	writeJSON(w, http.StatusOK, item)
}
