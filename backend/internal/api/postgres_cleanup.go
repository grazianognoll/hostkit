package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"time"

	"github.com/emanuele/hostkit/backend/internal/agentclient"
	"github.com/emanuele/hostkit/backend/internal/jobs"
	"github.com/emanuele/hostkit/backend/internal/storage/repository"
)

const defaultCleanupMinutes = 30

type cleanupError struct {
	status  int
	message string
}

func (e cleanupError) Error() string { return e.message }

type cleanupState struct {
	Window         *repository.CleanupWindow `json:"window"`
	RemainingOpens int                       `json:"remaining_opens"`
}

type cleanupOperation struct {
	Operation string `json:"operation"`
	Schema    string `json:"schema,omitempty"`
	Table     string `json:"table,omitempty"`
	Cascade   bool   `json:"cascade,omitempty"`
	Full      bool   `json:"full,omitempty"`
}

func (s *Server) ConfigurePostgresCleanup(worker *jobs.Worker) {
	s.cleanupWorker = worker
}

func writeCleanupError(w http.ResponseWriter, err error) {
	var failure cleanupError
	if errors.As(err, &failure) {
		writeJSON(w, failure.status, map[string]string{"error": failure.message})
		return
	}
	if errors.Is(err, sql.ErrNoRows) {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "PostgreSQL database not found"})
		return
	}
	slog.Error("PostgreSQL cleanup request failed", "error", err)
	writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "could not complete PostgreSQL cleanup request"})
}

func (s *Server) withCleanupDatabase(r *http.Request, operation *cleanupOperation, fn func(context.Context, repository.ManagedDatabase, repository.Tenant, Principal) error) error {
	id, err := strconv.ParseInt(r.URL.Query().Get("database_id"), 10, 64)
	if err != nil || id < 1 {
		return cleanupError{http.StatusBadRequest, "invalid database ID"}
	}
	p := principalFromContext(r.Context())
	authorized := func(db repository.ManagedDatabase) bool {
		return db.Engine == "postgres" && (p.User.Role == repository.RoleAdmin ||
			p.User.Role == repository.RoleClient && p.User.TenantID != nil && *p.User.TenantID == db.TenantID)
	}
	db, err := s.store.ManagedDatabases().ByID(r.Context(), id)
	if err != nil {
		return err
	}
	if !authorized(db) {
		return sql.ErrNoRows
	}
	// Finish recording the result even if the browser disconnects.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 28*time.Second)
	defer cancel()
	if operation != nil {
		// Commit the intent before dispatching so a crash or a failed panel
		// commit cannot erase the only audit record for a customer DB change.
		metadata, err := json.Marshal(operation)
		if err != nil {
			return err
		}
		actor := p.User
		actor.TenantID = &db.TenantID
		if err := s.audit(ctx, &actor, "database.cleanup."+operation.Operation,
			fmt.Sprintf("database:%d", db.ID), "attempt", string(metadata)); err != nil {
			return err
		}
	}
	return s.store.WithDatabaseTransaction(ctx, db.TenantID, func(ctx context.Context) error {
		current, err := s.store.ManagedDatabases().ByID(ctx, id)
		if err != nil {
			return err
		}
		if current.TenantID != db.TenantID || !authorized(current) {
			return sql.ErrNoRows
		}
		tenant, err := s.store.Tenants().ByID(ctx, current.TenantID)
		if err != nil {
			return err
		}
		p.User.TenantID = &tenant.ID
		return fn(ctx, current, tenant, p)
	})
}

func (s *Server) activeCleanupWindow(ctx context.Context, db repository.ManagedDatabase, now time.Time) (*repository.CleanupWindow, error) {
	window, err := s.store.PostgresCleanup().ActiveWindow(ctx, db.TenantID, db.ID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if !now.Before(window.ExpiresAt) {
		return nil, repository.CloseCleanupWindow(ctx, s.store, window, now, repository.CleanupExpired)
	}
	return &window, nil
}

func (s *Server) handlePostgresCleanup(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet, http.MethodPost, http.MethodDelete:
	default:
		w.Header().Set("Allow", "GET, POST, DELETE")
		writeCleanupError(w, cleanupError{http.StatusMethodNotAllowed, "method not allowed"})
		return
	}
	var input struct {
		DurationMinutes *int `json:"duration_minutes"`
	}
	if r.Method == http.MethodPost && r.ContentLength != 0 {
		if err := decodeJSON(r, 1024, &input); err != nil {
			writeCleanupError(w, cleanupError{http.StatusBadRequest, "invalid cleanup window request"})
			return
		}
	}
	var response cleanupState
	var denied error
	err := s.withCleanupDatabase(r, nil, func(ctx context.Context, db repository.ManagedDatabase, tenant repository.Tenant, p Principal) error {
		now := time.Now().UTC().Truncate(time.Microsecond)
		window, err := s.activeCleanupWindow(ctx, db, now)
		if err != nil {
			return err
		}
		response.Window = window
		count, err := s.store.PostgresCleanup().CountCustomerOpens(ctx, tenant.ID, now.Add(-s.cfg.PostgresCleanupPeriod))
		if err != nil {
			return err
		}
		response.RemainingOpens = max(0, s.cfg.PostgresCleanupMaxOpens-count)
		switch r.Method {
		case http.MethodPost:
			if db.Status != "over_quota" || db.LastError != "" || tenant.Status != "active" || window != nil {
				denied = cleanupError{http.StatusConflict, "database is unavailable for a new cleanup window"}
				return nil
			}
			admin := p.User.Role == repository.RoleAdmin
			minutes := defaultCleanupMinutes
			if input.DurationMinutes != nil {
				if !admin || *input.DurationMinutes < 1 || *input.DurationMinutes > 240 {
					denied = cleanupError{http.StatusBadRequest, "only admins can choose a cleanup duration of 1 to 240 minutes"}
					return nil
				}
				minutes = *input.DurationMinutes
			}
			if !admin && response.RemainingOpens == 0 {
				denied = cleanupError{http.StatusTooManyRequests, "customer cleanup open limit reached"}
				return nil
			}
			openedBy := p.User.ID
			if p.Session.Impersonate {
				openedBy = p.Session.ImpersonatorID
			}
			opened := repository.CleanupWindow{
				DatabaseID: db.ID, TenantID: tenant.ID, OpenedBy: openedBy,
				OpenedAt: now, ExpiresAt: now.Add(time.Duration(minutes) * time.Minute),
			}
			if err := s.store.PostgresCleanup().OpenWindow(ctx, opened, !admin); err != nil {
				return err
			}
			response.Window = &opened
			if !admin {
				response.RemainingOpens--
			}
			return s.audit(ctx, &p.User, "database.cleanup.open", opened.AuditTarget(), "success", opened.AuditMetadata())
		case http.MethodDelete:
			if window == nil {
				return nil
			}
			reason := repository.CleanupClosedByUser
			if p.User.Role == repository.RoleAdmin || p.Session.Impersonate {
				reason = repository.CleanupClosedByAdmin
			}
			closed, err := s.store.PostgresCleanup().CloseWindow(ctx, *window, now, reason)
			if err != nil || !closed {
				return err
			}
			window.ClosedAt, window.ClosedReason = &now, reason
			response.Window = nil
			return s.audit(ctx, &p.User, "database.cleanup.close", window.AuditTarget(), "success", window.AuditMetadata())
		}
		return nil
	})
	if err = errors.Join(err, denied); err != nil {
		writeCleanupError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, response)
}

func (op cleanupOperation) valid() bool {
	hasTable := op.Schema != "" && op.Table != ""
	if (op.Schema != "" || op.Table != "") && !hasTable || op.Cascade && op.Operation != "truncate" || op.Full && op.Operation != "vacuum" {
		return false
	}
	switch op.Operation {
	case "list":
		return !hasTable
	case "drop", "truncate":
		return hasTable
	case "vacuum":
		return true
	}
	return false
}

func (s *Server) handlePostgresCleanupOperation(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", "POST")
		writeCleanupError(w, cleanupError{http.StatusMethodNotAllowed, "method not allowed"})
		return
	}
	var op cleanupOperation
	if err := decodeJSON(r, 4096, &op); err != nil || !op.valid() {
		writeCleanupError(w, cleanupError{http.StatusBadRequest, "invalid cleanup operation"})
		return
	}
	var output json.RawMessage
	var denied error
	err := s.withCleanupDatabase(r, &op, func(ctx context.Context, db repository.ManagedDatabase, tenant repository.Tenant, p Principal) error {
		window, err := s.activeCleanupWindow(ctx, db, time.Now().UTC())
		if err != nil {
			return err
		}
		if window == nil || db.Status != "over_quota" || tenant.Status != "active" {
			denied = cleanupError{http.StatusConflict, "cleanup window is unavailable"}
			return nil
		}
		client, err := agentclient.ForTenant(ctx, s.store, s.cfg.AgentClient, tenant)
		if err != nil {
			denied = cleanupError{http.StatusBadGateway, "tenant agent is unavailable"}
		}
		users, err := s.store.ManagedDatabaseUsers().ListByTenantID(ctx, tenant.ID)
		if err != nil {
			return err
		}
		roles := []string{}
		for _, user := range users {
			if user.Engine == "postgres" && user.TenantID == tenant.ID {
				roles = append(roles, user.Username)
			}
		}
		payload, err := json.Marshal(struct {
			cleanupOperation
			Database  string    `json:"db_name"`
			Roles     []string  `json:"roles"`
			ExpiresAt time.Time `json:"expires_at"`
		}{op, db.DBName, roles, window.ExpiresAt})
		if err != nil {
			return err
		}
		var result struct {
			Bytes *int64 `json:"usage_bytes"`
		}
		if denied == nil {
			callCtx, cancel := context.WithTimeout(ctx, 23*time.Second)
			response, callErr := client.Execute(callCtx, agentclient.ExecuteRequest{
				Action: "postgres_cleanup", Tenant: tenant.SystemID, Payload: payload,
			})
			cancel()
			if callErr != nil || response.Status != "ok" || json.Unmarshal([]byte(response.Output), &result) != nil ||
				result.Bytes == nil || *result.Bytes < 0 {
				denied = cleanupError{http.StatusBadGateway, "cleanup operation failed or completion could not be confirmed"}
			} else {
				output = json.RawMessage(response.Output)
			}
		}
		outcome := "success"
		if denied != nil {
			outcome = "failure"
		}
		metadata, err := json.Marshal(struct {
			cleanupOperation
			WindowOpenedAt time.Time `json:"window_opened_at"`
			Bytes          *int64    `json:"usage_bytes,omitempty"`
		}{op, window.OpenedAt, result.Bytes})
		if err != nil {
			return err
		}
		if err := s.audit(ctx, &p.User, "database.cleanup."+op.Operation, window.AuditTarget(), outcome, string(metadata)); err != nil {
			return err
		}
		if denied == nil {
			quotaCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
			defer cancel()
			if err := s.cleanupWorker.ApplyPostgresCleanupUsage(quotaCtx, client, tenant, &db, *result.Bytes); err != nil {
				slog.Warn("reconcile database quota after cleanup", "database_id", db.ID, "error", err)
			}
		}
		return nil
	})
	if err = errors.Join(err, denied); err != nil {
		writeCleanupError(w, err)
		return
	}
	if len(output) == 0 {
		writeCleanupError(w, fmt.Errorf("missing cleanup response"))
		return
	}
	writeJSON(w, http.StatusOK, output)
}
