package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"

	"github.com/emanuele/hostkit/backend/internal/jobs"
	"github.com/emanuele/hostkit/backend/internal/storage/repository"
)

func (s *Server) sitePHP(w http.ResponseWriter, r *http.Request, site repository.Site) {
	if site.Runtime != "php" {
		writeJSON(w, 409, map[string]string{"error": "site does not use PHP"})
		return
	}
	ctx := r.Context()
	if r.Method == http.MethodGet {
		version, raw, err := s.store.Sites().PHPSettings(ctx, site.TenantID, site.ID)
		if err != nil {
			w.WriteHeader(500)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, 200, map[string]any{"runtime_version": version, "settings": json.RawMessage(raw)})
		return
	}
	var input struct {
		Version  string             `json:"runtime_version"`
		Settings map[string]*string `json:"settings"`
	}
	if err := decodeJSON(r, s.cfg.MaxBodyBytes, &input); err != nil || (input.Version == "" && len(input.Settings) == 0) {
		writeJSON(w, 400, map[string]string{"error": "provide a PHP version or settings"})
		return
	}
	if input.Version != "" {
		version := siteRuntimeInput{Runtime: "php", Version: input.Version}
		if err := version.validate(); err != nil {
			writeJSON(w, 400, map[string]string{"error": err.Error()})
			return
		}
	}
	user := principalFromContext(ctx).User
	var job repository.Job
	var invalid error
	err := s.store.WithDatabaseTransaction(ctx, site.TenantID, func(ctx context.Context) error {
		_, raw, err := s.store.Sites().PHPSettings(ctx, site.TenantID, site.ID)
		if err != nil {
			return err
		}
		settings := map[string]string{}
		if err := json.Unmarshal([]byte(raw), &settings); err != nil {
			return err
		}
		for key, value := range input.Settings {
			if !repository.IsPHPSetting(key) {
				invalid = fmt.Errorf("unknown PHP setting %q", key)
				return invalid
			}
			if value == nil {
				delete(settings, key)
			} else {
				settings[key] = *value
			}
		}
		limits, err := repository.TenantResourceLimits(ctx, s.store, site.TenantID)
		if err != nil {
			return err
		}
		sites, err := s.store.Sites().ListByTenantID(ctx, site.TenantID)
		if err != nil {
			return err
		}
		capacity := min(max(limits.RuntimeSlots, repository.SiteServiceCount(sites)), limits.TotalCPU*100, limits.TotalMemory/16, limits.TotalPIDs/16)
		if capacity < 2 {
			invalid = fmt.Errorf("tenant runtime budget cannot accommodate PHP")
			return invalid
		}
		invalid = repository.ValidatePHP(settings, min(limits.MemoryMB, limits.TotalMemory/capacity), min(limits.PIDs, limits.TotalPIDs/capacity))
		if invalid != nil {
			return invalid
		}
		encoded, err := json.Marshal(settings)
		if err != nil {
			return err
		}
		if err := s.store.Sites().SetPHPSettings(ctx, site.TenantID, site.ID, string(encoded)); err != nil {
			return err
		}
		if input.Version != "" {
			if err := s.store.Sites().UpdateRuntime(ctx, site.TenantID, site.ID, "php", input.Version); err != nil {
				return err
			}
		}
		job, err = s.enqueueAgentActionJob(ctx, user, jobs.SiteApplyRuntime, &site.TenantID, map[string]any{"site_id": site.ID})
		if err != nil {
			return err
		}
		return s.audit(ctx, &user, "me.sites.php", fmt.Sprintf("site:%d", site.ID), "success", fmt.Sprintf(`{"job_id":%d}`, job.ID))
	})
	if invalid != nil {
		writeJSON(w, 400, map[string]string{"error": invalid.Error()})
		return
	}
	if err != nil {
		writeJSON(w, 500, map[string]string{"error": "save PHP settings failed"})
		return
	}
	writeJSON(w, 202, map[string]any{"job_id": job.ID, "job_status": job.Status})
}
