package api

import (
	"database/sql"
	"errors"
	"fmt"
	"math"
	"net/http"
	"strconv"

	"github.com/emanuele/hostkit/backend/internal/jobs"
)

func (s *Server) handleAdminReconcile(w http.ResponseWriter, r *http.Request) {
	tenantID, err := strconv.ParseInt(r.PathValue("tenant"), 10, 64)
	if err != nil || tenantID < 1 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid tenant ID"})
		return
	}
	tenant, err := s.store.Tenants().ByID(r.Context(), tenantID)
	if errors.Is(err, sql.ErrNoRows) {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "tenant not found"})
		return
	}
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "load tenant failed"})
		return
	}
	setAuditTenant(r.Context(), &tenant.ID)
	switch r.Method {
	case http.MethodGet:
		before, limit := int64(math.MaxInt64), 100
		if raw := r.URL.Query().Get("before_id"); raw != "" {
			before, err = strconv.ParseInt(raw, 10, 64)
			if err != nil || before <= 0 {
				writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid before_id"})
				return
			}
		}
		if raw := r.URL.Query().Get("limit"); raw != "" {
			limit, err = strconv.Atoi(raw)
			if err != nil || limit < 1 || limit > 500 {
				writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid limit"})
				return
			}
		}
		items, err := s.store.Drift().History(r.Context(), tenant.ID, before, limit)
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "load drift failed"})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"drift": items})
	case http.MethodPost:
		if tenant.Status != "active" && tenant.Status != "suspended" {
			writeJSON(w, http.StatusConflict, map[string]string{"error": "tenant must be active or suspended"})
			return
		}
		p := principalFromContext(r.Context())
		if r.URL.Query().Has("drift_id") {
			driftID, err := strconv.ParseInt(r.URL.Query().Get("drift_id"), 10, 64)
			if err != nil || driftID < 1 {
				writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid drift ID"})
				return
			}
			job, err := jobs.EnqueueManualRecreation(r.Context(), s.store, tenant.ID, p.User.ID, driftID)
			switch {
			case errors.Is(err, sql.ErrNoRows):
				writeJSON(w, http.StatusNotFound, map[string]string{"error": "drift item not found"})
			case errors.Is(err, jobs.ErrRecreationUnavailable):
				writeJSON(w, http.StatusConflict, map[string]string{"error": err.Error()})
			case err != nil:
				writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "could not queue recreation"})
			default:
				_ = s.audit(r.Context(), &p.User, "admin.tenant.recreate", fmt.Sprintf("drift:%d", driftID), "queued", fmt.Sprintf(`{"job_id":%d}`, job.ID))
				writeJSON(w, http.StatusAccepted, map[string]any{"job_id": job.ID})
			}
			return
		}
		var key string
		if raw := r.Header.Get("Idempotency-Key"); raw != "" {
			if !validIdempotencyKey.MatchString(raw) {
				writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid idempotency key"})
				return
			}
			ctx := jobIdempotencyContext(r.Context(), p.User.ID, tenant.ID, jobs.TenantInventoryAction, raw)
			key, _ = ctx.Value(idempotencyKeyContext{}).(string)
		}
		job, err := jobs.EnqueueReconcile(r.Context(), s.store, tenant, p.User.ID, key)
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "queue inventory failed"})
			return
		}
		_ = s.audit(r.Context(), &p.User, "admin.tenant.reconcile", fmt.Sprintf("tenant:%d", tenant.ID), "queued", fmt.Sprintf(`{"job_id":%d}`, job.ID))
		writeJSON(w, http.StatusAccepted, map[string]any{"job_id": job.ID})
	default:
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
	}
}
