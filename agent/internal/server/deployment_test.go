package server

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"

	"github.com/emanuele/hostkit/agent/internal/actions"
)

func deploymentTestRequest(path, token, id string, signed, body []byte) *http.Request {
	request := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(body))
	now := strconv.FormatInt(time.Now().Unix(), 10)
	derive := hmac.New(sha256.New, []byte(token))
	derive.Write([]byte("hostkit-agent-execute-v1"))
	mac := hmac.New(sha256.New, derive.Sum(nil))
	fmt.Fprintf(mac, "%s\n%s\n", now, id)
	mac.Write(signed)
	request.Header.Set("X-Agent-Token", token)
	request.Header.Set("X-Agent-Timestamp", now)
	request.Header.Set("X-Agent-Request-ID", id)
	request.Header.Set("X-Agent-Signature", hex.EncodeToString(mac.Sum(nil)))
	return request
}

func TestDeploymentSignedArtifactAndCancelScope(t *testing.T) {
	t.Setenv("CLIENTS_ROOT", t.TempDir())
	t.Setenv("AGENT_SIGNING_KEY", "")
	const token = "deployment-test-token"
	const tenant = "t0000000000000001"
	const foreign = "t0000000000000002"
	server := New(actions.NewRegistry(), token)
	handler := server.Handler()
	digest := sha256.Sum256([]byte("original artifact"))
	metadata := fmt.Appendf(nil, `{"action":"deploy_release","tenant":%q,"job_id":2,"payload":{"tenant_linux_user":%q},"sha256":"%x"}`, tenant, tenant, digest)
	request := deploymentTestRequest("/v1/deployment", token, fmt.Sprintf("%032x", 1), metadata, []byte("tampered artifact"))
	request.Header.Set("X-Agent-Deployment", base64.RawURLEncoding.EncodeToString(metadata))
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != 400 || !bytes.Contains(response.Body.Bytes(), []byte("invalid deployment artifact")) ||
		response.Header().Get("X-Agent-Response-Signature") == "" {
		t.Fatalf("unexpected digest failure: %d %s", response.Code, response.Body)
	}

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	state := &agentDeployment{cancel: cancel}
	server.deployments.Store(deploymentKey{tenant, 2}, state)
	for i, tc := range []struct {
		who       string
		job       int
		committed bool
		want      int
	}{
		{foreign, 2, false, 409},
		{tenant, 3, false, 409},
		{tenant, 2, true, 409},
		{tenant, 2, false, 200},
	} {
		state.committed = tc.committed
		body := fmt.Appendf(nil, `{"action":"cancel_deploy_release","tenant":%q,"job_id":%d,"payload":{}}`, tc.who, tc.job)
		request := deploymentTestRequest("/v1/deployment/cancel", token, fmt.Sprintf("%032x", i+2), body, body)
		out := httptest.NewRecorder()
		handler.ServeHTTP(out, request)
		if out.Code != tc.want || (ctx.Err() != nil) != (tc.want == 200) {
			t.Fatalf("cancel %s/%d: %d %s", tc.who, tc.job, out.Code, out.Body)
		}
	}
}
