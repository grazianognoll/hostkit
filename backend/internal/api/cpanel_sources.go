package api

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/emanuele/hostkit/backend/internal/cpanel"
	"github.com/emanuele/hostkit/backend/internal/storage/repository"
)

func recentCPanelAdmin(w http.ResponseWriter, r *http.Request) bool {
	p := principalFromContext(r.Context())
	if !allowCredentialChange(w, p) {
		return false
	}
	if p.Session.CreatedAt.IsZero() || time.Since(p.Session.CreatedAt) >= 10*time.Minute {
		writeJSON(w, 403, map[string]string{"error": "sign in again to manage cPanel credentials or cutover"})
		return false
	}
	return true
}

func (s *Server) handleCPanelSources(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	if r.Method == http.MethodGet {
		sources, err := s.store.CPanelSources().List(ctx)
		if err != nil {
			cpanelRecordError(w, err)
			return
		}
		writeJSON(w, 200, map[string]any{"items": sources})
		return
	}
	if !recentCPanelAdmin(w, r) {
		return
	}
	var input struct {
		repository.CPanelSource
		cpanel.SourceCredentials
		Port *int `json:"port"`
	}
	if decodeJSON(r, min(s.cfg.MaxBodyBytes, 32<<10), &input) != nil {
		writeJSON(w, 400, map[string]string{"error": cpanel.ErrSource.Error()})
		return
	}
	if input.Port != nil {
		if *input.Port == 0 {
			writeJSON(w, 400, map[string]string{"error": cpanel.ErrSource.Error()})
			return
		}
		input.CPanelSource.Port = *input.Port
	}
	source, err := cpanel.NewSource(input.CPanelSource, input.SourceCredentials, s.cfg.JobSecrets)
	if err != nil {
		writeJSON(w, 400, map[string]string{"error": "invalid source settings or encryption key unavailable"})
		return
	}
	p := principalFromContext(ctx)
	err = s.store.WithDatabaseTransaction(ctx, 0, func(ctx context.Context) error {
		if err := s.store.CPanelSources().Create(ctx, source); err != nil {
			return err
		}
		return s.audit(ctx, &p.User, "admin.cpanel.source.create", source.ID, "success", "{}")
	})
	if err != nil {
		cpanelRecordError(w, err)
		return
	}
	writeJSON(w, 201, source)
}

func (s *Server) handleCPanelSourceTest(w http.ResponseWriter, r *http.Request) {
	if !recentCPanelAdmin(w, r) {
		return
	}
	ctx := r.Context()
	source, err := s.store.CPanelSources().ByID(ctx, r.PathValue("source"))
	if err != nil {
		cpanelRecordError(w, err)
		return
	}
	remote, err := cpanel.OpenSource(source, s.cfg.JobSecrets)
	if err != nil {
		cpanelRecordError(w, err)
		return
	}
	defer remote.Close()
	var result any
	if source.Kind == "cpanel" {
		result, err = remote.Backups(ctx)
	} else {
		result, err = remote.Accounts(ctx)
	}
	p := principalFromContext(ctx)
	status := "success"
	if err != nil {
		status = "failed"
	}
	_ = s.audit(ctx, &p.User, "admin.cpanel.source.test", source.ID, status, "{}")
	if err != nil {
		writeJSON(w, 502, map[string]string{"error": cpanel.ErrRemote.Error()})
		return
	}
	writeJSON(w, 200, map[string]any{"items": result})
}

func (s *Server) handleCPanelSourcePulls(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	id := r.PathValue("source")
	if r.Method == http.MethodGet {
		pulls, err := s.store.CPanelSources().Pulls(ctx, id)
		if err != nil {
			cpanelRecordError(w, err)
			return
		}
		writeJSON(w, 200, map[string]any{"items": pulls})
		return
	}
	if !recentCPanelAdmin(w, r) {
		return
	}
	var input struct {
		Accounts   []string `json:"accounts"`
		FilesLater bool     `json:"files_later"`
	}
	if decodeJSON(r, s.cfg.MaxBodyBytes, &input) != nil {
		writeJSON(w, 400, map[string]string{"error": cpanel.ErrSource.Error()})
		return
	}
	source, err := s.store.CPanelSources().ByID(ctx, id)
	if err != nil {
		cpanelRecordError(w, err)
		return
	}
	p := principalFromContext(ctx)
	pulls, err := cpanel.QueuePulls(ctx, s.store, p.User.ID, source, input.Accounts, input.FilesLater)
	if errors.Is(err, cpanel.ErrSource) {
		writeJSON(w, 400, map[string]string{"error": "choose up to 25 unique valid accounts from this source"})
		return
	}
	if err != nil {
		cpanelRecordError(w, err)
		return
	}
	writeJSON(w, 202, map[string]any{"items": pulls})
}

func (s *Server) handleCPanelSourceResume(w http.ResponseWriter, r *http.Request) {
	if !recentCPanelAdmin(w, r) {
		return
	}
	ctx := r.Context()
	id, err := strconv.ParseInt(r.PathValue("job"), 10, 64)
	if err != nil || id < 1 {
		http.NotFound(w, r)
		return
	}
	p := principalFromContext(ctx)
	err = s.store.WithDatabaseTransaction(ctx, 0, func(ctx context.Context) error {
		pull, err := s.store.CPanelSources().Pull(ctx, id)
		if err != nil {
			return err
		}
		if pull.SourceID != r.PathValue("source") || pull.Phase == "starting" ||
			(pull.Detail != nil && *pull.Detail == cpanel.ErrRevoke.Error()) {
			return repository.ErrJobChanged
		}
		job, err := s.store.Jobs().ByID(ctx, id)
		if err != nil {
			return err
		}
		if err := s.store.Jobs().ChangeJob(ctx, job, repository.JobPending, job.Payload); err != nil {
			return err
		}
		return s.audit(ctx, &p.User, "admin.cpanel.source.resume", strconv.FormatInt(id, 10), "success", "{}")
	})
	if err != nil {
		cpanelRecordError(w, err)
		return
	}
	w.WriteHeader(204)
}
