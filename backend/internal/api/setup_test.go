package api

import (
	"database/sql"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/emanuele/hostkit/backend/internal/secretbox"
	"github.com/emanuele/hostkit/backend/internal/storage/sqlite"
	"github.com/emanuele/hostkit/backend/internal/storage/sqlite/migrator"
	_ "modernc.org/sqlite"
)

func setupServer(t *testing.T, token string) (*Server, *httptest.Server) {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+filepath.Join(t.TempDir(), "setup.db")+"?_pragma=foreign_keys(1)")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := migrator.Apply(db, os.DirFS("../../migrations"), false); err != nil {
		t.Fatal(err)
	}
	box, err := secretbox.ParseKey("0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef")
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOSTKIT_SETUP_TOKEN", token)
	server := NewServer(sqlite.NewStore(db), Config{SessionTTL: time.Hour, CookieSecure: false, DisableAdminMFA: true, JobSecrets: box, WebAuthnOrigin: "http://localhost:3000"})
	if err := server.BootstrapSetup(t.Context()); err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(server.Handler())
	t.Cleanup(ts.Close)
	return server, ts
}

func TestFirstRunSetupWizardAndLock(t *testing.T) {
	token := "setup-token-value-1"
	_, ts := setupServer(t, token)
	client := newTestClient(t)

	status := get(t, client, ts.URL+"/api/setup/status")
	var body map[string]any
	decodeBody(t, status, &body)
	if body["required"] != true {
		t.Fatalf("expected setup required, got %#v", body)
	}

	bad := postJSON(t, client, ts.URL+"/api/setup/unlock", map[string]any{"token": "wrong-token"})
	if bad.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 for bad token, got %d", bad.StatusCode)
	}

	unlock := postJSON(t, client, ts.URL+"/api/setup/unlock", map[string]any{"token": token})
	if unlock.StatusCode != http.StatusOK {
		t.Fatalf("unlock: %d", unlock.StatusCode)
	}

	admin := postJSON(t, client, ts.URL+"/api/setup/admin", map[string]any{"email": "owner@example.com", "password": "CorrectHorse1"})
	if admin.StatusCode != http.StatusCreated {
		t.Fatalf("admin: %d", admin.StatusCode)
	}

	serverStep := postJSON(t, client, ts.URL+"/api/setup/server", map[string]any{"panel_host": "panel.example.com", "acme_email": "owner@example.com", "timezone": "UTC", "max_sites": 8})
	if serverStep.StatusCode != http.StatusOK {
		t.Fatalf("server: %d", serverStep.StatusCode)
	}

	complete := postJSON(t, client, ts.URL+"/api/setup/complete", map[string]any{})
	if complete.StatusCode != http.StatusOK {
		t.Fatalf("complete: %d", complete.StatusCode)
	}

	locked := postJSON(t, client, ts.URL+"/api/setup/unlock", map[string]any{"token": token})
	if locked.StatusCode != http.StatusGone {
		t.Fatalf("expected locked setup, got %d", locked.StatusCode)
	}

	status = get(t, client, ts.URL+"/api/setup/status")
	decodeBody(t, status, &body)
	if body["required"] != false || body["completed"] != true {
		t.Fatalf("expected completed setup, got %#v", body)
	}
}

func TestSignupCreatesCustomerWhenEnabled(t *testing.T) {
	token := "setup-token-value-2"
	_, ts := setupServer(t, token)
	client := newTestClient(t)
	_ = postJSON(t, client, ts.URL+"/api/setup/unlock", map[string]any{"token": token})
	_ = postJSON(t, client, ts.URL+"/api/setup/admin", map[string]any{"email": "owner@example.com", "password": "CorrectHorse1"})
	_ = postJSON(t, client, ts.URL+"/api/setup/integrations", map[string]any{"signup_enabled": true, "signup_allow_free": true})
	complete := postJSON(t, client, ts.URL+"/api/setup/complete", map[string]any{})
	if complete.StatusCode != http.StatusOK {
		t.Fatalf("complete: %d", complete.StatusCode)
	}

	status := get(t, client, ts.URL+"/api/signup/status")
	var body map[string]any
	decodeBody(t, status, &body)
	if body["enabled"] != true {
		t.Fatalf("signup should be enabled: %#v", body)
	}

	signupClient := newTestClient(t)
	resp := postJSON(t, signupClient, ts.URL+"/api/signup", map[string]any{"name": "Ada Lovelace", "email": "ada@example.com", "password": "CorrectHorse1", "plan_id": 1})
	if resp.StatusCode != http.StatusCreated {
		var errBody map[string]any
		decodeBody(t, resp, &errBody)
		t.Fatalf("signup: %d %#v", resp.StatusCode, errBody)
	}
	me := get(t, signupClient, ts.URL+"/api/me")
	if me.StatusCode != http.StatusOK {
		t.Fatalf("expected signed-in customer, got %d", me.StatusCode)
	}
}

func TestExistingAdminSkipsSetup(t *testing.T) {
	db := mustOpenTestDB(t)
	store := sqlite.NewStore(db)
	seedAuthFixture(t, db)
	server := NewServer(store, Config{SessionTTL: time.Hour, CookieSecure: false})
	required, completed, err := server.setupRequired(t.Context())
	if err == nil && required {
		t.Fatal("setup tables are absent in the auth fixture, so status should fail closed")
	}
	_ = completed
	ts := httptest.NewServer(server.Handler())
	t.Cleanup(ts.Close)
	resp := get(t, newTestClient(t), ts.URL+"/api/setup/status")
	var body map[string]any
	decodeBody(t, resp, &body)
	if body["required"] != false {
		t.Fatalf("existing deployments must skip setup: %#v", body)
	}
}
