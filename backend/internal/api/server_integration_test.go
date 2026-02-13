package api

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"

	"github.com/emanuele/hostkit/backend/internal/auth"
	"github.com/emanuele/hostkit/backend/internal/storage/sqlite"
	_ "modernc.org/sqlite"
)

func TestLoginAndMe(t *testing.T) {
	t.Parallel()

	db := mustOpenTestDB(t)
	store := sqlite.NewStore(db)
	seedAuthFixture(t, db)

	server := NewServer(store, Config{SessionTTL: time.Hour, CookieSecure: false})
	ts := httptest.NewServer(server.Handler())
	t.Cleanup(ts.Close)

	client := newTestClient(t)

	loginResp := postJSON(t, client, ts.URL+"/api/auth/login", map[string]any{
		"username": "client1",
		"password": "secret-client1",
	})
	if loginResp.StatusCode != http.StatusOK {
		t.Fatalf("expected login 200, got %d", loginResp.StatusCode)
	}
	var loginBody map[string]any
	decodeBody(t, loginResp, &loginBody)
	if loginBody["csrf_token"] == "" {
		t.Fatal("expected csrf token in login response")
	}

	meResp := get(t, client, ts.URL+"/api/me")
	if meResp.StatusCode != http.StatusOK {
		t.Fatalf("expected /api/me 200, got %d", meResp.StatusCode)
	}
	var meBody map[string]any
	decodeBody(t, meResp, &meBody)
	if meBody["username"] != "client1" {
		t.Fatalf("unexpected /api/me username: %#v", meBody["username"])
	}
}

func TestTenantIsolation(t *testing.T) {
	t.Parallel()

	db := mustOpenTestDB(t)
	store := sqlite.NewStore(db)
	seedAuthFixture(t, db)

	server := NewServer(store, Config{SessionTTL: time.Hour, CookieSecure: false})
	ts := httptest.NewServer(server.Handler())
	t.Cleanup(ts.Close)

	client := newTestClient(t)
	loginResp := postJSON(t, client, ts.URL+"/api/auth/login", map[string]any{
		"username": "client1",
		"password": "secret-client1",
	})
	if loginResp.StatusCode != http.StatusOK {
		t.Fatalf("expected login 200, got %d", loginResp.StatusCode)
	}

	okResp := get(t, client, ts.URL+"/api/tenants/1/profile")
	if okResp.StatusCode != http.StatusOK {
		t.Fatalf("expected tenant 1 profile 200, got %d", okResp.StatusCode)
	}

	forbiddenResp := get(t, client, ts.URL+"/api/tenants/2/profile")
	if forbiddenResp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected tenant 2 profile 403, got %d", forbiddenResp.StatusCode)
	}
}

func TestRBACForAdminEndpoint(t *testing.T) {
	t.Parallel()

	db := mustOpenTestDB(t)
	store := sqlite.NewStore(db)
	seedAuthFixture(t, db)

	server := NewServer(store, Config{SessionTTL: time.Hour, CookieSecure: false})
	ts := httptest.NewServer(server.Handler())
	t.Cleanup(ts.Close)

	client := newTestClient(t)
	loginResp := postJSON(t, client, ts.URL+"/api/auth/login", map[string]any{
		"username": "client1",
		"password": "secret-client1",
	})
	if loginResp.StatusCode != http.StatusOK {
		t.Fatalf("expected login 200, got %d", loginResp.StatusCode)
	}

	adminPing := get(t, client, ts.URL+"/api/admin/ping")
	if adminPing.StatusCode != http.StatusForbidden {
		t.Fatalf("expected admin ping 403 for client, got %d", adminPing.StatusCode)
	}
}

func TestPasskeyRegistrationBegin(t *testing.T) {
	t.Parallel()

	db := mustOpenTestDB(t)
	store := sqlite.NewStore(db)
	seedAuthFixture(t, db)

	server := NewServer(store, Config{
		SessionTTL:          time.Hour,
		CookieSecure:        false,
		WebAuthnRPID:        "localhost",
		WebAuthnOrigin:      "http://localhost:3000",
		WebAuthnDisplayName: "HostKit Test",
	})
	ts := httptest.NewServer(server.Handler())
	t.Cleanup(ts.Close)

	client := newTestClient(t)
	loginResp := postJSON(t, client, ts.URL+"/api/auth/login", map[string]any{
		"username": "client1",
		"password": "secret-client1",
	})
	if loginResp.StatusCode != http.StatusOK {
		t.Fatalf("expected login 200, got %d", loginResp.StatusCode)
	}
	var loginBody map[string]any
	decodeBody(t, loginResp, &loginBody)
	csrfToken, _ := loginBody["csrf_token"].(string)
	if csrfToken == "" {
		t.Fatal("expected csrf token after login")
	}

	req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, ts.URL+"/api/auth/mfa/passkey/register/begin", bytes.NewReader(nil))
	if err != nil {
		t.Fatalf("build request: %v", err)
	}
	req.Header.Set("X-CSRF-Token", csrfToken)
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("execute request: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		raw, _ := io.ReadAll(resp.Body)
		t.Fatalf("expected 200, got %d body=%s", resp.StatusCode, string(raw))
	}
	var body map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if _, ok := body["public_key"]; !ok {
		t.Fatalf("expected public_key payload, got %#v", body)
	}
}

func TestAdminJobsCreateAndList(t *testing.T) {
	t.Parallel()

	db := mustOpenTestDB(t)
	store := sqlite.NewStore(db)
	seedAuthFixture(t, db)

	server := NewServer(store, Config{SessionTTL: time.Hour, CookieSecure: false})
	ts := httptest.NewServer(server.Handler())
	t.Cleanup(ts.Close)

	client := newTestClient(t)
	loginResp := postJSON(t, client, ts.URL+"/api/auth/login", map[string]any{
		"username": "admin",
		"password": "secret-admin",
	})
	if loginResp.StatusCode != http.StatusOK {
		t.Fatalf("expected admin login 200, got %d", loginResp.StatusCode)
	}
	var loginBody map[string]any
	decodeBody(t, loginResp, &loginBody)
	csrfToken, _ := loginBody["csrf_token"].(string)

	createReq, err := http.NewRequestWithContext(context.Background(), http.MethodPost, ts.URL+"/api/admin/jobs", bytes.NewReader([]byte(`{"action":"rotate_sftp_password","input":{"tenant":"client1"}}`)))
	if err != nil {
		t.Fatalf("create request: %v", err)
	}
	createReq.Header.Set("Content-Type", "application/json")
	createReq.Header.Set("X-CSRF-Token", csrfToken)
	createResp, err := client.Do(createReq)
	if err != nil {
		t.Fatalf("create job request failed: %v", err)
	}
	defer createResp.Body.Close()
	if createResp.StatusCode != http.StatusAccepted {
		raw, _ := io.ReadAll(createResp.Body)
		t.Fatalf("expected 202, got %d body=%s", createResp.StatusCode, string(raw))
	}

	listResp := get(t, client, ts.URL+"/api/admin/jobs")
	if listResp.StatusCode != http.StatusOK {
		t.Fatalf("expected list jobs 200, got %d", listResp.StatusCode)
	}
	var listBody map[string]any
	decodeBody(t, listResp, &listBody)
	jobsValue, ok := listBody["jobs"].([]any)
	if !ok || len(jobsValue) == 0 {
		t.Fatalf("expected at least one job in response, got %#v", listBody)
	}
}

func TestSFTPPasswordAuthToggleRequiresSSHKeyForKeyOnly(t *testing.T) {
	t.Parallel()

	db := mustOpenTestDB(t)
	store := sqlite.NewStore(db)
	seedAuthFixture(t, db)

	server := NewServer(store, Config{SessionTTL: time.Hour, CookieSecure: false})
	ts := httptest.NewServer(server.Handler())
	t.Cleanup(ts.Close)

	client := newTestClient(t)
	loginResp := postJSON(t, client, ts.URL+"/api/auth/login", map[string]any{
		"username": "client1",
		"password": "secret-client1",
	})
	if loginResp.StatusCode != http.StatusOK {
		t.Fatalf("expected login 200, got %d", loginResp.StatusCode)
	}
	var loginBody map[string]any
	decodeBody(t, loginResp, &loginBody)
	csrfToken, _ := loginBody["csrf_token"].(string)

	toggleReq, err := http.NewRequestWithContext(context.Background(), http.MethodPost, ts.URL+"/api/me/sftp/password-auth-toggle", bytes.NewReader([]byte(`{"enabled":false}`)))
	if err != nil {
		t.Fatalf("create request: %v", err)
	}
	toggleReq.Header.Set("Content-Type", "application/json")
	toggleReq.Header.Set("X-CSRF-Token", csrfToken)
	resp, err := client.Do(toggleReq)
	if err != nil {
		t.Fatalf("request failed: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		raw, _ := io.ReadAll(resp.Body)
		t.Fatalf("expected 400, got %d body=%s", resp.StatusCode, string(raw))
	}
}

func TestSFTPPasswordAuthToggleQueuesJobWhenKeyExists(t *testing.T) {
	t.Parallel()

	db := mustOpenTestDB(t)
	store := sqlite.NewStore(db)
	seedAuthFixture(t, db)
	execSQL(t, db, `INSERT INTO ssh_keys (tenant_id, label, key_body, fingerprint) VALUES (1, 'k1', 'ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIKw test@example', 'SHA256:test')`)

	server := NewServer(store, Config{SessionTTL: time.Hour, CookieSecure: false})
	ts := httptest.NewServer(server.Handler())
	t.Cleanup(ts.Close)

	client := newTestClient(t)
	loginResp := postJSON(t, client, ts.URL+"/api/auth/login", map[string]any{
		"username": "client1",
		"password": "secret-client1",
	})
	if loginResp.StatusCode != http.StatusOK {
		t.Fatalf("expected login 200, got %d", loginResp.StatusCode)
	}
	var loginBody map[string]any
	decodeBody(t, loginResp, &loginBody)
	csrfToken, _ := loginBody["csrf_token"].(string)

	toggleReq, err := http.NewRequestWithContext(context.Background(), http.MethodPost, ts.URL+"/api/me/sftp/password-auth-toggle", bytes.NewReader([]byte(`{"enabled":false}`)))
	if err != nil {
		t.Fatalf("create request: %v", err)
	}
	toggleReq.Header.Set("Content-Type", "application/json")
	toggleReq.Header.Set("X-CSRF-Token", csrfToken)
	resp, err := client.Do(toggleReq)
	if err != nil {
		t.Fatalf("request failed: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusAccepted {
		raw, _ := io.ReadAll(resp.Body)
		t.Fatalf("expected 202, got %d body=%s", resp.StatusCode, string(raw))
	}

	countRow := db.QueryRow(`SELECT COUNT(1) FROM jobs WHERE status = 'pending'`)
	var count int
	if err := countRow.Scan(&count); err != nil {
		t.Fatalf("count jobs: %v", err)
	}
	if count < 1 {
		t.Fatalf("expected pending job, got %d", count)
	}
}

func TestSitesAndDomainsLifecycle(t *testing.T) {
	t.Parallel()

	db := mustOpenTestDB(t)
	store := sqlite.NewStore(db)
	seedAuthFixture(t, db)

	server := NewServer(store, Config{SessionTTL: time.Hour, CookieSecure: false})
	ts := httptest.NewServer(server.Handler())
	t.Cleanup(ts.Close)

	client := newTestClient(t)
	loginResp := postJSON(t, client, ts.URL+"/api/auth/login", map[string]any{
		"username": "client1",
		"password": "secret-client1",
	})
	if loginResp.StatusCode != http.StatusOK {
		t.Fatalf("expected login 200, got %d", loginResp.StatusCode)
	}
	var loginBody map[string]any
	decodeBody(t, loginResp, &loginBody)
	csrfToken, _ := loginBody["csrf_token"].(string)

	createSiteReq, _ := http.NewRequestWithContext(context.Background(), http.MethodPost, ts.URL+"/api/me/sites", bytes.NewReader([]byte(`{"name":"main-site"}`)))
	createSiteReq.Header.Set("Content-Type", "application/json")
	createSiteReq.Header.Set("X-CSRF-Token", csrfToken)
	createSiteResp, err := client.Do(createSiteReq)
	if err != nil {
		t.Fatalf("create site request: %v", err)
	}
	defer createSiteResp.Body.Close()
	if createSiteResp.StatusCode != http.StatusCreated {
		raw, _ := io.ReadAll(createSiteResp.Body)
		t.Fatalf("expected 201 site create, got %d body=%s", createSiteResp.StatusCode, string(raw))
	}
	var siteBody map[string]any
	if err := json.NewDecoder(createSiteResp.Body).Decode(&siteBody); err != nil {
		t.Fatalf("decode create site body: %v", err)
	}
	siteID := mustMapInt64(t, siteBody, "id", "ID")

	createDomainReq, _ := http.NewRequestWithContext(context.Background(), http.MethodPost, ts.URL+"/api/me/sites/"+strconv.FormatInt(siteID, 10)+"/domains", bytes.NewReader([]byte(`{"hostname":"example.test"}`)))
	createDomainReq.Header.Set("Content-Type", "application/json")
	createDomainReq.Header.Set("X-CSRF-Token", csrfToken)
	createDomainResp, err := client.Do(createDomainReq)
	if err != nil {
		t.Fatalf("create domain request: %v", err)
	}
	defer createDomainResp.Body.Close()
	if createDomainResp.StatusCode != http.StatusAccepted {
		raw, _ := io.ReadAll(createDomainResp.Body)
		t.Fatalf("expected 202 domain create, got %d body=%s", createDomainResp.StatusCode, string(raw))
	}

	listDomainResp := get(t, client, ts.URL+"/api/me/sites/"+strconv.FormatInt(siteID, 10)+"/domains")
	if listDomainResp.StatusCode != http.StatusOK {
		t.Fatalf("expected list domains 200, got %d", listDomainResp.StatusCode)
	}
	var listDomainBody map[string]any
	decodeBody(t, listDomainResp, &listDomainBody)
	items := listDomainBody["items"].([]any)
	if len(items) != 1 {
		t.Fatalf("expected 1 domain, got %d", len(items))
	}
	domainID := mustMapInt64(t, items[0].(map[string]any), "id", "ID")

	dnsResp := get(t, client, ts.URL+"/api/me/domains/"+strconv.FormatInt(domainID, 10)+"/dns-status")
	if dnsResp.StatusCode != http.StatusOK {
		t.Fatalf("expected dns status 200, got %d", dnsResp.StatusCode)
	}
	var dnsBody map[string]any
	decodeBody(t, dnsResp, &dnsBody)
	if warningOnly, ok := dnsBody["warning_only"].(bool); !ok || !warningOnly {
		t.Fatalf("expected warning_only true, got %#v", dnsBody["warning_only"])
	}

	deleteRespReq, _ := http.NewRequestWithContext(context.Background(), http.MethodDelete, ts.URL+"/api/me/sites/"+strconv.FormatInt(siteID, 10)+"/domains?domain_id="+strconv.FormatInt(domainID, 10), nil)
	deleteRespReq.Header.Set("X-CSRF-Token", csrfToken)
	deleteResp, err := client.Do(deleteRespReq)
	if err != nil {
		t.Fatalf("delete domain request: %v", err)
	}
	defer deleteResp.Body.Close()
	if deleteResp.StatusCode != http.StatusAccepted {
		raw, _ := io.ReadAll(deleteResp.Body)
		t.Fatalf("expected delete domain 202, got %d body=%s", deleteResp.StatusCode, string(raw))
	}
}

func TestEmailForwardingCRUDAndJobQueue(t *testing.T) {
	t.Parallel()

	db := mustOpenTestDB(t)
	store := sqlite.NewStore(db)
	seedAuthFixture(t, db)

	server := NewServer(store, Config{SessionTTL: time.Hour, CookieSecure: false})
	ts := httptest.NewServer(server.Handler())
	t.Cleanup(ts.Close)

	client := newTestClient(t)
	loginResp := postJSON(t, client, ts.URL+"/api/auth/login", map[string]any{
		"username": "client1",
		"password": "secret-client1",
	})
	if loginResp.StatusCode != http.StatusOK {
		t.Fatalf("expected login 200, got %d", loginResp.StatusCode)
	}
	var loginBody map[string]any
	decodeBody(t, loginResp, &loginBody)
	csrfToken, _ := loginBody["csrf_token"].(string)

	createReq, _ := http.NewRequestWithContext(context.Background(), http.MethodPost, ts.URL+"/api/me/email-forwarding-rules", bytes.NewReader([]byte(`{"source":"sales@example.com","destination":"alice@example.com,bob@example.com"}`)))
	createReq.Header.Set("Content-Type", "application/json")
	createReq.Header.Set("X-CSRF-Token", csrfToken)
	createResp, err := client.Do(createReq)
	if err != nil {
		t.Fatalf("create forwarding request: %v", err)
	}
	defer createResp.Body.Close()
	if createResp.StatusCode != http.StatusAccepted {
		raw, _ := io.ReadAll(createResp.Body)
		t.Fatalf("expected 202 create forwarding, got %d body=%s", createResp.StatusCode, string(raw))
	}
	var createBody map[string]any
	if err := json.NewDecoder(createResp.Body).Decode(&createBody); err != nil {
		t.Fatalf("decode create body: %v", err)
	}
	ruleID := mustMapInt64(t, createBody["item"].(map[string]any), "id", "ID")

	listResp := get(t, client, ts.URL+"/api/me/email-forwarding-rules")
	if listResp.StatusCode != http.StatusOK {
		t.Fatalf("expected list forwarding 200, got %d", listResp.StatusCode)
	}
	var listBody map[string]any
	decodeBody(t, listResp, &listBody)
	if _, ok := listBody["dns_guidance"]; !ok {
		t.Fatalf("expected dns guidance in response")
	}

	patchReq, _ := http.NewRequestWithContext(context.Background(), http.MethodPatch, ts.URL+"/api/me/email-forwarding-rules", bytes.NewReader([]byte(`{"rule_id":`+strconv.FormatInt(ruleID, 10)+`,"enabled":false}`)))
	patchReq.Header.Set("Content-Type", "application/json")
	patchReq.Header.Set("X-CSRF-Token", csrfToken)
	patchResp, err := client.Do(patchReq)
	if err != nil {
		t.Fatalf("patch request: %v", err)
	}
	defer patchResp.Body.Close()
	if patchResp.StatusCode != http.StatusAccepted {
		raw, _ := io.ReadAll(patchResp.Body)
		t.Fatalf("expected patch 202, got %d body=%s", patchResp.StatusCode, string(raw))
	}

	deleteReq, _ := http.NewRequestWithContext(context.Background(), http.MethodDelete, ts.URL+"/api/me/email-forwarding-rules?rule_id="+strconv.FormatInt(ruleID, 10), nil)
	deleteReq.Header.Set("X-CSRF-Token", csrfToken)
	deleteResp, err := client.Do(deleteReq)
	if err != nil {
		t.Fatalf("delete request: %v", err)
	}
	defer deleteResp.Body.Close()
	if deleteResp.StatusCode != http.StatusAccepted {
		raw, _ := io.ReadAll(deleteResp.Body)
		t.Fatalf("expected delete 202, got %d body=%s", deleteResp.StatusCode, string(raw))
	}

	row := db.QueryRow(`SELECT COUNT(1) FROM jobs WHERE payload LIKE '%update_mail_forwarding%'`)
	var count int
	if err := row.Scan(&count); err != nil {
		t.Fatalf("count forwarding jobs: %v", err)
	}
	if count < 3 {
		t.Fatalf("expected forwarding jobs for create/patch/delete, got %d", count)
	}
}

func seedAuthFixture(t *testing.T, db *sql.DB) {
	t.Helper()
	execSQL(t, db, `
	CREATE TABLE tenants (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		client_name TEXT NOT NULL UNIQUE,
		linux_user TEXT NOT NULL UNIQUE,
		base_path TEXT NOT NULL UNIQUE,
		status TEXT NOT NULL DEFAULT 'active',
		created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
		updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
	);
	CREATE TABLE users (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		tenant_id INTEGER NULL,
		role TEXT NOT NULL,
		username TEXT NOT NULL UNIQUE,
		password_hash TEXT NOT NULL,
		status TEXT NOT NULL DEFAULT 'active',
		created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
		updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
	);
	CREATE TABLE sessions (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		user_id INTEGER NOT NULL,
		token_id TEXT NOT NULL UNIQUE,
		csrf_token TEXT NOT NULL DEFAULT '',
		expires_at DATETIME NOT NULL,
		last_seen_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
		remote_addr TEXT,
		user_agent TEXT,
		impersonate INTEGER NOT NULL DEFAULT 0,
		created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
	);
	CREATE TABLE auth_factors (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		user_id INTEGER NOT NULL,
		type TEXT NOT NULL,
		secret TEXT,
		public_key TEXT,
		enabled INTEGER NOT NULL DEFAULT 1,
		created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
		updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
	);
	CREATE TABLE audit_logs (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		actor_id INTEGER NOT NULL,
		actor_role TEXT NOT NULL,
		tenant_id INTEGER,
		action TEXT NOT NULL,
		target TEXT NOT NULL,
		result TEXT NOT NULL,
		metadata TEXT NOT NULL DEFAULT '{}',
		created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
	);
	CREATE TABLE sftp_settings (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		tenant_id INTEGER NOT NULL UNIQUE,
		password_auth_enabled INTEGER NOT NULL DEFAULT 1,
		last_password_rotation_at DATETIME,
		updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
	);
	CREATE TABLE ssh_keys (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		tenant_id INTEGER NOT NULL,
		label TEXT NOT NULL,
		key_body TEXT NOT NULL,
		fingerprint TEXT NOT NULL,
		created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
	);
	CREATE TABLE sites (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		tenant_id INTEGER NOT NULL,
		name TEXT NOT NULL,
		path TEXT NOT NULL,
		metadata TEXT NOT NULL DEFAULT '{}',
		created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
		updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
	);
	CREATE TABLE domains (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		site_id INTEGER NOT NULL,
		hostname TEXT NOT NULL UNIQUE,
		dns_status TEXT NOT NULL DEFAULT 'unknown',
		active INTEGER NOT NULL DEFAULT 1,
		created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
		updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
	);
	CREATE TABLE email_forward_rules (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		tenant_id INTEGER NOT NULL,
		domain_id INTEGER,
		source TEXT NOT NULL,
		destination TEXT NOT NULL,
		enabled INTEGER NOT NULL DEFAULT 1,
		created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
		updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
	);
	CREATE TABLE jobs (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		type TEXT NOT NULL,
		attempts INTEGER NOT NULL DEFAULT 0,
		max_attempts INTEGER NOT NULL DEFAULT 3,
		actor_id INTEGER NOT NULL,
		tenant_id INTEGER,
		payload TEXT NOT NULL DEFAULT '{}',
		status TEXT NOT NULL DEFAULT 'pending',
		next_run_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
		started_at DATETIME,
		finished_at DATETIME,
		error TEXT,
		created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
		updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
	);
	`)

	execSQL(t, db, `INSERT INTO tenants (id, client_name, linux_user, base_path) VALUES (1, 'tenant-one', 'client1', '/srv/clients/client1')`)
	execSQL(t, db, `INSERT INTO tenants (id, client_name, linux_user, base_path) VALUES (2, 'tenant-two', 'client2', '/srv/clients/client2')`)

	clientHash, err := auth.HashPassword("secret-client1")
	if err != nil {
		t.Fatalf("hash password: %v", err)
	}
	adminHash, err := auth.HashPassword("secret-admin")
	if err != nil {
		t.Fatalf("hash password: %v", err)
	}
	execSQL(t, db, `INSERT INTO users (id, tenant_id, role, username, password_hash, status) VALUES (1, 1, 'client', 'client1', ?, 'active')`, clientHash)
	execSQL(t, db, `INSERT INTO users (id, tenant_id, role, username, password_hash, status) VALUES (2, 2, 'client', 'client2', ?, 'active')`, clientHash)
	execSQL(t, db, `INSERT INTO users (id, tenant_id, role, username, password_hash, status) VALUES (3, NULL, 'admin', 'admin', ?, 'active')`, adminHash)
}

func mustOpenTestDB(t *testing.T) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func newTestClient(t *testing.T) *http.Client {
	t.Helper()
	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatalf("cookie jar: %v", err)
	}
	return &http.Client{Jar: jar}
}

func postJSON(t *testing.T, client *http.Client, url string, payload any) *http.Response {
	t.Helper()
	body, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("marshal payload: %v", err)
	}
	req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		t.Fatalf("build request: %v", err)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("execute request: %v", err)
	}
	t.Cleanup(func() { _ = resp.Body.Close() })
	return resp
}

func get(t *testing.T, client *http.Client, url string) *http.Response {
	t.Helper()
	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, url, nil)
	if err != nil {
		t.Fatalf("build request: %v", err)
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("execute request: %v", err)
	}
	t.Cleanup(func() { _ = resp.Body.Close() })
	return resp
}

func decodeBody(t *testing.T, resp *http.Response, out any) {
	t.Helper()
	if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
		t.Fatalf("decode body: %v", err)
	}
}

func execSQL(t *testing.T, db *sql.DB, query string, args ...any) {
	t.Helper()
	if _, err := db.Exec(query, args...); err != nil {
		t.Fatalf("exec query failed: %v\nquery: %s", err, query)
	}
}

func mustMapInt64(t *testing.T, src map[string]any, keys ...string) int64 {
	t.Helper()
	for _, key := range keys {
		value, ok := src[key]
		if !ok || value == nil {
			continue
		}
		switch v := value.(type) {
		case float64:
			return int64(v)
		case int64:
			return v
		case int:
			return int64(v)
		}
	}
	t.Fatalf("missing int64 key from map, keys=%v map=%#v", keys, src)
	return 0
}
