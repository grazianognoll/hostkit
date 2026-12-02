package api

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"strings"

	"github.com/emanuele/hostkit/backend/internal/jobs"
	"github.com/emanuele/hostkit/backend/internal/storage/repository"
)

type idempotencyKeyContext struct{}

var validIdempotencyKey = regexp.MustCompile("^[A-Za-z0-9_.:-]{1,128}$")

func jobIdempotencyContext(ctx context.Context, user, tenant int64, action, key string) context.Context {
	scope, _ := json.Marshal([]any{"admin", user, tenant, action, key})
	digest := sha256.Sum256(scope)
	return context.WithValue(ctx, idempotencyKeyContext{}, hex.EncodeToString(digest[:]))
}

func (s *Server) changeAdminJob(w http.ResponseWriter, r *http.Request, id int64, operation string) {
	job, err := s.store.Jobs().ByID(r.Context(), id)
	if errors.Is(err, sql.ErrNoRows) {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "job not found"})
		return
	}
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "load job failed"})
		return
	}
	setAuditTenant(r.Context(), job.TenantID)
	redacted := jobs.RedactJob(job)
	var payload jobs.JobPayload
	err = json.Unmarshal([]byte(job.Payload), &payload)
	status := repository.JobCanceled
	// Resource lifecycle jobs must use their dedicated API so desired state and
	// the queue can be changed together.
	allowed := err == nil && job.Type == "agent_action" && payload.Database == nil && jobs.ManualJobAction(payload.Action)
	if operation == "retry" {
		if job.TenantID != nil {
			tenant, err := s.store.Tenants().ByID(r.Context(), *job.TenantID)
			allowed = allowed && err == nil && !repository.TenantDeleting(tenant.Status)
		}
		status = repository.JobPending
		allowed = allowed && !payload.SealedSecrets
	}
	if !allowed {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "job requires its dedicated resource workflow"})
		return
	}
	err = s.store.Jobs().ChangeJob(r.Context(), job, status, redacted.Payload)
	if errors.Is(err, repository.ErrJobChanged) {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "job state does not allow this change"})
		return
	}
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "job update failed"})
		return
	}
	p := principalFromContext(r.Context())
	_ = s.audit(r.Context(), &p.User, "jobs."+operation, "job:"+strconv.FormatInt(id, 10), "success", "{}")
	w.WriteHeader(http.StatusNoContent)
}

func adminJobPath(path string) (int64, string, error) {
	id, operation, _ := strings.Cut(strings.TrimSuffix(strings.TrimPrefix(path, "/api/admin/jobs/"), "/"), "/")
	if operation != "" && operation != "retry" && operation != "cancel" {
		return 0, "", fmt.Errorf("invalid job operation")
	}
	n, err := strconv.ParseInt(id, 10, 64)
	if err != nil || n < 1 {
		return 0, "", fmt.Errorf("invalid job id")
	}
	return n, operation, nil
}
