package api

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/emanuele/hostkit/backend/internal/jobs"
	"github.com/emanuele/hostkit/backend/internal/storage/repository"
)

type siteEnvironmentView struct {
	Name        string    `json:"name"`
	Secret      bool      `json:"secret"`
	UpdatedAt   time.Time `json:"updated_at"`
	Fingerprint string    `json:"fingerprint"`
	Value       *string   `json:"value,omitempty"`
}

func (s *Server) handleSiteEnvironment(w http.ResponseWriter, r *http.Request) {
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	name := r.PathValue("name")
	s.siteEnvironment(w, r, id, name)
}

func (s *Server) siteEnvironment(w http.ResponseWriter, r *http.Request, id int64, name string) {
	ctx := r.Context()
	user := principalFromContext(ctx).User
	if user.TenantID == nil {
		http.NotFound(w, r)
		return
	}
	tenantID := *user.TenantID
	repo := s.store.SiteEnvironment()
	owned := func(ctx context.Context) bool {
		site, err := s.store.Sites().ByID(ctx, id)
		return err == nil && site.TenantID == tenantID
	}
	if !owned(ctx) || (name != "" && !jobs.ValidSiteEnvName(name)) {
		http.NotFound(w, r)
		return
	}
	if r.Method == http.MethodGet {
		entries, err := repo.List(ctx, tenantID, id)
		if err != nil {
			w.WriteHeader(500)
			return
		}
		views := make([]siteEnvironmentView, 0, len(entries))
		for _, entry := range entries {
			if name != "" && entry.Name != name {
				continue
			}
			view := siteEnvironmentView{Name: entry.Name, Secret: entry.Secret, UpdatedAt: time.Unix(entry.UpdatedAt, 0).UTC(),
				Fingerprint: fmt.Sprintf("%x", sha256.Sum256([]byte(entry.Envelope)))[:12]}
			if !entry.Secret {
				value, err := s.cfg.JobSecrets.Open(entry.Envelope, jobs.SiteEnvAAD(tenantID, id, entry.Name, false))
				if err != nil {
					w.WriteHeader(500)
					return
				}
				text := string(value)
				view.Value = &text
			}
			views = append(views, view)
		}
		if name != "" {
			if len(views) == 0 {
				http.NotFound(w, r)
				return
			}
			writeJSON(w, 200, views[0])
		} else {
			writeJSON(w, 200, map[string]any{"entries": views})
		}
		return
	}

	var input struct {
		Name   string  `json:"name"`
		Secret bool    `json:"secret"`
		Value  *string `json:"value"`
	}
	remove := r.Method == http.MethodDelete
	if !remove {
		if err := decodeJSON(r, s.cfg.MaxBodyBytes, &input); err != nil || input.Value == nil || !jobs.ValidSiteEnvValue(*input.Value) {
			writeJSON(w, 400, map[string]string{"error": "invalid environment value"})
			return
		}
	}
	if r.Method == http.MethodPost {
		name = input.Name
	}
	if !jobs.ValidSiteEnvName(name) || (r.Method == http.MethodPatch && input.Name != "") {
		writeJSON(w, 400, map[string]string{"error": "invalid environment name"})
		return
	}
	var job repository.Job
	err := s.store.WithDatabaseTransaction(ctx, tenantID, func(ctx context.Context) error {
		if !owned(ctx) {
			return sql.ErrNoRows
		}
		entries, err := repo.List(ctx, tenantID, id)
		if err != nil {
			return err
		}
		exists := false
		for _, entry := range entries {
			exists = exists || entry.Name == name
		}
		if r.Method == http.MethodPost {
			if exists {
				return mailRequestError{409, "environment variable already exists"}
			}
			if len(entries) >= 100 {
				return withQuota(409, "site environment limit reached", 100, int64(len(entries)))
			}
		} else if !exists {
			return sql.ErrNoRows
		}
		if remove {
			err = repo.Delete(ctx, tenantID, id, name)
		} else {
			envelope, sealErr := s.cfg.JobSecrets.Seal([]byte(*input.Value), jobs.SiteEnvAAD(tenantID, id, name, input.Secret))
			if sealErr != nil {
				return sealErr
			}
			err = repo.Put(ctx, tenantID, id, repository.SiteEnvironment{Name: name, Envelope: envelope, Secret: input.Secret, UpdatedAt: time.Now().Unix()})
		}
		if err != nil {
			return err
		}
		job, err = s.enqueueAgentActionJob(ctx, user, jobs.SiteApplyEnvironment, &tenantID, map[string]any{"site_id": id})
		return err
	})
	var failure mailRequestError
	switch {
	case errors.Is(err, sql.ErrNoRows):
		http.NotFound(w, r)
	case errors.As(err, &failure):
		writeJSON(w, failure.code, map[string]string{"error": failure.message})
	case err != nil:
		writeQuotaError(w, err, "could not save site environment")
	default:
		_ = s.audit(ctx, &user, "me.sites.environment."+strings.ToLower(r.Method), fmt.Sprintf("site:%d", id), "success", fmt.Sprintf(`{"job_id":%d}`, job.ID))
		writeJSON(w, 202, map[string]any{"name": name, "job_id": job.ID})
	}
}
