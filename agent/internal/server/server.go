package server

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"strings"

	"github.com/emanuele/hostkit/agent/internal/actions"
	"github.com/emanuele/hostkit/agent/internal/mailcow"
)

type Server struct {
	registry        actions.Registry
	executor        *actions.Executor
	sharedToken     [sha256.Size]byte
	tokenConfigured bool
	signatures      *requestVerifier
}

type executeRequest struct {
	Action  string          `json:"action"`
	Tenant  string          `json:"tenant"`
	JobID   int64           `json:"job_id"`
	Payload json.RawMessage `json:"payload"`
}

type executeResponse struct {
	Status string `json:"status"`
	Output string `json:"output"`
}

func New(registry actions.Registry, sharedToken string) *Server {
	clientsRoot := os.Getenv("CLIENTS_ROOT")
	if clientsRoot == "" {
		clientsRoot = "./tmp/clients"
	}
	mc := configuredMailBackend()
	return &Server{
		registry:        registry,
		executor:        actions.NewExecutor(registry, clientsRoot, mc),
		sharedToken:     sha256.Sum256([]byte(sharedToken)),
		tokenConfigured: sharedToken != "",
		signatures:      newRequestVerifier(sharedToken),
	}
}

func configuredMailBackend() actions.MailBackend {
	raw := os.Getenv("MAILCOW_URL")
	legacy := raw == ""
	if legacy {
		raw = os.Getenv("MAILCOW_API_URL")
	}
	key := os.Getenv("MAILCOW_API_KEY")
	if raw == "" || key == "" {
		return nil
	}
	endpoint, err := url.Parse(raw)
	if err != nil || endpoint.Scheme != "https" || endpoint.Hostname() == "" ||
		endpoint.User != nil || endpoint.RawQuery != "" || endpoint.ForceQuery || endpoint.Fragment != "" {
		slog.Warn("Mailcow API requires an HTTPS URL without credentials, query or fragment")
		return nil
	}
	endpoint.Path = strings.TrimRight(endpoint.Path, "/")
	if !legacy && !strings.HasSuffix(endpoint.Path, "/api/v1") {
		endpoint.Path += "/api/v1"
	}
	return mailcow.NewClient(endpoint.String(), key)
}

func (s *Server) CheckBackupTools(ctx context.Context) error { return s.executor.CheckBackupTools(ctx) }

func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", s.handleHealth)
	mux.HandleFunc("/actions", s.handleActions)
	mux.HandleFunc("/v1/execute", s.handleExecute)
	return mux
}

func (s *Server) handleHealth(w http.ResponseWriter, _ *http.Request) {
	clientsRoot := os.Getenv("CLIENTS_ROOT")
	if clientsRoot == "" {
		clientsRoot = "./tmp/clients"
	}
	if err := os.MkdirAll(clientsRoot, 0o755); err != nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"status": "unhealthy", "clients_root": "not writable"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": "ok", "clients_root": "ok"})
}

func (s *Server) handleActions(w http.ResponseWriter, r *http.Request) {
	if !s.isAuthorized(r) {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"allowed_actions": strings.Split(s.registry.String(), ",")})
}

func (s *Server) handleExecute(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	if !s.isAuthorized(r) {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
		return
	}

	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 2<<20))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid request body"})
		return
	}
	if !s.signatures.verify(r.Header, body) {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "invalid or replayed request signature"})
		return
	}
	var req executeRequest
	if err := json.Unmarshal(body, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid json"})
		return
	}
	if !s.registry.IsAllowed(req.Action) {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "action not allowed"})
		return
	}

	if req.Action == actions.ActionSetTenantSuspension {
		var input struct {
			JobID int64 `json:"job_id"`
		}
		if json.Unmarshal(req.Payload, &input) != nil || input.JobID <= 0 || input.JobID != req.JobID {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid suspension job ID"})
			return
		}
	}

	output, err := s.executor.ExecuteContext(r.Context(), req.Action, req.Tenant, req.Payload)
	if err != nil {
		switch req.Action {
		case actions.ActionBackupRun, actions.ActionBackupRestore, actions.ActionSetDiskQuota, actions.ActionSetContainerLimits, actions.ActionDeployTenantStack, actions.ActionSetTenantSuspension, actions.ActionCreateLinuxUser, actions.ActionDeleteLinuxUser, actions.ActionRotateSFTPPassword, actions.ActionSetSFTPPasswordAuth, actions.ActionSyncAuthorizedKeys:
			slog.Warn("tenant host action failed", "action", req.Action, "job_id", req.JobID, "error", err)
		}
		detail := map[string]string{"error": err.Error()}
		var recovery actions.WebRestoreRecoveryError
		if errors.As(err, &recovery) {
			detail["code"] = "web_restore_recovery"
		}
		writeJSON(w, http.StatusBadRequest, detail)
		return
	}

	writeJSON(w, http.StatusOK, executeResponse{
		Status: "ok",
		Output: output,
	})
}

func (s *Server) isAuthorized(r *http.Request) bool {
	digest := sha256.Sum256([]byte(r.Header.Get("X-Agent-Token")))
	return subtle.ConstantTimeCompare(digest[:], s.sharedToken[:]) == 1 && s.tokenConfigured
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}
