package server

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"sync"
	"time"

	"github.com/emanuele/hostkit/agent/internal/actions"
)

// The signed metadata binds the tenant and job to the artifact digest. Verify
// it before reading any upload bytes and before exposing files to the executor.
func (s *Server) handleDeployment(w http.ResponseWriter, r *http.Request) {
	raw, err := base64.RawURLEncoding.DecodeString(r.Header.Get("X-Agent-Deployment"))
	if !s.isAuthorized(r) || err != nil || len(raw) > 2048 || !s.signatures.verify(r.Header, raw) {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "invalid signature"})
		return
	}
	var req struct {
		executeRequest
		SHA256 string `json:"sha256"`
	}
	if json.Unmarshal(raw, &req) != nil || req.Action != actions.ActionDeployRelease || req.JobID <= 0 {
		s.writeSigned(w, r, http.StatusBadRequest, map[string]string{"error": "invalid deployment metadata"})
		return
	}
	digest, err := hex.DecodeString(req.SHA256)
	limit := actions.DeploymentUploadLimit()
	if err != nil || len(digest) != sha256.Size || limit == 0 || r.ContentLength > limit {
		s.writeSigned(w, r, http.StatusBadRequest, map[string]string{"error": "invalid deployment artifact"})
		return
	}
	s.runDeployment(w, r, req.executeRequest, func(ctx context.Context) (*os.File, int) {
		_ = http.NewResponseController(w).SetReadDeadline(time.Now().Add(5 * time.Minute))
		artifact, err := os.CreateTemp("", "hostkit-deploy-*")
		if err != nil {
			return nil, http.StatusServiceUnavailable
		}
		defer os.Remove(artifact.Name())
		hash := sha256.New()
		n, err := io.Copy(io.MultiWriter(artifact, hash), deploymentReader{ctx, http.MaxBytesReader(w, r.Body, limit)})
		if err != nil || n == 0 || !hmac.Equal(hash.Sum(nil), digest) {
			artifact.Close()
			return nil, http.StatusBadRequest
		}
		return artifact, http.StatusOK
	})
}

func (s *Server) handleGitDeployment(w http.ResponseWriter, r *http.Request) {
	if !s.isAuthorized(r) {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "invalid signature"})
		return
	}
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 24<<10))
	if err != nil || !s.signatures.verify(r.Header, raw) {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "invalid signature"})
		return
	}
	var req executeRequest
	if json.Unmarshal(raw, &req) != nil || req.Action != actions.ActionDeployRelease || req.JobID <= 0 {
		s.writeSigned(w, r, http.StatusBadRequest, map[string]string{"error": "invalid deployment metadata"})
		return
	}
	s.runDeployment(w, r, req, func(context.Context) (*os.File, int) { return nil, http.StatusOK })
}

func (s *Server) runDeployment(w http.ResponseWriter, r *http.Request, req executeRequest, load func(context.Context) (*os.File, int)) {
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	state := &agentDeployment{cancel: cancel}
	key := deploymentKey{req.Tenant, req.JobID}
	if _, loaded := s.deployments.LoadOrStore(key, state); loaded {
		s.writeSigned(w, r, http.StatusConflict, map[string]string{"error": "deployment already running"})
		return
	}
	defer s.deployments.Delete(key)
	artifact, loadStatus := load(ctx)
	if artifact != nil {
		defer artifact.Close()
	}
	if state.wasCanceled() {
		s.writeSigned(w, r, http.StatusOK, executeResponse{Status: "canceled"})
		return
	}
	if loadStatus != http.StatusOK {
		message := "invalid deployment artifact"
		if loadStatus == http.StatusServiceUnavailable {
			message = "artifact staging unavailable"
		}
		s.writeSigned(w, r, loadStatus, map[string]string{"error": message})
		return
	}
	phases := []deploymentPhase{}
	progress := func(name string) { phases = append(phases, deploymentPhase{Name: name, At: time.Now().UnixMilli()}) }
	output, err := s.executor.ExecuteDeployment(ctx, req.Tenant, req.Payload, artifact, func() bool { return state.commit(ctx) }, progress)
	status := "ok"
	switch {
	case state.finish():
		status = "canceled"
	case err != nil:
		status = "failed"
	}
	s.writeSigned(w, r, http.StatusOK, executeResponse{Status: status, Output: output, Phases: phases})
}

type deploymentPhase struct {
	Name string `json:"name"`
	At   int64  `json:"at_unix_ms"`
}

type deploymentKey struct {
	tenant string
	job    int64
}

type agentDeployment struct {
	mu        sync.Mutex
	cancel    context.CancelFunc
	canceled  bool
	committed bool
}

func (d *agentDeployment) commit(ctx context.Context) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.canceled || ctx.Err() != nil {
		return false
	}
	d.committed = true
	return true
}

func (d *agentDeployment) wasCanceled() bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.canceled
}

func (d *agentDeployment) requestCancel() bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.committed {
		return false
	}
	d.canceled = true
	d.cancel()
	return true
}

type deploymentReader struct {
	ctx    context.Context
	reader io.Reader
}

func (r deploymentReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.reader.Read(p)
}

func (s *Server) cancelDeployment(w http.ResponseWriter, r *http.Request) {
	if !s.isAuthorized(r) {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "invalid signature"})
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 2048))
	if err != nil || !s.signatures.verify(r.Header, body) {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "invalid signature"})
		return
	}
	var req executeRequest
	if json.Unmarshal(body, &req) != nil || req.Action != "cancel_deploy_release" || req.JobID <= 0 {
		s.writeSigned(w, r, http.StatusBadRequest, map[string]string{"error": "invalid deployment cancellation"})
		return
	}
	active, ok := s.deployments.Load(deploymentKey{req.Tenant, req.JobID})
	if !ok || !active.(*agentDeployment).requestCancel() {
		s.writeSigned(w, r, http.StatusConflict, map[string]string{"error": "deployment cannot be canceled"})
		return
	}
	s.writeSigned(w, r, http.StatusOK, executeResponse{Status: "canceling"})
}

func (d *agentDeployment) finish() bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.committed = true
	return d.canceled
}
