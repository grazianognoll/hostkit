package main

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

func TestStdioAgainstPanel(t *testing.T) {
	const key = "hk_live_canary_do_not_echo"
	const document = `{"paths":{"/sites":{"get":{"operationId":"get_sites","description":"List sites.","x-required-scope":"read"}}, "/sites/{id}/deploy":{"post":{"operationId":"deploy_site","description":"Deploy a site.","x-required-scope":"deploy","x-async":true,"parameters":[{"name":"id","in":"path","required":true,"schema":{"type":"string","pattern":"^[0-9]+$"}},{"name":"Idempotency-Key","in":"header"}]}}}}`
	var launches atomic.Int32
	panel := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+key {
			t.Error("missing credential")
		}
		switch r.URL.Path {
		case "/api/v1/openapi.json":
			io.WriteString(w, document)
		case "/api/v1/account":
			io.WriteString(w, `{"data":{"key":{"scopes":["deploy"],"expires_at":null}}}`)
		case "/api/v1/sites/12/deploy":
			launches.Add(1)
			if r.Method != "POST" || r.URL.Query().Get("wait") != "20s" || r.Header.Get("Idempotency-Key") == "" {
				t.Error("deploy request missing wait or replay settings")
			}
			w.WriteHeader(202)
			io.WriteString(w, `{"data":{"job":{"id":"10","status":"running"},"diagnostic":"`+key+`"}}`)
		default:
			t.Error("unexpected request")
			http.NotFound(w, r)
		}
	}))
	defer panel.Close()
	lines := strings.Join([]string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"9999-01-01"}}`,
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"deploy_site","arguments":{"id":"12"}}}`,
		`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"deploy_site","arguments":{"id":"12","wait_seconds":61}}}`,
		`{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"deploy_site","arguments":{"id":"../../account"}}}`,
		`{"jsonrpc":"2.0","id":"` + key + `","method":"ping"}`,
	}, "\n")
	var out, stderr bytes.Buffer
	t.Setenv("TEST_HOSTKIT_KEY", key)
	code := run(t.Context(), []string{"--api-url", panel.URL, "--api-key-env", "TEST_HOSTKIT_KEY"}, strings.NewReader(lines), &out, &stderr)
	if code != 0 || stderr.Len() != 0 {
		t.Fatalf("stdio exit %d", code)
	}
	if strings.Contains(out.String(), key) || strings.Contains(stderr.String(), key) || strings.Contains(out.String(), `"name":"list_sites"`) {
		t.Fatal("output leaked credential or out-of-scope tool")
	}
	for _, want := range []string{"2025-11-25", `"name":"deploy_site"`, "still running", `\"id\":\"10\"`, "invalid_arguments", "Credential present in request"} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("stdio response missing %q", want)
		}
	}
	if launches.Load() != 1 {
		t.Fatalf("expected one deployment call, got %d", launches.Load())
	}
}

func TestStdioRejectsCredentialArgumentsAndInsecureFiles(t *testing.T) {
	var out, stderr bytes.Buffer
	const key = "key-canary-value"
	if code := run(t.Context(), []string{"--api-key=" + key}, strings.NewReader(""), &out, &stderr); code != 2 {
		t.Fatalf("unexpected option exit %d", code)
	}
	if strings.Contains(out.String()+stderr.String(), key) {
		t.Fatal("parse output leaked a credential")
	}
	path := filepath.Join(t.TempDir(), "key")
	if err := os.WriteFile(path, []byte(key), 0644); err != nil {
		t.Fatal(err)
	}
	if code := run(t.Context(), []string{"--api-url", "https://panel.example", "--api-key-file", path}, strings.NewReader(""), &out, &stderr); code != 3 {
		t.Fatalf("insecure key file exit %d", code)
	}
}
