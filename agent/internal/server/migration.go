package server

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strconv"
	"time"

	"github.com/emanuele/hostkit/agent/internal/actions"
)

type migrationTransferRequest struct {
	Tenant      string `json:"tenant"`
	MigrationID int64  `json:"migration_id"`
	Token       string `json:"token"`
}

func (s *Server) handleMigrationExport(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	if !s.isAuthorized(r) {
		s.metrics.rejections.WithLabelValues("signature").Inc()
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 16<<10))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid request body"})
		return
	}
	if !s.signatures.verify(r.Header, body) {
		s.metrics.rejections.WithLabelValues("signature").Inc()
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "invalid or replayed request signature"})
		return
	}
	var req migrationTransferRequest
	if err := json.Unmarshal(body, &req); err != nil {
		s.writeSigned(w, r, http.StatusBadRequest, map[string]string{"error": "invalid json"})
		return
	}
	if _, err := actions.VerifyTransferToken(migrationSecret(), req.Token, req.Tenant, "export", req.MigrationID, time.Now().UTC()); err != nil {
		s.writeSigned(w, r, http.StatusForbidden, map[string]string{"error": err.Error()})
		return
	}
	path, sum, size, err := s.executor.OpenMigrationBundle(req.Tenant, req.MigrationID)
	if err != nil {
		s.writeSigned(w, r, http.StatusBadRequest, map[string]string{"error": "staged bundle unavailable"})
		return
	}
	file, err := os.Open(path)
	if err != nil {
		s.writeSigned(w, r, http.StatusBadRequest, map[string]string{"error": "staged bundle unavailable"})
		return
	}
	defer file.Close()
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("X-HostKit-Bundle-SHA256", sum)
	w.Header().Set("X-HostKit-Bundle-Bytes", strconv.FormatInt(size, 10))
	mac := hmac.New(sha256.New, s.signatures.responseKey())
	fmt.Fprintf(mac, "hostkit-agent-migration-export-v1\n%s\n%d\n%s\n%d\n", r.Header.Get("X-Agent-Request-ID"), http.StatusOK, sum, size)
	w.Header().Set("X-Agent-Response-Signature", hex.EncodeToString(mac.Sum(nil)))
	w.WriteHeader(http.StatusOK)
	_, _ = io.Copy(w, file)
}

func (s *Server) handleMigrationImport(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	if !s.isAuthorized(r) {
		s.metrics.rejections.WithLabelValues("signature").Inc()
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
		return
	}
	tenant := r.Header.Get("X-HostKit-Tenant")
	migrationID, _ := strconv.ParseInt(r.Header.Get("X-HostKit-Migration-ID"), 10, 64)
	token := r.Header.Get("X-HostKit-Migration-Token")
	declared := r.Header.Get("X-HostKit-Bundle-SHA256")
	size, _ := strconv.ParseInt(r.Header.Get("X-HostKit-Bundle-Bytes"), 10, 64)
	canonical := []byte(tenant + "\n" + r.Header.Get("X-HostKit-Migration-ID") + "\n" + token + "\n" + declared + "\n" + r.Header.Get("X-HostKit-Bundle-Bytes"))
	if !s.signatures.verify(r.Header, canonical) {
		s.metrics.rejections.WithLabelValues("signature").Inc()
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "invalid or replayed request signature"})
		return
	}
	if _, err := actions.VerifyTransferToken(migrationSecret(), token, tenant, "import", migrationID, time.Now().UTC()); err != nil {
		s.writeSigned(w, r, http.StatusForbidden, map[string]string{"error": err.Error()})
		return
	}
	sum, written, err := s.executor.ReceiveMigrationBundle(tenant, migrationID, r.Body, declared, size)
	if err != nil {
		s.writeSigned(w, r, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	s.writeSigned(w, r, http.StatusOK, map[string]any{"status": "ok", "bundle_sha256": sum, "bundle_bytes": written})
}

func (s *Server) handleMigrationManifest(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	if !s.isAuthorized(r) {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 16<<10))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid request body"})
		return
	}
	if !s.signatures.verify(r.Header, body) {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "invalid or replayed request signature"})
		return
	}
	var req migrationTransferRequest
	if err := json.Unmarshal(body, &req); err != nil {
		s.writeSigned(w, r, http.StatusBadRequest, map[string]string{"error": "invalid json"})
		return
	}
	if _, err := actions.PeekTransferToken(migrationSecret(), req.Token, req.Tenant, "export", req.MigrationID, time.Now().UTC()); err != nil {
		s.writeSigned(w, r, http.StatusForbidden, map[string]string{"error": err.Error()})
		return
	}
	manifest, sig, err := s.executor.ReadMigrationManifest(req.Tenant, req.MigrationID)
	if err != nil {
		s.writeSigned(w, r, http.StatusBadRequest, map[string]string{"error": "manifest unavailable"})
		return
	}
	s.writeSigned(w, r, http.StatusOK, map[string]any{
		"status": "ok", "manifest": json.RawMessage(manifest), "signature": string(sig),
	})
}

func (s *Server) handleMigrationAcceptManifest(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	if !s.isAuthorized(r) {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 1<<20))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid request body"})
		return
	}
	if !s.signatures.verify(r.Header, body) {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "invalid or replayed request signature"})
		return
	}
	var req struct {
		Tenant      string          `json:"tenant"`
		MigrationID int64           `json:"migration_id"`
		Token       string          `json:"token"`
		Manifest    json.RawMessage `json:"manifest"`
		Signature   string          `json:"signature"`
	}
	if err := json.Unmarshal(body, &req); err != nil {
		s.writeSigned(w, r, http.StatusBadRequest, map[string]string{"error": "invalid json"})
		return
	}
	if _, err := actions.PeekTransferToken(migrationSecret(), req.Token, req.Tenant, "import", req.MigrationID, time.Now().UTC()); err != nil {
		s.writeSigned(w, r, http.StatusForbidden, map[string]string{"error": err.Error()})
		return
	}
	if err := s.executor.StoreInboundManifest(req.Tenant, req.MigrationID, req.Manifest, []byte(req.Signature)); err != nil {
		s.writeSigned(w, r, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	s.writeSigned(w, r, http.StatusOK, map[string]string{"status": "ok"})
}

func migrationSecret() string {
	if secret := os.Getenv("AGENT_SIGNING_KEY"); secret != "" {
		return secret
	}
	return os.Getenv("AGENT_SHARED_TOKEN")
}
