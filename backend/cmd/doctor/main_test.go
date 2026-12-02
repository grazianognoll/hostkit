package main

import (
	"context"
	"crypto/x509"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestEndpointValidation(t *testing.T) {
	for _, tc := range []struct {
		value        string
		origin, want bool
	}{
		{"https://panel.example.test", true, true},
		{"http://localhost:3000", true, true},
		{"http://agent:8081", false, true},
		{"https://panel.example.test/extra", true, false},
		{"https://user:secret@panel.example.test", false, false},
		{"https://panel.example.test?", true, false},
		{"https://panel.example.test#fragment", true, false},
		{"file:///tmp/agent", false, false},
		{"", false, false},
	} {
		if _, ok := endpoint(tc.value, tc.origin); ok != tc.want {
			t.Errorf("endpoint(%q, %t) accepted=%t, want %t", tc.value, tc.origin, ok, tc.want)
		}
	}
}

func TestStrongSecret(t *testing.T) {
	for _, value := range []string{"", "short", "replace-with-an-example-signing-key", "ab cd ef ab cd ef ab cd ef ab cd ef"} {
		if strongSecret(value) {
			t.Errorf("accepted invalid secret %q", value)
		}
	}
	if !strongSecret("0a01c09bdb140120bde83108be513e45") {
		t.Fatal("rejected a long hex string")
	}
}

func TestReadOnlySQLite(t *testing.T) {
	for _, value := range []string{":memory:", "file::memory:", "file://remote/database.db", "file:broken.db?mode=%gh"} {
		if _, err := readOnlySQLite(value); err == nil {
			t.Errorf("accepted invalid SQLite source %q", value)
		}
	}
	got, err := readOnlySQLite("file:panel.db?mode=rwc&cache=private")
	if err != nil || got != "file:panel.db?cache=private&mode=ro" {
		t.Fatalf("read-only DSN %q: %v", got, err)
	}
}

func TestVerifyWebmailTLS(t *testing.T) {
	server := httptest.NewTLSServer(http.NotFoundHandler())
	defer server.Close()
	roots := x509.NewCertPool()
	roots.AddCert(server.Certificate())
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	name := server.Certificate().DNSNames[0]
	address := server.Listener.Addr().String()
	if err := verifyWebmailTLS(ctx, name, address, roots); err != nil {
		t.Fatal(err)
	}
	if err := verifyWebmailTLS(ctx, "wrong.example.test", address, roots); err == nil {
		t.Fatal("accepted a certificate for a different hostname")
	}
	if err := verifyWebmailTLS(ctx, name, address, x509.NewCertPool()); err == nil {
		t.Fatal("accepted an untrusted certificate")
	}
}
