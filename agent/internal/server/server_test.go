package server

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/emanuele/hostkit/agent/internal/actions"
)

func TestExecuteAuthenticationAndScope(t *testing.T) {
	root := t.TempDir()
	t.Setenv("CLIENTS_ROOT", root)
	t.Setenv("AGENT_SIGNING_KEY", "independent-signing-key")
	const token = "shared-token"
	handler := New(actions.NewRegistry(), token).Handler()

	const valid = `{"action":"scaffold_tenant_files","tenant":"t0000000000000001","job_id":1,"payload":{"tenant_linux_user":"t0000000000000001","disk_limit_mb":10240}}`
	const mismatch = `{"action":"scaffold_tenant_files","tenant":"t0000000000000001","payload":{"tenant_linux_user":"t0000000000000002"}}`
	const traversal = `{"action":"scaffold_tenant_files","tenant":"../t0000000000000002","payload":{"tenant_linux_user":"../t0000000000000002"}}`
	const noTenant = `{"action":"scaffold_tenant_files","payload":{"tenant_linux_user":"t0000000000000002"}}`
	const unknown = `{"action":"unknown","tenant":"t0000000000000001","payload":{}}`
	const badSuspensionID = `{"action":"set_tenant_suspension","tenant":"t0000000000000001","job_id":4,"payload":{"tenant_linux_user":"t0000000000000001","job_id":3,"suspended":true}}`
	for i, tc := range []struct {
		name, credential, key, body, signedBody string
		age                                     time.Duration
		want                                    int
	}{
		{"missing token", "", "independent-signing-key", valid, valid, 0, 401},
		{"wrong token", "shared-toke", "independent-signing-key", valid, valid, 0, 401},
		{"bad signature", token, token, valid, valid, 0, 401},
		{"tampered tenant", token, "independent-signing-key", mismatch, valid, 0, 401},
		{"stale", token, "independent-signing-key", valid, valid, -2 * time.Minute, 401},
		{"future", token, "independent-signing-key", valid, valid, 2 * time.Minute, 401},
		{"wrong tenant", token, "independent-signing-key", mismatch, mismatch, 0, 400},
		{"traversal", token, "independent-signing-key", traversal, traversal, 0, 400},
		{"missing tenant", token, "independent-signing-key", noTenant, noTenant, 0, 400},
		{"unknown action", token, "independent-signing-key", unknown, unknown, 0, 403},
		{"suspension job ID mismatch", token, "independent-signing-key", badSuspensionID, badSuspensionID, 0, 400},
		{"valid", token, "independent-signing-key", valid, valid, 0, 200},
	} {
		t.Run(tc.name, func(t *testing.T) {
			id := fmt.Sprintf("%032x", i)
			timestamp := strconv.FormatInt(time.Now().Add(tc.age).Unix(), 10)
			send := func() *httptest.ResponseRecorder {
				request := httptest.NewRequest(http.MethodPost, "/v1/execute", strings.NewReader(tc.body))
				request.Header.Set("X-Agent-Token", tc.credential)
				request.Header.Set("X-Agent-Timestamp", timestamp)
				request.Header.Set("X-Agent-Request-ID", id)
				derive := hmac.New(sha256.New, []byte(tc.key))
				derive.Write([]byte("hostkit-agent-execute-v1"))
				mac := hmac.New(sha256.New, derive.Sum(nil))
				mac.Write([]byte(timestamp + "\n" + id + "\n" + tc.signedBody))
				request.Header.Set("X-Agent-Signature", hex.EncodeToString(mac.Sum(nil)))
				response := httptest.NewRecorder()
				handler.ServeHTTP(response, request)
				return response
			}
			if response := send(); response.Code != tc.want {
				t.Fatalf("status = %d, want %d, body = %s", response.Code, tc.want, response.Body)
			}
			if tc.want == 200 {
				if response := send(); response.Code != http.StatusUnauthorized {
					t.Fatalf("replay status = %d", response.Code)
				}
			}
		})
	}
	if _, err := os.Stat(filepath.Join(root, "t0000000000000001", "compose.yml")); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, "t0000000000000002")); !os.IsNotExist(err) {
		t.Fatalf("wrong tenant touched: %v", err)
	}
}

func TestSignedPingAndMetricsListener(t *testing.T) {
	const token = "ping-test-token"
	t.Setenv("AGENT_SIGNING_KEY", token)
	s := New(actions.NewRegistry(), token)
	handler := s.Handler()
	const body = "hostkit-agent-ping-v1"
	const execution = `{"action":"untrusted","tenant":"t0000000000000001","payload":{}}`
	send := func(path, body, id string) int {
		r := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
		timestamp := strconv.FormatInt(time.Now().Unix(), 10)
		derive := hmac.New(sha256.New, []byte(token))
		derive.Write([]byte("hostkit-agent-execute-v1"))
		mac := hmac.New(sha256.New, derive.Sum(nil))
		mac.Write([]byte(timestamp + "\n" + id + "\n" + body))
		r.Header.Set("X-Agent-Token", token)
		r.Header.Set("X-Agent-Timestamp", timestamp)
		r.Header.Set("X-Agent-Request-ID", id)
		r.Header.Set("X-Agent-Signature", hex.EncodeToString(mac.Sum(nil)))
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		return w.Code
	}
	id := fmt.Sprintf("%032x", 1)
	if send("/v1/ping", body, id) != 204 || send("/v1/ping", body, id) != 401 ||
		send("/v1/ping", execution, fmt.Sprintf("%032x", 2)) != 401 ||
		send("/v1/execute", execution, fmt.Sprintf("%032x", 2)) != 403 {
		t.Fatal("unexpected signed request results")
	}
	r := httptest.NewRequest(http.MethodGet, "/metrics", nil)
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, r)
	if w.Code != 404 {
		t.Fatal("metrics on public listener")
	}
	w = httptest.NewRecorder()
	metrics := s.MetricsHandler("metrics-test")
	metrics.ServeHTTP(w, r)
	if w.Code != 401 {
		t.Fatal("unauthenticated scrape accepted")
	}
	r.Header.Set("Authorization", "Bearer metrics-test")
	w = httptest.NewRecorder()
	metrics.ServeHTTP(w, r)
	output := w.Body.String()
	for _, expected := range []string{`hostkit_agent_rejections_total{reason="signature"} 2`, `hostkit_agent_rejections_total{reason="scope"} 1`, `go_goroutines`, `process_resident_memory_bytes`} {
		if !strings.Contains(output, expected) {
			t.Errorf("missing %s", expected)
		}
	}
	if strings.Contains(output, "untrusted") {
		t.Fatal("unknown action exposed as label")
	}
}

func TestMetricsEnvPrefersHostkitAliases(t *testing.T) {
	env := map[string]string{
		"HOSTKIT_METRICS_ADDR":  "127.0.0.1:9192",
		"METRICS_ADDR":          "127.0.0.1:9091",
		"HOSTKIT_METRICS_TOKEN": "hostkit-token",
		"METRICS_TOKEN":         "legacy-token",
	}
	getenv := func(key string) string { return env[key] }
	if got := MetricsAddrFromEnv(getenv, "127.0.0.1:9091"); got != "127.0.0.1:9192" {
		t.Fatalf("addr %q", got)
	}
	if got := MetricsTokenFromEnv(getenv); got != "hostkit-token" {
		t.Fatalf("token %q", got)
	}
}
