package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"mime/multipart"
	"net/http"
	"os"
	"time"

	"github.com/emanuele/hostkit/backend/internal/cpanel"
	"github.com/emanuele/hostkit/backend/internal/storage/repository"
)

func (s *Server) handleCPanelImports(w http.ResponseWriter, r *http.Request) {
	items, err := s.store.CPanelImports().List(r.Context())
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "could not list cPanel imports"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (s *Server) handleCPanelImport(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("import")
	item, err := s.store.CPanelImports().ByID(r.Context(), id)
	if err != nil {
		cpanelRecordError(w, err)
		return
	}
	var detail *string
	if item.JobID != nil {
		job, err := s.store.Jobs().ByID(r.Context(), *item.JobID)
		if err != nil {
			cpanelRecordError(w, err)
			return
		}
		item.JobStatus, detail = job.Status, job.Error
	}
	var websites map[int64]string
	_ = json.Unmarshal([]byte(item.Websites), &websites)
	var plan cpanel.Plan
	_ = json.Unmarshal(item.Plan, &plan)
	total := len(websites) + 2 + plan.RestoreSteps()
	writeJSON(w, http.StatusOK, struct {
		repository.CPanelImport
		JobDetail *string `json:"job_detail,omitempty"`
		Total     int     `json:"steps,omitempty"`
	}{item, detail, total})
}

func (s *Server) handleCPanelCancel(w http.ResponseWriter, r *http.Request) {
	p := principalFromContext(r.Context())
	if !allowCredentialChange(w, p) {
		return
	}
	root, _, err := cpanel.Config()
	if err != nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": cpanel.ErrStage.Error()})
		return
	}
	id := r.PathValue("import")
	var clean bool
	err = s.store.WithDatabaseTransaction(r.Context(), 0, func(ctx context.Context) error {
		if err := s.store.CPanelImports().Lock(ctx, id); err != nil {
			return err
		}
		item, err := s.store.CPanelImports().ByID(ctx, id)
		if err != nil {
			return err
		}
		clean = item.JobID == nil
		if item.Status == "canceled" {
			return nil
		}
		if item.JobID != nil {
			job, err := s.store.Jobs().ByID(ctx, *item.JobID)
			if err != nil {
				return err
			}
			if err := s.store.Jobs().ChangeJob(ctx, job, repository.JobCanceled, job.Payload); err != nil {
				return err
			}
		}
		return s.store.CPanelImports().Cancel(ctx, id)
	})
	if err != nil {
		cpanelRecordError(w, err)
		return
	}
	if clean {
		if err := cpanel.RemoveStage(root, id); err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "could not remove cPanel archive staging"})
			return
		}
	}
	_ = s.audit(r.Context(), &p.User, "admin.cpanel.cancel", id, "success", "{}")
	w.WriteHeader(http.StatusNoContent)
}

func cpanelRecordError(w http.ResponseWriter, err error) {
	if errors.Is(err, repository.ErrJobChanged) || errors.Is(err, cpanel.ErrConflict) || errors.Is(err, cpanel.ErrWebsites) || errors.Is(err, repository.ErrDatabaseLimit) || errors.Is(err, cpanel.ErrMailLimits) {
		writeJSON(w, http.StatusConflict, map[string]string{"error": err.Error()})
		return
	}
	if errors.Is(err, sql.ErrNoRows) {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "cPanel import not found"})
		return
	}
	writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "could not access cPanel import"})
}

func (s *Server) handleCPanelUpload(w http.ResponseWriter, r *http.Request) {
	p := principalFromContext(r.Context())
	if !allowCredentialChange(w, p) {
		return
	}
	if p.Session.CreatedAt.IsZero() || time.Since(p.Session.CreatedAt) >= 10*time.Minute {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "sign in again before uploading a cPanel backup"})
		return
	}
	_, limits, err := cpanel.Config()
	if err != nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": cpanel.ErrStage.Error()})
		return
	}
	rc := http.NewResponseController(w)
	deadline := time.Now().Add(2 * time.Hour)
	_ = rc.SetReadDeadline(deadline)
	_ = rc.SetWriteDeadline(deadline)
	r.Body = http.MaxBytesReader(w, r.Body, limits.Bytes+(2<<20))
	form, err := r.MultipartReader()
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "upload archive files as multipart form data"})
		return
	}
	item, err := cpanel.Ingest(r.Context(), s.store.CPanelImports(), &p.User.ID, &archiveParts{form: form})
	if err != nil {
		status := http.StatusBadRequest
		switch {
		case errors.Is(err, cpanel.ErrLimit):
			status = http.StatusRequestEntityTooLarge
		case errors.Is(err, cpanel.ErrStage), errors.Is(err, cpanel.ErrStore):
			status = http.StatusServiceUnavailable
		}
		writeJSON(w, status, map[string]string{"error": err.Error()})
		return
	}
	_ = s.audit(r.Context(), &p.User, "admin.cpanel.upload", item.ID, "success", "{}")
	writeJSON(w, http.StatusCreated, item)
}

type archiveParts struct {
	form  *multipart.Reader
	part  *multipart.Part
	count int
}

func (r *archiveParts) Read(buffer []byte) (int, error) {
	for {
		if r.part == nil {
			part, err := r.form.NextRawPart()
			if err != nil {
				var limit *http.MaxBytesError
				if errors.As(err, &limit) {
					return 0, cpanel.ErrLimit
				}
				if err == io.EOF && r.count != 0 {
					return 0, io.EOF
				}
				return 0, cpanel.ErrArchive
			}
			r.count++
			if r.count > 512 {
				return 0, cpanel.ErrLimit
			}
			if part.FormName() != "archive" || part.FileName() == "" || part.Header.Get("Content-Transfer-Encoding") != "" {
				return 0, cpanel.ErrArchive
			}
			r.part = part
		}
		n, err := r.part.Read(buffer)
		if err == io.EOF {
			r.part = nil
			if n == 0 {
				continue
			}
			return n, nil
		}
		if err != nil {
			var limit *http.MaxBytesError
			if errors.As(err, &limit) {
				return n, cpanel.ErrLimit
			}
			return n, cpanel.ErrArchive
		}
		return n, nil
	}
}

func (s *Server) handleCPanelConfirm(w http.ResponseWriter, r *http.Request) {
	p := principalFromContext(r.Context())
	if !allowCredentialChange(w, p) {
		return
	}
	var input struct {
		PlanID  int64 `json:"plan_id"`
		Confirm bool  `json:"confirm_web_only"`
		Restore bool  `json:"confirm_restore_mysql"`
		Mail    bool  `json:"confirm_restore_mail"`
		TLS     bool  `json:"confirm_restore_tls"`
		Cron    bool  `json:"confirm_restore_cron"`
	}
	if decodeJSON(r, s.cfg.MaxBodyBytes, &input) != nil || input.Confirm == (input.Restore || input.Mail || input.TLS || input.Cron) || input.PlanID < 0 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "choose a cPanel import mode"})
		return
	}
	item, err := cpanel.Confirm(r.Context(), s.store, p.User.ID, r.PathValue("import"), input.PlanID, cpanel.ConfirmOptions{MySQL: input.Restore, Mail: input.Mail, TLS: input.TLS, Cron: input.Cron})
	if err != nil {
		cpanelRecordError(w, err)
		return
	}
	setAuditTenant(r.Context(), item.TenantID)
	_ = s.audit(r.Context(), &p.User, "admin.cpanel.confirm", item.ID, "success", "{}")
	writeJSON(w, http.StatusAccepted, item)
}

func (s *Server) handleCPanelResume(w http.ResponseWriter, r *http.Request) {
	p := principalFromContext(r.Context())
	if !allowCredentialChange(w, p) {
		return
	}
	item, err := s.store.CPanelImports().ByID(r.Context(), r.PathValue("import"))
	if err == nil {
		if item.Status != "queued" || item.JobID == nil {
			err = repository.ErrJobChanged
		} else {
			var job repository.Job
			job, err = s.store.Jobs().ByID(r.Context(), *item.JobID)
			if err == nil {
				err = s.store.Jobs().ChangeJob(r.Context(), job, repository.JobPending, job.Payload)
			}
		}
	}
	if err != nil {
		cpanelRecordError(w, err)
		return
	}
	setAuditTenant(r.Context(), item.TenantID)
	_ = s.audit(r.Context(), &p.User, "admin.cpanel.resume", item.ID, "success", "{}")
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleCPanelPull(w http.ResponseWriter, r *http.Request) {
	p := principalFromContext(r.Context())
	if !allowCredentialChange(w, p) {
		return
	}
	if p.Session.CreatedAt.IsZero() || time.Since(p.Session.CreatedAt) >= 10*time.Minute {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "sign in again before pulling a cPanel backup"})
		return
	}
	source := os.Getenv("HOSTKIT_CPANEL_SSH_SOURCE")
	if source == "" {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "no cPanel SSH source is configured"})
		return
	}
	var input struct {
		Account string `json:"account"`
	}
	if decodeJSON(r, s.cfg.MaxBodyBytes, &input) != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid cPanel account"})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Hour)
	defer cancel()
	deadline, _ := ctx.Deadline()
	_ = http.NewResponseController(w).SetWriteDeadline(deadline)
	var item repository.CPanelImport
	err := cpanel.PullSSH(ctx, cpanel.OpenSSH{}, source, input.Account, func(data io.Reader) error {
		var err error
		item, err = cpanel.Ingest(ctx, s.store.CPanelImports(), &p.User.ID, data)
		return err
	})
	if err != nil {
		switch {
		case errors.Is(err, cpanel.ErrArchive):
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		case errors.Is(err, cpanel.ErrLimit):
			writeJSON(w, http.StatusRequestEntityTooLarge, map[string]string{"error": err.Error()})
		default:
			writeJSON(w, http.StatusBadGateway, map[string]string{"error": "could not stage the cPanel SSH backup"})
		}
		return
	}
	_ = s.audit(r.Context(), &p.User, "admin.cpanel.pull", item.ID, "success", "{}")
	writeJSON(w, http.StatusCreated, item)
}
