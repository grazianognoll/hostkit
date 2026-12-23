package api

import (
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode"
)

func (s *Server) handleTenantDetail(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	id, ok := tenantPathID(w, r)
	if !ok {
		return
	}
	tenant, err := s.store.Tenants().ByID(r.Context(), id)
	if !writePlanError(w, err) {
		payload := map[string]any{
			"ID": tenant.ID, "ClientName": tenant.ClientName, "LinuxUser": tenant.LinuxUser,
			"SystemID": tenant.SystemID, "UnixUID": tenant.UnixUID, "BasePath": tenant.BasePath,
			"Status": tenant.Status, "AgentID": tenant.AgentID, "CreatedAt": tenant.CreatedAt, "UpdatedAt": tenant.UpdatedAt,
		}
		if placed, placeErr := s.store.Placements().ByTenantID(r.Context(), tenant.ID); placeErr == nil {
			payload["placement"] = placed
		}
		writeJSON(w, http.StatusOK, payload)
	}
}

func (s *Server) handleBillingOutbox(w http.ResponseWriter, r *http.Request) {
	var id int64
	if r.PathValue("tenant") != "" {
		var ok bool
		id, ok = tenantPathID(w, r)
		if !ok {
			return
		}
	}
	ctx := r.Context()
	billing := s.store.Billing()
	enabled := s.cfg.BillingDeliveryEnabled
	switch r.Method {
	case http.MethodGet:
		var offset int
		if raw := r.URL.Query().Get("offset"); raw != "" {
			var err error
			offset, err = strconv.Atoi(raw)
			if err != nil || offset < 0 {
				writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid offset"})
				return
			}
		}
		events, err := billing.Deliveries(ctx, id, offset)
		if !writeQuotaError(w, err, "load outbox failed") {
			writeJSON(w, http.StatusOK, map[string]any{"events": events, "delivery_enabled": enabled})
		}
	case http.MethodPost:
		if id == 0 {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		if !enabled {
			writeJSON(w, http.StatusConflict, map[string]string{"error": "billing webhook is disabled"})
			return
		}
		var input struct {
			ID string `json:"event_id"`
		}
		if decodeJSON(r, s.cfg.MaxBodyBytes, &input) != nil || len(input.ID) == 0 || len(input.ID) > 256 || strings.ContainsFunc(input.ID, unicode.IsControl) {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid event ID"})
			return
		}
		setAuditTenant(ctx, &id)
		retried, err := billing.RetryDelivery(ctx, id, input.ID, time.Now())
		if writeQuotaError(w, err, "retry delivery failed") {
			return
		}
		if !retried {
			writeJSON(w, http.StatusConflict, map[string]string{"error": "no failed pending delivery for this tenant and event"})
			return
		}
		w.WriteHeader(http.StatusNoContent)
	default:
		w.WriteHeader(http.StatusMethodNotAllowed)
	}
}
