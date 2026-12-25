package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"time"

	"github.com/emanuele/hostkit/backend/internal/jobs"
	"github.com/emanuele/hostkit/backend/internal/panelsettings"
	"github.com/emanuele/hostkit/backend/internal/storage/repository"
)

type backupHistoryRow struct {
	repository.BackupRun
	jobs.BackupResult
	DurationSeconds *int64 `json:"duration_seconds,omitempty"`
}

func (s *Server) backupHistory(ctx context.Context, tenantID int64, limit int) ([]backupHistoryRow, error) {
	runs, err := s.store.Backups().Recent(ctx, tenantID, limit)
	if err != nil {
		return nil, err
	}
	out := make([]backupHistoryRow, 0, len(runs))
	for _, run := range runs {
		entry := backupHistoryRow{BackupRun: run}
		if run.Detail != nil && json.Unmarshal([]byte(*run.Detail), &entry.BackupResult) != nil {
			entry.Error = "Backup operation interrupted"
		}
		if run.StartedAt != nil && run.FinishedAt != nil {
			duration := int64(run.FinishedAt.Sub(*run.StartedAt).Seconds())
			entry.DurationSeconds = &duration
		}
		out = append(out, entry)
	}
	return out, nil
}

type backupTenantHealth struct {
	ID          int64                     `json:"tenant_id"`
	Name        string                    `json:"name"`
	Status      string                    `json:"status"`
	LastSuccess *time.Time                `json:"last_success,omitempty"`
	Latest      *backupHistoryRow         `json:"latest,omitempty"`
	Storage     []jobs.BackupTargetResult `json:"storage,omitempty"`
}

func (s *Server) backupHealth(ctx context.Context, tenants []repository.Tenant) ([]backupTenantHealth, error) {
	items := make([]backupTenantHealth, 0, len(tenants))
	for _, tenant := range tenants {
		item := backupTenantHealth{ID: tenant.ID, Name: tenant.ClientName, Status: "disabled"}
		if s.cfg.BackupsEnabled && (tenant.Status == "active" || tenant.Status == "suspended") {
			policy, err := jobs.BackupPolicyFor(ctx, s.store, tenant.ID)
			if err != nil {
				return nil, err
			}
			history, err := s.backupHistory(ctx, tenant.ID, 100)
			if err != nil {
				return nil, err
			}
			last, err := s.store.Backups().LastSuccessful(ctx, tenant.ID)
			if err != nil && !errors.Is(err, sql.ErrNoRows) {
				return nil, err
			}
			item.Status = "ok"
			if !last.IsZero() {
				item.LastSuccess = &last
			}
			if last.IsZero() || time.Since(last) > time.Duration(policy.IntervalDays+1)*24*time.Hour {
				item.Status = "missing"
			}
			storageSeen := make(map[string]bool)
			completed := false
			for i := range history {
				run := &history[i]
				if run.Type != repository.BackupRunJob {
					continue
				}
				if item.Latest == nil {
					item.Latest = run
				}
				if !completed && run.FinishedAt != nil {
					completed = true
					if run.Status == repository.JobFailed {
						item.Status = "failed"
						item.Latest = run
					}
				}
				for _, target := range run.Targets {
					if !storageSeen[target.Target] && target.RepositoryBytes > 0 {
						item.Storage = append(item.Storage, target)
						storageSeen[target.Target] = true
					}
				}
			}

		}
		items = append(items, item)
	}
	return items, nil
}

func (s *Server) handleBackups(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	user := principalFromContext(ctx).User
	errorResponse := func(status int, message string) {
		writeJSON(w, status, map[string]string{"error": message})
	}
	admin := r.URL.Path == "/api/admin/backups"
	var tenantID int64
	if admin {
		raw := r.URL.Query().Get("tenant_id")
		if raw == "" && r.Method == http.MethodGet {
			tenants, err := s.store.Tenants().List(ctx)
			if err == nil {
				var health []backupTenantHealth
				health, err = s.backupHealth(ctx, tenants)
				if err == nil {
					writeJSON(w, http.StatusOK, map[string]any{"enabled": s.cfg.BackupsEnabled, "tenants": health})
					return
				}
			}
			errorResponse(http.StatusInternalServerError, "could not load backup health")
			return
		}
		tenantID, _ = strconv.ParseInt(raw, 10, 64)
	} else if user.TenantID != nil {
		tenantID = *user.TenantID
	}
	if tenantID < 1 {
		errorResponse(http.StatusBadRequest, "tenant is required")
		return
	}
	tenant, err := s.store.Tenants().ByID(ctx, tenantID)
	if err != nil {
		errorResponse(http.StatusNotFound, "tenant not found")
		return
	}
	if !s.cfg.BackupsEnabled {
		errorResponse(http.StatusServiceUnavailable, "backups are disabled")
		return
	}
	switch r.Method {
	case http.MethodGet:
		if target := r.URL.Query().Get("target"); target != "" {
			listCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
			defer cancel()
			snapshots, err := jobs.ListBackupSnapshots(listCtx, s.store, s.cfg.JobSecrets, s.cfg.AgentClient, tenant, target)
			if err != nil {
				errorResponse(http.StatusBadGateway, "snapshot list unavailable for this target")
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"snapshots": snapshots})
			return
		}
		history, err := s.backupHistory(ctx, tenantID, 30)
		if err != nil {
			errorResponse(http.StatusInternalServerError, "could not load backup runs")
			return
		}
		assets, err := jobs.BackupAssets(ctx, s.store, tenant)
		if err != nil {
			errorResponse(http.StatusInternalServerError, "could not load backup resources")
			return
		}
		mailboxes, err := jobs.BackupMailboxes(ctx, s.store, tenantID)
		if err != nil {
			errorResponse(http.StatusInternalServerError, "could not load backup mailboxes")
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"runs": history, "assets": assets, "mailboxes": mailboxes,
			"s3_configured": s.setting(panelsettings.BackupS3Endpoint) != "" && s.setting(panelsettings.BackupS3Bucket) != "",
		})
	case http.MethodPost:
		var request struct {
			Action  string                `json:"action"`
			Restore *jobs.BackupSelection `json:"restore"`
		}
		if decodeJSON(r, s.cfg.MaxBodyBytes, &request) != nil ||
			(request.Action != "backup" && request.Action != "restore") ||
			(request.Action == "backup" && request.Restore != nil) ||
			(request.Action == "restore" && (request.Restore == nil || !request.Restore.Valid())) {
			errorResponse(http.StatusBadRequest, "invalid backup request or missing restore confirmation")
			return
		}
		if request.Restore != nil {
			assets, err := jobs.BackupAssets(ctx, s.store, tenant)
			if err != nil {
				errorResponse(http.StatusInternalServerError, "could not load backup resources")
				return
			}
			resolved, err := jobs.ResolveBackupRestore(ctx, s.store, tenantID, assets, *request.Restore)
			if err != nil {
				if errors.Is(err, jobs.ErrBackupSelection) {
					errorResponse(http.StatusNotFound, "restore resource not found")
				} else {
					errorResponse(http.StatusInternalServerError, "could not load restore resources")
				}
				return
			}
			if isV1DryRun(ctx) {
				effects := map[string]string{"export": "Create a new export directory in the tenant home", "replace": "Replace the live site webroot and recreate its containers", "import": "Import into the selected destination"}
				preview := map[string]any{"effect": effects[request.Restore.Mode], "mode": request.Restore.Mode,
					"resource": resolved.Asset, "snapshot": request.Restore.Snapshot, "target": request.Restore.Target}
				if request.Restore.Mode == "replace" {
					preview["destination_path"] = fmt.Sprintf("sites/%d/public", resolved.Asset.ID)
				}
				if resolved.Destination.ID != 0 {
					preview["destination"] = resolved.Destination
				}
				if len(resolved.Mailboxes) != 0 {
					preview["mailboxes"] = resolved.Mailboxes
				}
				writeJSON(w, http.StatusOK, preview)
				return
			}
		}
		job, err := jobs.EnqueueBackup(ctx, s.store, tenant, user.ID, request.Restore, false, time.Now())
		switch {
		case errors.Is(err, jobs.ErrBackupRate):
			errorResponse(http.StatusTooManyRequests, err.Error())
		case errors.Is(err, jobs.ErrBackupBusy):
			errorResponse(http.StatusConflict, err.Error())
		case err != nil:
			errorResponse(http.StatusInternalServerError, "could not enqueue backup operation")
		default:
			_ = s.audit(ctx, &user, "backups."+request.Action, strconv.FormatInt(tenant.ID, 10), "success", fmt.Sprintf(`{"job_id":%d}`, job.ID))
			writeJSON(w, http.StatusAccepted, map[string]any{"job_id": job.ID})
		}
	default:
		w.WriteHeader(http.StatusMethodNotAllowed)
	}
}
