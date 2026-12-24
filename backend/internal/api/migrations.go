package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/emanuele/hostkit/backend/internal/dnsprovider"
	"github.com/emanuele/hostkit/backend/internal/placement"
	"github.com/emanuele/hostkit/backend/internal/storage/repository"
)

func publicMigration(m repository.TenantMigration) map[string]any {
	return map[string]any{
		"id": m.ID, "tenant_id": m.TenantID, "source_node_id": m.SourceNodeID, "target_node_id": m.TargetNodeID,
		"status": m.Status, "placement_generation": m.PlacementGeneration, "current_job_id": m.CurrentJobID,
		"error": m.Error, "created_at": m.CreatedAt, "updated_at": m.UpdatedAt, "completed_at": m.CompletedAt,
		"reserved_cpu_millicores": m.ReservedCPUMillicores, "reserved_ram_mb": m.ReservedRAMMB,
		"reserved_disk_mb": m.ReservedDiskMB, "reserved_tenants": m.ReservedTenants,
		"bundle_sha256": m.BundleSHA256, "bundle_bytes": m.BundleBytes,
	}
}

func (s *Server) handleAdminMigrations(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	rows, err := s.store.Migrations().List(r.Context(), 100)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "list migrations failed"})
		return
	}
	out := make([]map[string]any, 0, len(rows))
	for _, row := range rows {
		out = append(out, publicMigration(row))
	}
	writeJSON(w, http.StatusOK, map[string]any{"migrations": out})
}

func (s *Server) handleAdminMigrationByID(w http.ResponseWriter, r *http.Request) {
	raw := strings.Trim(strings.TrimPrefix(r.URL.Path, "/api/admin/migrations/"), "/")
	idPart, action, _ := strings.Cut(raw, "/")
	id, err := strconv.ParseInt(idPart, 10, 64)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid migration id"})
		return
	}
	p := principalFromContext(r.Context())
	switch action {
	case "":
		if r.Method != http.MethodGet {
			writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
			return
		}
		migration, err := s.store.Migrations().ByID(r.Context(), id)
		if err != nil {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "migration not found"})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"migration": publicMigration(migration)})
	case "advance":
		if r.Method != http.MethodPost {
			writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
			return
		}
		var req struct {
			Cutover bool `json:"cutover"`
		}
		_ = decodeJSON(r, s.cfg.MaxBodyBytes, &req)
		migration, err := placement.AdvanceMigration(r.Context(), s.store, id, req.Cutover)
		if err != nil {
			writeMigrationError(w, err)
			return
		}
		if migration.Status == "cutting_over" || migration.Status == "completed" {
			_ = s.syncTenantNodeDNS(r.Context(), migration.TenantID)
		}
		_ = s.audit(r.Context(), &p.User, "admin.migration.advance", fmt.Sprintf("migration:%d", migration.ID), "success", fmt.Sprintf(`{"status":%q}`, migration.Status))
		writeJSON(w, http.StatusOK, map[string]any{"migration": publicMigration(migration)})
	case "rollback", "cancel":
		if r.Method != http.MethodPost {
			writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
			return
		}
		var migration repository.TenantMigration
		if action == "cancel" {
			migration, err = placement.CancelMigration(r.Context(), s.store, id)
		} else {
			migration, err = placement.RollbackMigration(r.Context(), s.store, id)
		}
		if err != nil {
			writeMigrationError(w, err)
			return
		}
		_ = s.audit(r.Context(), &p.User, "admin.migration."+action, fmt.Sprintf("migration:%d", migration.ID), "success", fmt.Sprintf(`{"status":%q}`, migration.Status))
		writeJSON(w, http.StatusOK, map[string]any{"migration": publicMigration(migration)})
	default:
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "not found"})
	}
}

func (s *Server) handleAdminTenantMigrations(w http.ResponseWriter, r *http.Request) {
	id, ok := tenantPathID(w, r)
	if !ok {
		return
	}
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	var req struct {
		TargetNodeID int64 `json:"target_node_id"`
		Start        *bool `json:"start"`
	}
	if err := decodeJSON(r, s.cfg.MaxBodyBytes, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	if req.TargetNodeID <= 0 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "target_node_id is required"})
		return
	}
	p := principalFromContext(r.Context())
	key := r.Header.Get("Idempotency-Key")
	err := s.store.WithDatabaseTransaction(r.Context(), id, func(ctx context.Context) error {
		migration, err := placement.PlanMigration(ctx, s.store, id, req.TargetNodeID, p.User.ID, key)
		if err != nil {
			return err
		}
		start := req.Start == nil || *req.Start
		if start && migration.Status == "planned" {
			migration, err = placement.AdvanceMigration(ctx, s.store, migration.ID, false)
			if err != nil {
				return err
			}
		}
		_ = s.audit(ctx, &p.User, "admin.migration.plan", fmt.Sprintf("tenant:%d", id), "success", fmt.Sprintf(`{"migration_id":%d,"target_node_id":%d}`, migration.ID, req.TargetNodeID))
		writeJSON(w, http.StatusAccepted, map[string]any{"migration": publicMigration(migration)})
		return nil
	})
	if err != nil {
		writeMigrationError(w, err)
	}
}

func (s *Server) handleAdminTenantDNSTargets(w http.ResponseWriter, r *http.Request) {
	id, ok := tenantPathID(w, r)
	if !ok {
		return
	}
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	targets, err := placement.PublicIPsForTenant(r.Context(), s.store, id, s.domainDNS.publicIPs)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "resolve DNS targets failed"})
		return
	}
	names, err := placement.TenantHostnames(r.Context(), s.store, id)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "list tenant hostnames failed"})
		return
	}
	var records []dnsprovider.Record
	for _, name := range names {
		for _, ip := range targets.IPv4 {
			records = append(records, dnsprovider.Record{Name: name, Type: "A", Content: ip, TTL: 300})
		}
		for _, ip := range targets.IPv6 {
			records = append(records, dnsprovider.Record{Name: name, Type: "AAAA", Content: ip, TTL: 300})
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"targets": targets, "records": records})
}

func (s *Server) syncTenantNodeDNS(ctx context.Context, tenantID int64) error {
	token := s.cloudflareToken()
	if token == "" {
		return nil
	}
	targets, err := placement.PublicIPsForTenant(ctx, s.store, tenantID, s.domainDNS.publicIPs)
	if err != nil || len(targets.Addresses) == 0 {
		return err
	}
	names, err := placement.TenantHostnames(ctx, s.store, tenantID)
	if err != nil {
		return err
	}
	provider := dnsprovider.NewCloudflare(token)
	for _, name := range names {
		for _, addr := range targets.Addresses {
			typ := "A"
			if addr.Is6() {
				typ = "AAAA"
			}
			if err := provider.UpsertRecord(ctx, name, dnsprovider.Record{Name: name, Type: typ, Content: addr.String(), TTL: 300}); err != nil {
				return err
			}
		}
	}
	return nil
}

func writeMigrationError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, placement.ErrMigrationActive), errors.Is(err, placement.ErrSameNode), errors.Is(err, placement.ErrMigrationState):
		writeJSON(w, http.StatusConflict, map[string]string{"error": err.Error()})
	case errors.Is(err, placement.ErrTargetUnavailable), errors.Is(err, placement.ErrNoCapacity), errors.Is(err, placement.ErrPinnedRejected):
		writeJSON(w, http.StatusConflict, map[string]string{"error": err.Error()})
	case errors.Is(err, placement.ErrMigrationNotFound):
		writeJSON(w, http.StatusNotFound, map[string]string{"error": err.Error()})
	default:
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
	}
}

func (s *Server) openBackupTarget(agent repository.Agent) placement.BackupTarget {
	raw := strings.TrimSpace(agent.BackupTargetJSON)
	if raw == "" {
		return placement.BackupTarget{}
	}
	if s.cfg.JobSecrets != nil && strings.HasPrefix(raw, "enc:") {
		plain, err := s.cfg.JobSecrets.Open(raw, []byte("agent-backup:"+strconv.FormatInt(agent.ID, 10)))
		if err != nil {
			return placement.BackupTarget{}
		}
		raw = string(plain)
	}
	target, err := placement.ParseBackupTarget(raw)
	if err != nil {
		return placement.BackupTarget{}
	}
	return target
}

func (s *Server) sealBackupTarget(agentID int64, target placement.BackupTarget) (string, error) {
	raw, err := json.Marshal(target)
	if err != nil {
		return "", err
	}
	if s.cfg.JobSecrets == nil {
		return string(raw), nil
	}
	return s.cfg.JobSecrets.Seal(raw, []byte("agent-backup:"+strconv.FormatInt(agentID, 10)))
}
