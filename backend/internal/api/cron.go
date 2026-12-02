package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/emanuele/hostkit/backend/internal/cronjobs"
	"github.com/emanuele/hostkit/backend/internal/jobs"
	"github.com/emanuele/hostkit/backend/internal/storage/repository"
)

type cronInput struct {
	SiteID     json.RawMessage `json:"site_id"`
	TenantWide bool            `json:"tenant_wide"`
	Schedule   *string         `json:"schedule"`
	Command    *string         `json:"command"`
	Timezone   *string         `json:"timezone"`
	Timeout    *int            `json:"timeout_seconds"`
	Enabled    *bool           `json:"enabled"`
}

func (s *Server) handleAdminCron(w http.ResponseWriter, r *http.Request) {
	tenant, _ := strconv.ParseInt(r.PathValue("tenant"), 10, 64)
	if tenant <= 0 {
		http.NotFound(w, r)
		return
	}
	s.listCron(w, r, tenant)
}

func (s *Server) listCron(w http.ResponseWriter, r *http.Request, tenant int64) {
	items, err := s.store.Cron().List(r.Context(), tenant)
	if err != nil {
		writeJSON(w, 500, map[string]string{"error": "could not list cron jobs"})
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, 200, map[string]any{"items": items})
}

func (s *Server) handleCronRun(w http.ResponseWriter, r *http.Request) {
	s.cronMutation(w, r, true)
}

func (s *Server) handleCron(w http.ResponseWriter, r *http.Request) {
	if r.Method != GET {
		s.cronMutation(w, r, false)
		return
	}
	user := principalFromContext(r.Context()).User
	if user.TenantID == nil {
		http.NotFound(w, r)
		return
	}
	if r.PathValue("id") == "" {
		s.listCron(w, r, *user.TenantID)
		return
	}
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	item, err := s.store.Cron().Get(r.Context(), *user.TenantID, id)
	if err != nil {
		writeCronError(w, r, err)
		return
	}
	command, err := s.cfg.JobSecrets.Open(item.Command, cronjobs.CommandAAD(*user.TenantID))
	if err != nil {
		writeCronError(w, r, err)
		return
	}
	item.Command = string(command)
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, 200, item)
}

func (s *Server) cronMutation(w http.ResponseWriter, r *http.Request, run bool) {
	user := principalFromContext(r.Context()).User
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	create := r.Method == POST && !run
	if user.TenantID == nil || (!create && id <= 0) {
		http.NotFound(w, r)
		return
	}
	tenant := *user.TenantID
	var input cronInput
	if !run && (create || r.Method == PATCH) {
		if err := decodeJSON(r, min(s.cfg.MaxBodyBytes, 64<<10), &input); err != nil {
			writeJSON(w, 400, map[string]string{"error": "invalid cron settings"})
			return
		}
	}
	status := http.StatusOK
	var item repository.CronJob
	err := s.store.WithDatabaseTransaction(r.Context(), tenant, func(ctx context.Context) error {
		if err := s.requireTenantMutation(ctx, tenant); err != nil {
			if errors.Is(err, repository.ErrTenantDeletionConflict) {
				return mailRequestError{409, "customer deletion is in progress or complete"}
			}
			return err
		}
		now := time.Now()
		repo := s.store.Cron()
		var err error
		if create {
			item = repository.CronJob{TenantID: tenant, Timezone: "UTC", Timeout: 60, Enabled: true, CreatedAt: now.Unix()}
		} else {
			item, err = repo.Get(ctx, tenant, id)
			if err != nil {
				return err
			}
			if item.LeaseUntil > 0 {
				return mailRequestError{409, "cron job is running"}
			}
		}
		action := "update"
		switch {
		case r.Method == DELETE:
			action, status = "delete", http.StatusNoContent
			err = repo.Delete(ctx, tenant, id)
		case run:
			action, status = "request_run", http.StatusAccepted
			limits, limitErr := repository.EffectiveLimits(ctx, s.store, tenant)
			if limitErr != nil {
				return limitErr
			}
			if limits.Get("max_cron_jobs") == 0 || !item.Enabled || item.RequestedAt != 0 {
				return mailRequestError{409, "cron job is disabled or already queued"}
			}
			if _, siteErr := jobs.ResolveCronSite(ctx, s.store, tenant, item.SiteID); errors.Is(siteErr, sql.ErrNoRows) {
				return mailRequestError{409, "select a deployed PHP or Node site"}
			} else if siteErr != nil {
				return siteErr
			}
			err = repo.Request(ctx, tenant, id, now.Unix())
			item.RequestedAt = now.Unix()
		default:
			if create {
				limits, limitErr := repository.EffectiveLimits(ctx, s.store, tenant)
				if limitErr != nil {
					return limitErr
				}
				count, listErr := repo.Count(ctx, tenant)
				if listErr != nil {
					return listErr
				}
				if count >= limits.Get("max_cron_jobs") {
					return withQuota(409, "cron job limit reached", limits["max_cron_jobs"], int64(count))
				}
			}
			if err := s.applyCronSettings(ctx, &item, input, now); err != nil {
				return err
			}
			if create {
				action, status = "create", http.StatusCreated
				item, err = repo.Create(ctx, item)
			} else {
				item, err = repo.Update(ctx, item)
			}
		}
		if err != nil {
			return err
		}
		return s.audit(ctx, &user, "cron."+action, fmt.Sprint(item.ID), "success", "{}")
	})
	if err != nil {
		writeCronError(w, r, err)
		return
	}
	if status == http.StatusNoContent {
		w.WriteHeader(status)
		return
	}
	// Keep commands and run output out of mutation responses and idempotency records.
	item.Command, item.LastOutput = "", ""
	writeJSON(w, status, item)
}

func (s *Server) applyCronSettings(ctx context.Context, item *repository.CronJob, input cronInput, now time.Time) error {
	if input.TenantWide && len(input.SiteID) != 0 {
		return mailRequestError{400, "provide a site or choose tenant-wide execution"}
	}
	if input.TenantWide || string(input.SiteID) == "null" {
		item.SiteID = nil
	} else if len(input.SiteID) != 0 {
		var id int64
		if json.Unmarshal(input.SiteID, &id) != nil || id <= 0 {
			return mailRequestError{400, "invalid site"}
		}
		site, err := s.store.Sites().ByID(ctx, id)
		if err != nil {
			return err
		}
		if site.TenantID != item.TenantID {
			return sql.ErrNoRows
		}
		if site.Runtime != "php" && site.Runtime != "node" {
			return mailRequestError{400, "cron requires a PHP or Node runtime"}
		}
		item.SiteID = &id
	}
	if input.Schedule != nil {
		item.Schedule = strings.Trim(*input.Schedule, " \t")
	}
	if input.Timezone != nil {
		item.Timezone = *input.Timezone
	}
	if input.Timeout != nil {
		item.Timeout = *input.Timeout
	}
	if input.Enabled != nil {
		item.Enabled = *input.Enabled
	}
	if input.Command != nil {
		if !cronjobs.ValidCommand(*input.Command) {
			return mailRequestError{400, "command must be a single nonempty line of at most 8192 bytes"}
		}
		envelope, err := s.cfg.JobSecrets.Seal([]byte(*input.Command), cronjobs.CommandAAD(item.TenantID))
		if err != nil {
			return err
		}
		item.Command = envelope
	}
	schedule, err := cronjobs.Parse(item.Schedule, item.Timezone)
	if err != nil {
		return mailRequestError{400, err.Error()}
	}
	if item.Timeout < 1 || item.Timeout > 3600 || item.Command == "" {
		return mailRequestError{400, "a command and a timeout from 1 to 3600 seconds are required"}
	}
	item.NextAt = cronjobs.Next(schedule, now)
	if item.NextAt == 0 {
		return mailRequestError{400, "schedule has no upcoming occurrence"}
	}
	item.UpdatedAt = now.Unix()
	return nil
}

func writeCronError(w http.ResponseWriter, r *http.Request, err error) {
	if errors.Is(err, sql.ErrNoRows) {
		http.NotFound(w, r)
		return
	}
	writeQuotaError(w, err, "cron operation failed")
}
