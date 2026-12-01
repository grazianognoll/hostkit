// Package agenttest supplies protocol-compatible agent fixtures for backend tests.
package agenttest

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
)

func NewServer(t testing.TB, handler http.Handler) *httptest.Server {
	t.Helper()
	t.Setenv("AGENT_ALLOW_INSECURE_HTTP", "1")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, r)
		for name, values := range recorder.Header() {
			w.Header()[name] = values
		}
		Sign(w, r, recorder.Code, recorder.Body.Bytes())
		w.WriteHeader(recorder.Code)
		if recorder.Body.Len() > 0 {
			_, _ = w.Write(recorder.Body.Bytes())
		}
	}))
	t.Cleanup(server.Close)
	return server
}

func Sign(w http.ResponseWriter, r *http.Request, status int, body []byte) {
	secret := os.Getenv("AGENT_SIGNING_KEY")
	if secret == "" {
		secret = r.Header.Get("X-Agent-Token")
	}
	derive := hmac.New(sha256.New, []byte(secret))
	derive.Write([]byte("hostkit-agent-execute-v1"))
	mac := hmac.New(sha256.New, derive.Sum(nil))
	fmt.Fprintf(mac, "hostkit-agent-response-v1\n%s\n%d\n", r.Header.Get("X-Agent-Request-ID"), status)
	mac.Write(body)
	w.Header().Set("X-Agent-Response-Signature", hex.EncodeToString(mac.Sum(nil)))
}
