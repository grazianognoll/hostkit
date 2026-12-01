package agentclient

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/emanuele/hostkit/backend/internal/agenttest"
)

func TestExecuteSignsWireRequest(t *testing.T) {
	for _, secret := range []string{"", "separate-key"} {
		t.Run("signing key "+secret, func(t *testing.T) {
			t.Setenv("AGENT_SIGNING_KEY", secret)
			token := "agent-token"
			signingSecret := secret
			if signingSecret == "" {
				signingSecret = token
			}
			received := make(chan string, 2)
			server := agenttest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				body, err := io.ReadAll(r.Body)
				if err != nil {
					t.Error(err)
				}
				timestamp := r.Header.Get("X-Agent-Timestamp")
				seconds, err := strconv.ParseInt(timestamp, 10, 64)
				if err != nil || time.Since(time.Unix(seconds, 0)).Abs() > time.Minute {
					t.Errorf("invalid timestamp %q", timestamp)
				}
				id := r.Header.Get("X-Agent-Request-ID")
				if nonce, err := hex.DecodeString(id); err != nil || len(nonce) != 16 {
					t.Errorf("invalid nonce %q", id)
				}
				received <- id
				derive := hmac.New(sha256.New, []byte(signingSecret))
				derive.Write([]byte("hostkit-agent-execute-v1"))
				mac := hmac.New(sha256.New, derive.Sum(nil))
				mac.Write([]byte(timestamp + "\n" + id + "\n" + string(body)))
				if r.Header.Get("X-Agent-Signature") != hex.EncodeToString(mac.Sum(nil)) {
					t.Error("invalid wire signature")
				}
				if r.URL.Path != "/v1/execute" || r.Header.Get("X-Agent-Token") != token {
					t.Error("unexpected route or token")
				}
				if string(body) != `{"action":"create_linux_user","tenant":"alice","job_id":7,"payload":{"tenant_linux_user":"alice","text":"\u003cb\u003e"}}` {
					t.Errorf("unexpected wire body %s", body)
				}
				_, _ = io.WriteString(w, `{"status":"ok","output":"done"}`)
			}))
			defer server.Close()

			client := New(server.URL, token)
			request := ExecuteRequest{Action: "create_linux_user", Tenant: "alice", JobID: 7, Payload: json.RawMessage(`{ "tenant_linux_user":"alice", "text":"<b>" }`)}
			for i := 0; i < 2; i++ {
				if response, err := client.Execute(context.Background(), request); err != nil || response.Output != "done" {
					t.Fatalf("execute returned %+v, %v", response, err)
				}
			}
			if <-received == <-received {
				t.Fatal("request ID was reused")
			}
			request.Tenant = ""
			if _, err := client.Execute(context.Background(), request); err == nil || !strings.Contains(err.Error(), "tenant") {
				t.Fatalf("missing tenant returned %v", err)
			}
		})
	}
}

func TestExecuteDoesNotForwardCredentialsOnRedirect(t *testing.T) {
	t.Setenv("AGENT_ALLOW_INSECURE_HTTP", "1")
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("agent redirect followed")
	}))
	defer target.Close()
	agent := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL, http.StatusTemporaryRedirect)
	}))
	defer agent.Close()
	if _, err := New(agent.URL, "secret").Execute(context.Background(), ExecuteRequest{Tenant: "alice"}); err == nil {
		t.Fatal("redirect was accepted")
	}
}

func TestExecuteWebRestoreRecoveryError(t *testing.T) {
	server := agenttest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = io.WriteString(w, `{"code":"web_restore_recovery","error":"restore was rolled back and the original site restarted"}`)
	}))
	defer server.Close()
	client := New(server.URL, "token")
	for _, action := range []string{"backup_restore", "site_start"} {
		_, err := client.Execute(t.Context(), ExecuteRequest{Action: action, Tenant: "alice"})
		if err == nil || strings.Contains(err.Error(), "restore was rolled back") != (action == "backup_restore") {
			t.Errorf("%s error = %v", action, err)
		}
	}
}

func TestPingSignsFixedBody(t *testing.T) {
	const token = "agent-token"
	t.Setenv("AGENT_SIGNING_KEY", token)
	srv := agenttest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/ping" || r.Method != http.MethodPost || r.Header.Get("X-Agent-Token") != token {
			t.Error("unexpected ping request")
		}
		body, err := io.ReadAll(r.Body)
		if err != nil || string(body) != "hostkit-agent-ping-v1" {
			t.Errorf("unexpected ping body: %q", body)
		}
		derive := hmac.New(sha256.New, []byte(token))
		derive.Write([]byte("hostkit-agent-execute-v1"))
		mac := hmac.New(sha256.New, derive.Sum(nil))
		mac.Write([]byte(r.Header.Get("X-Agent-Timestamp") + "\n" + r.Header.Get("X-Agent-Request-ID") + "\n" + string(body)))
		if r.Header.Get("X-Agent-Signature") != hex.EncodeToString(mac.Sum(nil)) {
			t.Error("invalid signature")
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()
	if err := New(srv.URL, token).Ping(t.Context()); err != nil {
		t.Fatal(err)
	}
}

func TestExecuteRejectsForgedResponses(t *testing.T) {
	t.Setenv("AGENT_ALLOW_INSECURE_HTTP", "1")
	t.Setenv("AGENT_SIGNING_KEY", "wire-signing-key")
	body := []byte(`{"status":"ok","output":"done"}`)
	for _, mode := range []string{"unsigned", "modified body", "modified status", "replayed request"} {
		t.Run(mode, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch mode {
				case "modified body":
					agenttest.Sign(w, r, http.StatusOK, []byte(`{"status":"ok","output":"original"}`))
				case "modified status":
					agenttest.Sign(w, r, http.StatusBadRequest, body)
				case "replayed request":
					r.Header.Set("X-Agent-Request-ID", "00000000000000000000000000000000")
					agenttest.Sign(w, r, http.StatusOK, body)
				}
				_, _ = w.Write(body)
			}))
			defer srv.Close()
			_, err := New(srv.URL, "token").Execute(t.Context(), ExecuteRequest{Tenant: "alice"})
			if err == nil || !strings.Contains(err.Error(), "invalid agent response signature") {
				t.Fatalf("got %v", err)
			}
		})
	}
}

func TestStandaloneReadinessRequiresHealthySFTPAndMatchingMode(t *testing.T) {
	t.Setenv("HOSTKIT_HOST_MODE", "container")
	t.Setenv("AGENT_SIGNING_KEY", "")
	for _, tc := range []struct {
		name, output string
		healthy      bool
	}{
		{"loop", `{"host_mode":"container","sftp":"ok","quota":"ok","quota_backend":"loop"}`, true},
		{"measure", `{"host_mode":"container","sftp":"ok","quota":"measurement_only","quota_backend":"measure"}`, true},
		{"unavailable_sftp", `{"host_mode":"container","sftp":"unavailable","quota":"ok"}`, false},
		{"systemd", "ok", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := agenttest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var req ExecuteRequest
				if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Tenant != "hostkit-doctor" || req.Action != "quota_readiness" {
					t.Errorf("unexpected readiness request: %+v %v", req, err)
				}
				_ = json.NewEncoder(w).Encode(ExecuteResponse{Status: "ok", Output: tc.output})
			}))
			client := New(server.URL, "agent-token")
			if err := client.CheckReadiness(t.Context()); (err == nil) != tc.healthy {
				t.Fatalf("unexpected readiness: %v", err)
			}
			if tc.healthy && client.HostReadiness()["quota_backend"] != tc.name {
				t.Fatalf("diagnostics missing: %v", client.HostReadiness())
			}
		})
	}
}
