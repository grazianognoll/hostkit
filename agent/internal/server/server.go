package server

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/emanuele/hostkit/agent/internal/actions"
	"github.com/emanuele/hostkit/agent/internal/mailcow"
)

type Server struct {
	registry        actions.Registry
	executor        *actions.Executor
	sharedToken     [sha256.Size]byte
	tokenConfigured bool
	signatures      *requestVerifier
	metrics         *agentMetrics
	deployments     sync.Map
}

type executeRequest struct {
	Action  string          `json:"action"`
	Tenant  string          `json:"tenant"`
	JobID   int64           `json:"job_id"`
	Payload json.RawMessage `json:"payload"`
}

type executeResponse struct {
	Status string            `json:"status"`
	Output string            `json:"output"`
	Phases []deploymentPhase `json:"phases,omitempty"`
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
		metrics:         newAgentMetrics(),
	}
}

func (s *Server) PrepareHost(ctx context.Context) error {
	if err := s.executor.PrepareHost(ctx); err != nil {
		return err
	}
	if err := s.executor.ReattachSiteDatabaseNetworks(ctx, ""); err != nil {
		slog.Warn("site database network reattachment incomplete", "error", err)
	}
	return nil
}

func configuredMailBackend() actions.MailBackend {
	switch os.Getenv("HOSTKIT_MAIL_BACKEND") {
	case "docker-mailserver":
		value := func(name, fallback string) string {
			if value := os.Getenv(name); value != "" {
				return value
			}
			return fallback
		}
		driver, err := actions.NewDMSBackend(value("HOSTKIT_DMS_CONTAINER", "hostkit-dms"),
			value("HOSTKIT_DMS_CONFIG", "/srv/hostkit-dms/config"), value("HOSTKIT_DMS_DATA", "/srv/hostkit-dms/mail"))
		if err != nil {
			slog.Warn("docker-mailserver configuration invalid", "error", err)
		}
		return driver
	case "", "mailcow":
	default:
		slog.Warn("invalid HOSTKIT_MAIL_BACKEND")
		return nil
	}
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
	mux.HandleFunc("GET /healthz", s.handleHealth)
	mux.HandleFunc("GET /capabilities", s.handleCapabilities)
	mux.HandleFunc("/actions", s.handleActions)
	mux.HandleFunc("/v1/execute", s.handleExecute)
	mux.HandleFunc("POST /v1/deployment", s.handleDeployment)
	mux.HandleFunc("POST /v1/deployment/git", s.handleGitDeployment)
	mux.HandleFunc("POST /v1/deployment/cancel", s.cancelDeployment)
	mux.HandleFunc("POST /v1/ping", s.handlePing)
	mux.HandleFunc("POST /v1/migration/export", s.handleMigrationExport)
	mux.HandleFunc("POST /v1/migration/import", s.handleMigrationImport)
	mux.HandleFunc("POST /v1/migration/manifest", s.handleMigrationManifest)
	mux.HandleFunc("POST /v1/migration/accept-manifest", s.handleMigrationAcceptManifest)
	return mux
}

func (s *Server) handleHealth(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]string{
		"status": "ok", "host_mode": actions.HostMode(), "protocol_version": "2",
		"agent_build": envOrEmpty("HOSTKIT_AGENT_BUILD"), "node_id": os.Getenv("AGENT_NODE_ID"),
	})
}

func (s *Server) handleCapabilities(w http.ResponseWriter, r *http.Request) {
	if !s.isAuthorized(r) {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"host_mode": actions.HostMode(), "protocol_version": "2",
		"agent_build": envOrEmpty("HOSTKIT_AGENT_BUILD"), "arch": envOrEmpty("HOSTKIT_AGENT_ARCH"),
		"allowed_actions": strings.Split(s.registry.String(), ","),
	})
}

func envOrEmpty(name string) string { return os.Getenv(name) }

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
		s.metrics.rejections.WithLabelValues("signature").Inc()
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
		return
	}

	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 8<<20))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid request body"})
		return
	}
	if !s.signatures.verify(r.Header, body) {
		s.metrics.rejections.WithLabelValues("signature").Inc()
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "invalid or replayed request signature"})
		return
	}
	var req executeRequest
	if err := json.Unmarshal(body, &req); err != nil {
		s.writeSigned(w, r, http.StatusBadRequest, map[string]string{"error": "invalid json"})
		return
	}
	if !s.registry.IsAllowed(req.Action) {
		s.metrics.rejections.WithLabelValues("scope").Inc()
		s.writeSigned(w, r, http.StatusForbidden, map[string]string{"error": "action not allowed"})
		return
	}

	if req.Action == actions.ActionSetTenantSuspension || req.Action == actions.ActionTenantDeletionSuspend || req.Action == actions.ActionTenantErase || req.Action == actions.ActionWordPressInstall || actions.IsWordPressUpdateAction(req.Action) || actions.IsWordPressStagingAction(req.Action) {
		var input struct {
			JobID int64 `json:"job_id"`
		}
		if json.Unmarshal(req.Payload, &input) != nil || input.JobID <= 0 || input.JobID != req.JobID {
			s.metrics.rejections.WithLabelValues("scope").Inc()
			s.writeSigned(w, r, http.StatusBadRequest, map[string]string{"error": "invalid scoped job ID"})
			return
		}
	}

	start := time.Now()
	output, err := s.executor.ExecuteContext(r.Context(), req.Action, req.Tenant, req.Payload)
	s.metrics.actions.WithLabelValues(req.Action).Inc()
	s.metrics.duration.WithLabelValues(req.Action).Observe(time.Since(start).Seconds())
	if err != nil {
		s.metrics.failures.WithLabelValues(req.Action).Inc()
		if errors.Is(err, actions.ErrScope) {
			s.metrics.rejections.WithLabelValues("scope").Inc()
		}
		switch req.Action {
		case actions.ActionWordPressSnapshot, actions.ActionWordPressUpdate, actions.ActionWordPressHealth, actions.ActionWordPressRestore, actions.ActionWordPressPreflight, actions.ActionWordPressInstall, actions.ActionCronRun, actions.ActionSiteDeploy, actions.ActionSiteStop, actions.ActionSiteDelete, actions.ActionBackupRun, actions.ActionBackupRestore, actions.ActionSetDiskQuota, actions.ActionSetContainerLimits, actions.ActionDeployTenantStack, actions.ActionSetTenantSuspension, actions.ActionCreateLinuxUser, actions.ActionDeleteLinuxUser, actions.ActionRotateSFTPPassword, actions.ActionSetSFTPPasswordAuth, actions.ActionSyncAuthorizedKeys:
			slog.Warn("tenant host action failed", "action", req.Action, "job_id", req.JobID, "error", err)
		}
		detail := map[string]string{"error": err.Error()}
		var recovery actions.WebRestoreRecoveryError
		if errors.As(err, &recovery) {
			detail["code"] = "web_restore_recovery"
		}
		var staging actions.DatabaseStageError
		if errors.As(err, &staging) {
			detail["code"] = "database_staging"
		}
		s.writeSigned(w, r, http.StatusBadRequest, detail)
		return
	}

	s.writeSigned(w, r, http.StatusOK, executeResponse{
		Status: "ok",
		Output: output,
	})
}

func (s *Server) isAuthorized(r *http.Request) bool {
	if !s.tokenConfigured {
		return false
	}
	digest := sha256.Sum256([]byte(r.Header.Get("X-Agent-Token")))
	if subtle.ConstantTimeCompare(digest[:], s.sharedToken[:]) == 1 {
		return true
	}
	if secondary := os.Getenv("AGENT_SECONDARY_SHARED_TOKEN"); secondary != "" {
		want := sha256.Sum256([]byte(secondary))
		return subtle.ConstantTimeCompare(digest[:], want[:]) == 1
	}
	return false
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func (s *Server) handlePing(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 64))
	if err != nil || string(body) != "hostkit-agent-ping-v1" || !s.isAuthorized(r) || !s.signatures.verify(r.Header, body) {
		s.metrics.rejections.WithLabelValues("signature").Inc()
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
		return
	}
	s.writeSigned(w, r, http.StatusNoContent, nil)
}

func (s *Server) writeSigned(w http.ResponseWriter, r *http.Request, status int, payload any) {
	var body []byte
	if payload != nil {
		var err error
		body, err = json.Marshal(payload)
		if err != nil {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
	}
	mac := hmac.New(sha256.New, s.signatures.responseKey())
	fmt.Fprintf(mac, "hostkit-agent-response-v1\n%s\n%d\n", r.Header.Get("X-Agent-Request-ID"), status)
	mac.Write(body)
	w.Header().Set("X-Agent-Response-Signature", hex.EncodeToString(mac.Sum(nil)))
	w.WriteHeader(status)
	if len(body) != 0 {
		_, _ = w.Write(body)
	}
}
