package main

import (
	"strings"
	"testing"
	"time"
)

func TestValidateSharedToken(t *testing.T) {
	for _, tc := range []struct {
		token, override string
		valid           bool
	}{
		{"", "", false},
		{"short", "true", false},
		{"short", "1", true},
		{"", "1", true},
		{strings.Repeat("a", 31), "", false},
		{strings.Repeat("a", 32), "", true},
		{strings.Repeat("é", 16), "", false},
		{strings.Repeat("a", 32) + " ", "", false},
	} {
		if err := validateSharedToken(tc.token, tc.override); (err == nil) != tc.valid {
			t.Errorf("token of length %d and override %q: %v", len(tc.token), tc.override, err)
		}
	}
}

func TestActionServerBoundsReadAndIdleTime(t *testing.T) {
	server := newActionServer(":0", nil)
	if server.ReadHeaderTimeout <= 0 || server.ReadTimeout < server.ReadHeaderTimeout ||
		server.ReadTimeout > 30*time.Second || server.IdleTimeout <= 0 || server.WriteTimeout != 0 {
		t.Fatalf("unexpected listener timeouts: header=%s read=%s idle=%s write=%s",
			server.ReadHeaderTimeout, server.ReadTimeout, server.IdleTimeout, server.WriteTimeout)
	}
}

func TestAgentTLSRequiresExplicitDevelopmentOverride(t *testing.T) {
	for _, name := range []string{"AGENT_TLS_CERT", "AGENT_TLS_KEY", "AGENT_TLS_CA", "AGENT_ALLOW_INSECURE_HTTP"} {
		t.Setenv(name, "")
	}
	if _, err := agentTLSConfig(); err == nil {
		t.Fatal("cleartext enabled by default")
	}
	t.Setenv("AGENT_ALLOW_INSECURE_HTTP", "1")
	if config, err := agentTLSConfig(); err != nil || config != nil {
		t.Fatalf("dev TLS = %v, %v", config, err)
	}
	t.Setenv("AGENT_TLS_CA", "bad.pem")
	if _, err := agentTLSConfig(); err == nil {
		t.Fatal("partial configuration fell back to cleartext")
	}
}
