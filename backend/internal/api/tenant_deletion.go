package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"time"

	"github.com/emanuele/hostkit/backend/internal/jobs"
	"github.com/emanuele/hostkit/backend/internal/storage/repository"
)

// Call under the tenant transaction when a request can create external state.
func (s *Server) requireTenantMutation(ctx context.Context, id int64) error {
	tenant, err := s.store.Tenants().ByID(ctx, id)
	if err == nil && repository.TenantDeleting(tenant.Status) {
		return repository.ErrTenantDeletionConflict
	}
	return err
}

func (s *Server) handleTenantDeletion(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	p := principalFromContext(ctx)
	fail := func(status int, code, message string) {
		if isV1(r) {
			writeV1Error(w, status, code, map[string]any{"hint": message})
			return
		}
		writeJSON(w, status, map[string]string{"error": message})
	}
	if p.User.Role != repository.RoleAdmin || p.Session.Impersonate || (p.APIKey != nil && p.APIKey.TenantID != nil) {
		fail(403, "scope_forbidden", "Administrator access is required.")
		return
	}
	if r.Method != GET && r.Method != POST {
		fail(405, "method_not_allowed", "Use GET to preview or POST to queue deletion.")
		return
	}
	var req struct {
		Confirm bool   `json:"confirm"`
		Name    string `json:"name"`
		Backups string `json:"backups"`
	}
	if r.Method == POST {
		if p.APIKey == nil && (p.Session.CreatedAt.IsZero() || time.Since(p.Session.CreatedAt) >= 10*time.Minute) {
			fail(403, "scope_forbidden", "Sign in again before deleting a customer.")
			return
		}

		body := http.MaxBytesReader(w, r.Body, s.cfg.MaxBodyBytes)
		defer body.Close()
		decoder := json.NewDecoder(body)
		decoder.DisallowUnknownFields()
		var trailing json.RawMessage
		if decoder.Decode(&req) != nil || decoder.Decode(&trailing) != io.EOF {
			fail(400, "validation_failed", "Use a JSON object containing confirm, name and optional backups.")
			return
		}
		if !req.Confirm || req.Name == "" {
			fail(400, "confirmation_required", "Set confirm to true and provide the exact customer name.")
			return
		}
		if req.Backups == "" {
			req.Backups = "keep"
		}
		if req.Backups != "keep" && req.Backups != "purge" {
			fail(400, "validation_failed", "Specify backups as keep or purge.")
			return
		}
	}
	idText := r.PathValue("tenant")
	if isV1(r) {
		idText = r.PathValue("id")
	}
	var tenant repository.Tenant
	var err error
	if idText == "" && isV1(r) && r.Method == POST {
		tenant, err = s.store.Tenants().ByClientName(ctx, req.Name)
		idText = strconv.FormatInt(tenant.ID, 10)
	} else {
		if !validV1ID(idText) {
			fail(404, "not_found", "Customer not found.")
			return
		}
		id, _ := strconv.ParseInt(idText, 10, 64)
		tenant, err = s.store.Tenants().ByID(ctx, id)
	}
	id := tenant.ID
	if errors.Is(err, sql.ErrNoRows) {
		fail(404, "not_found", "Customer not found.")
		return
	}
	if err != nil {
		fail(500, "internal_error", "Could not load customer.")
		return
	}
	setAuditTenant(ctx, &id)
	data := map[string]any{"id": idText, "object": "tenant_deletion", "name": tenant.ClientName, "status": tenant.Status}
	respond := func(status int) {
		if isV1(r) {
			writeJSON(w, status, map[string]any{"data": data, "request_id": w.Header().Get("X-Request-ID")})
			return
		}
		writeJSON(w, status, data)
	}
	repo := s.store.Deletions()
	if r.Method == GET {
		d, err := repo.Get(ctx, id)
		if err == nil {
			data["deletion"] = d
		} else if !errors.Is(err, sql.ErrNoRows) {
			fail(500, "internal_error", "Could not load deletion progress.")
			return
		}
		// Status reads stay available even if an external provider is down.
		if !repository.TenantDeleting(tenant.Status) {
			inventory, err := repo.Inventory(ctx, id)
			if err != nil {
				fail(500, "internal_error", "Could not load deletion inventory.")
				return
			}
			inventory["tenant files, quotas and SFTP/Linux account"] = []string{tenant.SystemID}
			ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
			defer cancel()
			if s.cfg.AgentClient != nil || tenant.AgentID != nil {
				host, err := jobs.TenantDeletionHostInventory(ctx, s.store, s.cfg.AgentClient, tenant)
				if err != nil {
					fail(503, "unavailable", "Could not inspect the assigned host inventory.")
					return
				}
				for label, items := range host {
					inventory[label] = items
				}
			}
			inventory["Cloudflare managed DNS records"], err = jobs.TenantDeletionDNS(ctx, s.store, s.cfg.JobSecrets, id, false)
			if err != nil {
				fail(503, "unavailable", "Could not verify the managed Cloudflare inventory.")
				return
			}
			snapshots, err := jobs.TenantDeletionBackupInventory(ctx, s.store, s.cfg.JobSecrets, s.cfg.AgentClient, tenant)
			if err != nil {
				fail(503, "unavailable", "Could not inspect backup snapshots.")
				return
			}
			for target, items := range snapshots {
				inventory[target+" backup snapshots"] = items
			}
			data["inventory"] = inventory
		}
		respond(200)
		return
	}
	if req.Name != tenant.ClientName {
		fail(400, "confirmation_required", "Set confirm to true and provide the exact customer name.")
		return
	}
	d, err := repo.Begin(ctx, id, p.User.ID, req.Name, req.Backups)
	switch {
	case errors.Is(err, repository.ErrTenantConfirmation):
		fail(400, "confirmation_required", "The customer name has changed. Preview the customer and confirm again.")
	case errors.Is(err, repository.ErrTenantDeletionConflict), errors.Is(err, repository.ErrJobChanged):
		fail(409, "conflict", "Deletion is already queued or complete. A retry requires the original backup choice.")
	case err != nil:
		fail(500, "internal_error", "Could not queue customer deletion.")
	default:
		data["status"] = "deleting"
		data["deletion"] = d
		respond(202)
	}
}
