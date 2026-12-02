package api

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"time"

	"github.com/emanuele/hostkit/backend/internal/agentclient"
)

const siteFilesPath = "/sites/{id}/files"
const siteFilesBodyBytes = 3 << 20

var siteFileSlots = make(chan struct{}, 4)

func (s *Server) siteFiles(w http.ResponseWriter, r *http.Request, id int64) {
	user := principalFromContext(r.Context()).User
	if user.TenantID == nil {
		w.WriteHeader(http.StatusForbidden)
		return
	}
	if err := s.ownsDeploymentSite(r.Context(), *user.TenantID, id); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			w.WriteHeader(http.StatusNotFound)
		} else {
			w.WriteHeader(http.StatusServiceUnavailable)
		}
		return
	}
	select {
	case siteFileSlots <- struct{}{}:
		defer func() { <-siteFileSlots }()
	default:
		w.WriteHeader(http.StatusTooManyRequests)
		return
	}
	var in siteFileInput
	r.Body = http.MaxBytesReader(w, r.Body, siteFilesBodyBytes)
	if err := decodeJSON(r, siteFilesBodyBytes+1, &in); err != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	switch in.Operation {
	case "list", "read", "download", "mkdir", "create", "upload", "edit", "move", "copy", "chmod":
	case "delete":
		if !in.Confirm {
			writeJSON(w, 400, map[string]string{"error": "deletion requires confirmation"})
			return
		}
	default:
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	if len(in.Data) > base64.StdEncoding.EncodedLen(2<<20) {
		w.WriteHeader(http.StatusRequestEntityTooLarge)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 12*time.Second)
	defer cancel()
	tenant, err := s.store.Tenants().ByID(ctx, *user.TenantID)
	if err != nil {
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	client, err := agentclient.ForTenant(ctx, s.store, s.cfg.AgentClient, tenant)
	if err != nil {
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	payload, err := json.Marshal(struct {
		Tenant string `json:"tenant_linux_user"`
		UID    int64  `json:"unix_uid"`
		SiteID int64  `json:"site_id"`
		siteFileInput
	}{tenant.SystemID, tenant.UnixUID, id, in})
	if err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	result, err := client.Execute(ctx, agentclient.ExecuteRequest{Tenant: tenant.SystemID, Action: "site_files", Payload: payload})
	var response map[string]json.RawMessage
	if err != nil || result.Status != "ok" || json.Unmarshal([]byte(result.Output), &response) != nil || response == nil {
		writeJSON(w, 502, map[string]string{"error": "site files unavailable. Check that release 0 and tenant disk quotas are configured"})
		return
	}
	if response["error"] != nil {
		writeJSON(w, 409, map[string]string{"error": "operation refused or file unavailable"})
		return
	}
	switch in.Operation {
	case "list", "read", "download":
	default:
		_ = s.audit(ctx, &user, "me.sites.files."+in.Operation, fmt.Sprintf("site:%d", id), "success", "{}")
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, response)
}

type siteFileInput struct {
	Operation   string `json:"operation"`
	Path        string `json:"path"`
	Destination string `json:"destination,omitempty"`
	Data        string `json:"data,omitempty"`
	Confirm     bool   `json:"confirm,omitempty"`
	Mode        string `json:"mode,omitempty"`
}

func (s *Server) v1SiteFiles(w http.ResponseWriter, r *http.Request) {
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	s.siteFiles(w, r, id)
}
