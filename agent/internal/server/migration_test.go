package server

import (
	"bytes"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/emanuele/hostkit/agent/internal/actions"
)

func TestMigrationTransferRejectsForgedAndExpiredTokens(t *testing.T) {
	root := t.TempDir()
	t.Setenv("CLIENTS_ROOT", root)
	t.Setenv("AGENT_SIGNING_KEY", "independent-signing-key")
	handler := New(actions.NewRegistry(), "shared-token").Handler()

	body, _ := json.Marshal(map[string]any{"tenant": "t0000000000000001", "migration_id": 1, "token": "forged.token"})
	req := signedAgentRequest(t, http.MethodPost, "/v1/migration/export", body, "shared-token", "independent-signing-key")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden && rec.Code != http.StatusUnauthorized && rec.Code != http.StatusBadRequest {
		t.Fatalf("forged token status %d body %s", rec.Code, rec.Body.String())
	}

	expired, err := actions.IssueTransferToken("independent-signing-key", actions.TransferClaims{
		MigrationID: 1, Tenant: "t0000000000000001", SourceNode: 1, TargetNode: 2, Direction: "export",
		Expires: time.Now().UTC().Add(-time.Minute), Nonce: "cccccccccccccccccccccccccccccccc",
	})
	if err != nil {
		t.Fatal(err)
	}
	body, _ = json.Marshal(map[string]any{"tenant": "t0000000000000001", "migration_id": 1, "token": expired})
	req = signedAgentRequest(t, http.MethodPost, "/v1/migration/export", body, "shared-token", "independent-signing-key")
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expired token status %d body %s", rec.Code, rec.Body.String())
	}
}

func TestTwoNodeMigrationTransferHTTP(t *testing.T) {
	t.Setenv("AGENT_SIGNING_KEY", "independent-signing-key")
	sourceRoot, targetRoot := t.TempDir(), t.TempDir()
	tenant := "t0000000000000001"
	if err := os.MkdirAll(filepath.Join(sourceRoot, tenant, "public"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sourceRoot, tenant, "public", "index.html"), []byte("node-a"), 0o600); err != nil {
		t.Fatal(err)
	}

	t.Setenv("CLIENTS_ROOT", sourceRoot)
	source := New(actions.NewRegistry(), "shared-token")
	payload, _ := json.Marshal(map[string]any{
		"action": "tenant_migration_stage", "tenant": tenant, "job_id": 1,
		"payload": map[string]any{"tenant_linux_user": tenant, "migration_id": 21, "target_node_id": 2, "generation": 1},
	})
	req := signedAgentRequest(t, http.MethodPost, "/v1/execute", payload, "shared-token", "independent-signing-key")
	rec := httptest.NewRecorder()
	source.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("stage status %d %s", rec.Code, rec.Body.String())
	}

	token, err := actions.IssueTransferToken("independent-signing-key", actions.TransferClaims{
		MigrationID: 21, Tenant: tenant, SourceNode: 1, TargetNode: 2, Direction: "export",
	})
	if err != nil {
		t.Fatal(err)
	}
	exportBody, _ := json.Marshal(map[string]any{"tenant": tenant, "migration_id": 21, "token": token})
	req = signedAgentRequest(t, http.MethodPost, "/v1/migration/export", exportBody, "shared-token", "independent-signing-key")
	rec = httptest.NewRecorder()
	source.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("export status %d %s", rec.Code, rec.Body.String())
	}
	bundle := rec.Body.Bytes()
	checksum := rec.Header().Get("X-HostKit-Bundle-SHA256")
	size, _ := strconv.ParseInt(rec.Header().Get("X-HostKit-Bundle-Bytes"), 10, 64)

	t.Setenv("CLIENTS_ROOT", targetRoot)
	target := New(actions.NewRegistry(), "shared-token")
	importToken, err := actions.IssueTransferToken("independent-signing-key", actions.TransferClaims{
		MigrationID: 21, Tenant: tenant, SourceNode: 1, TargetNode: 2, Direction: "import",
	})
	if err != nil {
		t.Fatal(err)
	}
	importReq := httptest.NewRequest(http.MethodPost, "/v1/migration/import", bytes.NewReader(bundle))
	importReq.Header.Set("X-Agent-Token", "shared-token")
	importReq.Header.Set("X-HostKit-Tenant", tenant)
	importReq.Header.Set("X-HostKit-Migration-ID", "21")
	importReq.Header.Set("X-HostKit-Migration-Token", importToken)
	importReq.Header.Set("X-HostKit-Bundle-SHA256", checksum)
	importReq.Header.Set("X-HostKit-Bundle-Bytes", strconv.FormatInt(size, 10))
	canonical := []byte(tenant + "\n21\n" + importToken + "\n" + checksum + "\n" + strconv.FormatInt(size, 10))
	signRaw(importReq, canonical, "independent-signing-key")
	rec = httptest.NewRecorder()
	target.Handler().ServeHTTP(rec, importReq)
	if rec.Code != http.StatusOK {
		t.Fatalf("import status %d %s", rec.Code, rec.Body.String())
	}

	syncPayload, _ := json.Marshal(map[string]any{
		"action": "tenant_migration_sync", "tenant": tenant, "job_id": 2,
		"payload": map[string]any{"tenant_linux_user": tenant, "migration_id": 21, "target_node_id": 2, "generation": 1, "bundle_sha256": checksum},
	})
	req = signedAgentRequest(t, http.MethodPost, "/v1/execute", syncPayload, "shared-token", "independent-signing-key")
	rec = httptest.NewRecorder()
	target.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("sync status %d %s", rec.Code, rec.Body.String())
	}
}

func signedAgentRequest(t *testing.T, method, path string, body []byte, token, key string) *http.Request {
	t.Helper()
	req := httptest.NewRequest(method, path, bytes.NewReader(body))
	req.Header.Set("X-Agent-Token", token)
	signRaw(req, body, key)
	return req
}

func signRaw(req *http.Request, body []byte, key string) {
	var nonce [16]byte
	_, _ = rand.Read(nonce[:])
	req.Header.Set("X-Agent-Request-ID", hex.EncodeToString(nonce[:]))
	timestamp := strconv.FormatInt(time.Now().Unix(), 10)
	req.Header.Set("X-Agent-Timestamp", timestamp)
	derive := hmac.New(sha256.New, []byte(key))
	derive.Write([]byte("hostkit-agent-execute-v1"))
	mac := hmac.New(sha256.New, derive.Sum(nil))
	mac.Write([]byte(timestamp + "\n" + req.Header.Get("X-Agent-Request-ID") + "\n" + string(body)))
	req.Header.Set("X-Agent-Signature", hex.EncodeToString(mac.Sum(nil)))
}
