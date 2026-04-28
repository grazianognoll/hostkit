package server

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/emanuele/hostkit/agent/internal/actions"
)

func TestExecuteRequiresToken(t *testing.T) {
	t.Parallel()
	srv := New(actions.NewRegistry(), "secret")
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)

	req, err := http.NewRequest(http.MethodPost, ts.URL+"/v1/execute", bytes.NewReader([]byte(`{"action":"create_linux_user","job_id":1,"payload":{}}`)))
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("request failed: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401, got %d", resp.StatusCode)
	}
}

func TestExecuteSuccess(t *testing.T) {
	t.Parallel()
	srv := New(actions.NewRegistry(), "secret")
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)

	req, err := http.NewRequest(http.MethodPost, ts.URL+"/v1/execute", bytes.NewReader([]byte(`{"action":"create_linux_user","job_id":1,"payload":{"tenant_linux_user":"testuser"}}`)))
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	req.Header.Set("X-Agent-Token", "secret")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("request failed: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d", resp.StatusCode)
	}
}
