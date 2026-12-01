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
