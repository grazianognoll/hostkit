package server

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"

	"github.com/emanuele/hostkit/agent/internal/actions"
)

func TestOverlappingKeyRotationAndNodeAudience(t *testing.T) {
	t.Setenv("CLIENTS_ROOT", t.TempDir())
	t.Setenv("AGENT_SIGNING_KEY", "primary-signing-key-value-32chars")
	t.Setenv("AGENT_KEY_ID", "k1")
	t.Setenv("AGENT_NODE_ID", "7")
	const primary = "primary-shared-token-value-32chars"
	handler := New(actions.NewRegistry(), primary).Handler()

	sign := func(token, keyID, nodeID, generation, body string) *http.Request {
		req := httptest.NewRequest(http.MethodPost, "/v1/execute", bytes.NewBufferString(body))
		req.Header.Set("X-Agent-Token", token)
		timestamp := strconv.FormatInt(time.Now().Unix(), 10)
		requestID := fmt.Sprintf("%032x", time.Now().UnixNano())
		secret := token
		if keyID == "k1" {
			secret = "primary-signing-key-value-32chars"
		}
		if keyID == "k2" {
			secret = "secondary-signing-key-value-32ch"
		}
		derive := hmac.New(sha256.New, []byte(secret))
		derive.Write([]byte("hostkit-agent-execute-v1"))
		mac := hmac.New(sha256.New, derive.Sum(nil))
		fmt.Fprintf(mac, "%s\n%s\n%s\n%s\n%s\n%s", timestamp, requestID, keyID, nodeID, generation, body)
		req.Header.Set("X-Agent-Timestamp", timestamp)
		req.Header.Set("X-Agent-Request-ID", requestID)
		req.Header.Set("X-Agent-Signature", hex.EncodeToString(mac.Sum(nil)))
		req.Header.Set("X-HostKit-Key-ID", keyID)
		req.Header.Set("X-HostKit-Node-ID", nodeID)
		req.Header.Set("X-HostKit-Placement-Generation", generation)
		return req
	}
	body := `{"action":"quota_readiness","tenant":"hostkit-doctor","job_id":1,"payload":{}}`

	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, sign(primary, "k1", "7", "1", body))
	if rec.Code == http.StatusUnauthorized {
		t.Fatalf("primary key rejected: %d %s", rec.Code, rec.Body.String())
	}

	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, sign(primary, "k1", "8", "1", body))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("audience mismatch accepted: %d", rec.Code)
	}

	t.Setenv("AGENT_SECONDARY_SHARED_TOKEN", "secondary-shared-token-value-32c")
	t.Setenv("AGENT_SECONDARY_SIGNING_KEY", "secondary-signing-key-value-32ch")
	t.Setenv("AGENT_SECONDARY_KEY_ID", "k2")
	handler = New(actions.NewRegistry(), primary).Handler()

	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, sign(primary, "k1", "7", "1", body))
	if rec.Code == http.StatusUnauthorized {
		t.Fatal("primary key rejected during overlap")
	}
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, sign("secondary-shared-token-value-32c", "k2", "7", "1", body))
	if rec.Code == http.StatusUnauthorized {
		t.Fatalf("secondary key rejected during overlap: %d %s", rec.Code, rec.Body.String())
	}

	t.Setenv("AGENT_SIGNING_KEY", "secondary-signing-key-value-32ch")
	t.Setenv("AGENT_KEY_ID", "k2")
	t.Setenv("AGENT_SECONDARY_SHARED_TOKEN", primary)
	t.Setenv("AGENT_SECONDARY_SIGNING_KEY", "primary-signing-key-value-32chars")
	t.Setenv("AGENT_SECONDARY_KEY_ID", "k1")
	handler = New(actions.NewRegistry(), "secondary-shared-token-value-32c").Handler()
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, sign("secondary-shared-token-value-32c", "k2", "7", "1", body))
	if rec.Code == http.StatusUnauthorized {
		t.Fatal("promoted key rejected")
	}

	t.Setenv("AGENT_SECONDARY_SHARED_TOKEN", "")
	t.Setenv("AGENT_SECONDARY_SIGNING_KEY", "")
	t.Setenv("AGENT_SECONDARY_KEY_ID", "")
	handler = New(actions.NewRegistry(), "secondary-shared-token-value-32c").Handler()
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, sign(primary, "k1", "7", "1", body))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("retired key accepted: %d", rec.Code)
	}
}
