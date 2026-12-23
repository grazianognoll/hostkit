package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/emanuele/hostkit/backend/internal/storage/repository"
)

func publicAgent(a repository.Agent) map[string]any {
	return map[string]any{
		"id": a.ID, "name": a.Name, "url": a.URL, "status": a.Status, "state": a.State,
		"region": a.Region, "arch": a.Arch, "host_mode": a.HostMode,
		"public_ipv4": a.PublicIPv4, "public_ipv6": a.PublicIPv6,
		"capabilities":            json.RawMessage(emptyJSON(a.CapabilitiesJSON, "[]")),
		"capacity_cpu_millicores": a.CapacityCPUMillicores, "capacity_ram_mb": a.CapacityRAMMB,
		"capacity_disk_mb": a.CapacityDiskMB, "capacity_max_tenants": a.CapacityMaxTenants,
		"reserved_cpu_millicores": a.ReservedCPUMillicores, "reserved_ram_mb": a.ReservedRAMMB,
		"reserved_disk_mb": a.ReservedDiskMB, "reserved_tenants": a.ReservedTenants,
		"agent_build": a.AgentBuild, "protocol_version": a.ProtocolVersion,
		"tls_san": a.TLSSAN, "spki_pins": json.RawMessage(emptyJSON(a.SPKIPinsJSON, "[]")),
		"signing_key_id": a.SigningKeyID, "secondary_signing_key_id": a.SecondarySigningKeyID,
		"key_rotation_pending": a.SecondaryTokenEnc != "",
		"last_seen_at":         a.LastSeenAt, "created_at": a.CreatedAt,
	}
}

func emptyJSON(raw, fallback string) string {
	if strings.TrimSpace(raw) == "" {
		return fallback
	}
	return raw
}

func (s *Server) handleAdminAgentAction(w http.ResponseWriter, r *http.Request, agentID int64, action string) {
	agent, err := s.store.Agents().ByID(r.Context(), agentID)
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "agent not found"})
		return
	}
	p := principalFromContext(r.Context())
	switch action {
	case "state":
		if r.Method != http.MethodPost {
			writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
			return
		}
		var req struct {
			State string `json:"state"`
		}
		if err := decodeJSON(r, s.cfg.MaxBodyBytes, &req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		switch req.State {
		case "enabled", "draining", "quarantined":
		default:
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "state must be enabled, draining or quarantined"})
			return
		}
		agent.State = req.State
		agent, err = s.store.Agents().Update(r.Context(), agent)
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "update agent state failed"})
			return
		}
		_ = s.audit(r.Context(), &p.User, "admin.agent.state", fmt.Sprintf("agent:%d", agent.ID), "success", fmt.Sprintf(`{"state":%q}`, agent.State))
		writeJSON(w, http.StatusOK, map[string]any{"agent": publicAgent(agent)})
	case "capacity":
		if r.Method != http.MethodPatch && r.Method != http.MethodPost {
			writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
			return
		}
		var req struct {
			Region                string   `json:"region"`
			Arch                  string   `json:"arch"`
			HostMode              string   `json:"host_mode"`
			PublicIPv4            string   `json:"public_ipv4"`
			PublicIPv6            string   `json:"public_ipv6"`
			TLSSAN                string   `json:"tls_san"`
			SPKIPins              []string `json:"spki_pins"`
			CapacityCPUMillicores *int64   `json:"capacity_cpu_millicores"`
			CapacityRAMMB         *int64   `json:"capacity_ram_mb"`
			CapacityDiskMB        *int64   `json:"capacity_disk_mb"`
			CapacityMaxTenants    *int64   `json:"capacity_max_tenants"`
		}
		if err := decodeJSON(r, s.cfg.MaxBodyBytes, &req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		if req.Region != "" {
			agent.Region = req.Region
		}
		if req.Arch != "" {
			agent.Arch = req.Arch
		}
		if req.HostMode != "" {
			agent.HostMode = req.HostMode
		}
		if req.PublicIPv4 != "" {
			agent.PublicIPv4 = req.PublicIPv4
		}
		if req.PublicIPv6 != "" {
			agent.PublicIPv6 = req.PublicIPv6
		}
		if req.TLSSAN != "" {
			agent.TLSSAN = req.TLSSAN
		}
		if req.SPKIPins != nil {
			raw, _ := json.Marshal(req.SPKIPins)
			agent.SPKIPinsJSON = string(raw)
		}
		if req.CapacityCPUMillicores != nil {
			agent.CapacityCPUMillicores = *req.CapacityCPUMillicores
		}
		if req.CapacityRAMMB != nil {
			agent.CapacityRAMMB = *req.CapacityRAMMB
		}
		if req.CapacityDiskMB != nil {
			agent.CapacityDiskMB = *req.CapacityDiskMB
		}
		if req.CapacityMaxTenants != nil {
			agent.CapacityMaxTenants = *req.CapacityMaxTenants
		}
		agent, err = s.store.Agents().Update(r.Context(), agent)
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "update agent capacity failed"})
			return
		}
		_ = s.audit(r.Context(), &p.User, "admin.agent.capacity", fmt.Sprintf("agent:%d", agent.ID), "success", "{}")
		writeJSON(w, http.StatusOK, map[string]any{"agent": publicAgent(agent)})
	case "rotate-key":
		if r.Method != http.MethodPost {
			writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
			return
		}
		var req struct {
			Action string `json:"action"`
			Token  string `json:"token"`
			KeyID  string `json:"key_id"`
		}
		if err := decodeJSON(r, s.cfg.MaxBodyBytes, &req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		switch req.Action {
		case "stage":
			if strings.TrimSpace(req.Token) == "" || strings.TrimSpace(req.KeyID) == "" {
				writeJSON(w, http.StatusBadRequest, map[string]string{"error": "token and key_id are required to stage a key"})
				return
			}
			if s.cfg.JobSecrets == nil {
				writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "secret storage unavailable"})
				return
			}
			sealed, err := s.cfg.JobSecrets.Seal([]byte(req.Token), []byte("agent-secondary:"+strconv.FormatInt(agent.ID, 10)))
			if err != nil {
				writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "store staged key failed"})
				return
			}
			agent.SecondaryTokenEnc = sealed
			agent.SecondarySigningKeyID = req.KeyID
		case "promote":
			if agent.SecondaryTokenEnc == "" {
				writeJSON(w, http.StatusConflict, map[string]string{"error": "no staged key to promote"})
				return
			}
			if s.cfg.JobSecrets == nil {
				writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "secret storage unavailable"})
				return
			}
			plain, err := s.cfg.JobSecrets.Open(agent.SecondaryTokenEnc, []byte("agent-secondary:"+strconv.FormatInt(agent.ID, 10)))
			if err != nil {
				writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "open staged key failed"})
				return
			}
			agent.Token = string(plain)
			agent.SigningKeyID = agent.SecondarySigningKeyID
		case "retire":
			agent.SecondaryTokenEnc = ""
			agent.SecondarySigningKeyID = ""
		default:
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "action must be stage, promote or retire"})
			return
		}
		agent, err = s.store.Agents().Update(r.Context(), agent)
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "rotate agent key failed"})
			return
		}
		_ = s.audit(r.Context(), &p.User, "admin.agent.rotate_key", fmt.Sprintf("agent:%d", agent.ID), "success", fmt.Sprintf(`{"action":%q}`, req.Action))
		writeJSON(w, http.StatusOK, map[string]any{"agent": publicAgent(agent)})
	default:
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "not found"})
	}
}
