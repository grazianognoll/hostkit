package api

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/emanuele/hostkit/backend/internal/agentclient"
	"github.com/emanuele/hostkit/backend/internal/agenttest"
	"github.com/emanuele/hostkit/backend/internal/auth"
	"github.com/emanuele/hostkit/backend/internal/jobs"
	"github.com/emanuele/hostkit/backend/internal/secretbox"
	"github.com/emanuele/hostkit/backend/internal/storage/repository"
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

	server := NewServer(store, Config{DisableAdminMFA: true, SessionTTL: time.Hour, CookieSecure: false, JobSecrets: jobTestKey(t)})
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

	missingTenant, err := http.NewRequestWithContext(context.Background(), http.MethodPost, ts.URL+"/api/admin/jobs", bytes.NewReader([]byte(`{"action":"rotate_sftp_password","input":{"tenant_linux_user":"client1"}}`)))
	if err != nil {
		t.Fatal(err)
	}
	missingTenant.Header.Set("Content-Type", "application/json")
	missingTenant.Header.Set("X-CSRF-Token", csrfToken)
	rejected, err := client.Do(missingTenant)
	if err != nil {
		t.Fatal(err)
	}
	rejected.Body.Close()
	if rejected.StatusCode != http.StatusBadRequest {
		t.Fatalf("missing tenant status = %d", rejected.StatusCode)
	}

	createReq, err := http.NewRequestWithContext(context.Background(), http.MethodPost, ts.URL+"/api/admin/jobs", bytes.NewReader([]byte(`{"action":"rotate_sftp_password","tenant_id":1,"input":{"tenant_linux_user":"client1","PaSSword_hash":"enc:v1:fake","nested":[{"API_TOKEN":"private-value"},{"privateKey":{"value":"nested-secret"}}],"count":9007199254740993}}`)))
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

	var created repository.Job
	decodeBody(t, createResp, &created)
	checkRedacted := func(job repository.Job) {
		t.Helper()
		for _, value := range []string{"enc:v1:", "private-value", "nested-secret"} {
			if strings.Contains(job.Payload, value) {
				t.Fatal("job response exposed a secret")
			}
		}
		if strings.Count(job.Payload, "[redacted]") != 3 || !strings.Contains(job.Payload, "9007199254740993") {
			t.Fatalf("unexpected redacted job payload: %s", job.Payload)
		}
	}
	checkRedacted(created)
	stored, err := store.Jobs().ByID(context.Background(), created.ID)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(stored.Payload, "enc:v1:") != 3 {
		t.Fatal("expected three sealed fields")
	}
	for _, value := range []string{"enc:v1:fake", "private-value", "nested-secret"} {
		if strings.Contains(stored.Payload, value) {
			t.Fatal("store contains plaintext")
		}
	}
	// Historical errors may contain an agent echo.
	if _, err := db.Exec("UPDATE jobs SET error = ? WHERE id = ?", "agent echoed private-value", created.ID); err != nil {
		t.Fatal(err)
	}
	detailResp := get(t, client, ts.URL+"/api/admin/jobs/"+strconv.FormatInt(created.ID, 10))
	if detailResp.StatusCode != http.StatusOK {
		t.Fatalf("detail status: %d", detailResp.StatusCode)
	}
	var detail repository.Job
	decodeBody(t, detailResp, &detail)
	checkRedacted(detail)
	if detail.Error == nil || *detail.Error != "[redacted]" {
		t.Fatal("detail exposed an agent echo")
	}
	listResp := get(t, client, ts.URL+"/api/admin/jobs")
	if listResp.StatusCode != http.StatusOK {
		t.Fatalf("list status: %d", listResp.StatusCode)
	}
	var list struct{ Jobs []repository.Job }
	decodeBody(t, listResp, &list)
	if len(list.Jobs) != 1 {
		t.Fatalf("expected one job, got %d", len(list.Jobs))
	}
	checkRedacted(list.Jobs[0])
	if list.Jobs[0].Error == nil || *list.Jobs[0].Error != "[redacted]" {
		t.Fatal("list exposed an agent echo")
	}
}

func TestStandaloneRejectsOversizedSFTPPasswordBeforeUpdatingSettings(t *testing.T) {
	t.Setenv("HOSTKIT_HOST_MODE", "container")
	tenantID := int64(1)
	ctx := context.WithValue(t.Context(), principalContextKey{}, Principal{User: repository.User{TenantID: &tenantID}})
	// U+00E9 is two bytes. OpenSSH applies a byte limit.
	body := `{"new_password":"` + strings.Repeat("é", 513) + `"}`
	req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/api/me/sftp/password", strings.NewReader(body))
	out := httptest.NewRecorder()
	server := Server{cfg: Config{MaxBodyBytes: 4096}}
	server.handleMeSFTPPassword(out, req)
	if out.Code != http.StatusBadRequest || !strings.Contains(out.Body.String(), "at most 1024 bytes") {
		t.Fatalf("oversized password response: %d %s", out.Code, out.Body.String())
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

	server := NewServer(store, Config{SessionTTL: time.Hour, CookieSecure: false, JobSecrets: jobTestKey(t)})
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

	invalidDomainReq, err := http.NewRequestWithContext(context.Background(), http.MethodPost, ts.URL+"/api/me/sites/"+strconv.FormatInt(siteID, 10)+"/domains", bytes.NewReader([]byte(`{"hostname":"example.test\ninvalid"}`)))
	if err != nil {
		t.Fatal(err)
	}
	invalidDomainReq.Header.Set("Content-Type", "application/json")
	invalidDomainReq.Header.Set("X-CSRF-Token", csrfToken)
	invalidDomainResp, err := client.Do(invalidDomainReq)
	if err != nil {
		t.Fatal(err)
	}
	invalidDomainResp.Body.Close()
	if invalidDomainResp.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 for invalid domain, got %d", invalidDomainResp.StatusCode)
	}

	createDomainReq, _ := http.NewRequestWithContext(context.Background(), http.MethodPost, ts.URL+"/api/me/sites/"+strconv.FormatInt(siteID, 10)+"/domains", bytes.NewReader([]byte(`{"hostname":"Example.TEST"}`)))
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

	approve, err := http.NewRequestWithContext(context.Background(), http.MethodPost, ts.URL+"/api/admin/domains/verification",
		strings.NewReader(fmt.Sprintf(`{"domain_id":%d,"verified":true}`, domainID)))
	if err != nil {
		t.Fatal(err)
	}
	approve.Header.Set("X-CSRF-Token", csrfToken)
	approveResp, err := client.Do(approve)
	if err != nil {
		t.Fatal(err)
	}
	approveResp.Body.Close()
	if approveResp.StatusCode != http.StatusForbidden {
		t.Fatalf("client could reach domain approval: %d", approveResp.StatusCode)
	}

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

	row := db.QueryRow(`SELECT COUNT(1) FROM jobs WHERE payload LIKE '%mailcow_sync_aliases%'`)
	var count int
	if err := row.Scan(&count); err != nil {
		t.Fatalf("count forwarding jobs: %v", err)
	}
	if count < 3 {
		t.Fatalf("expected mailcow sync jobs for create/patch/delete, got %d", count)
	}
}

func TestAdminCreateTenant(t *testing.T) {
	t.Parallel()

	db := mustOpenTestDB(t)
	store := sqlite.NewStore(db)
	seedAuthFixture(t, db)

	server := NewServer(store, Config{DisableAdminMFA: true, SessionTTL: time.Hour, CookieSecure: false})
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

	// Create tenant
	createReq, _ := http.NewRequestWithContext(context.Background(), http.MethodPost, ts.URL+"/api/admin/tenants", bytes.NewReader([]byte(`{"client_name":"new-client","linux_user":"newclient","password":"Long-password-123"}`)))
	createReq.Header.Set("Content-Type", "application/json")
	createReq.Header.Set("X-CSRF-Token", csrfToken)
	createResp, err := client.Do(createReq)
	if err != nil {
		t.Fatalf("create tenant request: %v", err)
	}
	defer createResp.Body.Close()
	if createResp.StatusCode != http.StatusAccepted {
		raw, _ := io.ReadAll(createResp.Body)
		t.Fatalf("expected 202, got %d body=%s", createResp.StatusCode, string(raw))
	}

	// Verify tenant in DB
	row := db.QueryRow(`SELECT COUNT(1) FROM tenants WHERE client_name = 'new-client'`)
	var count int
	if err := row.Scan(&count); err != nil {
		t.Fatalf("count tenants: %v", err)
	}
	if count != 1 {
		t.Fatalf("expected 1 new tenant, got %d", count)
	}

	// Verify user created
	row = db.QueryRow(`SELECT COUNT(1) FROM users WHERE username = 'new-client'`)
	if err := row.Scan(&count); err != nil {
		t.Fatalf("count users: %v", err)
	}
	if count != 1 {
		t.Fatalf("expected 1 new user, got %d", count)
	}

	// Verify job queued
	row = db.QueryRow(`SELECT COUNT(1) FROM jobs WHERE payload LIKE '%create_linux_user%'`)
	if err := row.Scan(&count); err != nil {
		t.Fatalf("count jobs: %v", err)
	}
	if count < 1 {
		t.Fatalf("expected create_linux_user job, got %d", count)
	}

	// Non-admin cannot create tenant
	clientHttp := newTestClient(t)
	clientLoginResp := postJSON(t, clientHttp, ts.URL+"/api/auth/login", map[string]any{
		"username": "client1",
		"password": "secret-client1",
	})
	if clientLoginResp.StatusCode != http.StatusOK {
		t.Fatalf("expected client login 200, got %d", clientLoginResp.StatusCode)
	}
	clientTenantResp := get(t, clientHttp, ts.URL+"/api/admin/tenants")
	if clientTenantResp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for client accessing admin tenants, got %d", clientTenantResp.StatusCode)
	}
}

func TestFeatureToggleCRUD(t *testing.T) {
	t.Parallel()

	db := mustOpenTestDB(t)
	store := sqlite.NewStore(db)
	seedAuthFixture(t, db)

	server := NewServer(store, Config{DisableAdminMFA: true, SessionTTL: time.Hour, CookieSecure: false})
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

	// Upsert feature
	patchReq, _ := http.NewRequestWithContext(context.Background(), http.MethodPatch, ts.URL+"/api/admin/tenants/1/features", bytes.NewReader([]byte(`{"features":[{"feature_name":"php","enabled":true,"limit_value":512}]}`)))
	patchReq.Header.Set("Content-Type", "application/json")
	patchReq.Header.Set("X-CSRF-Token", csrfToken)
	patchResp, err := client.Do(patchReq)
	if err != nil {
		t.Fatalf("upsert feature request: %v", err)
	}
	defer patchResp.Body.Close()
	if patchResp.StatusCode != http.StatusOK {
		raw, _ := io.ReadAll(patchResp.Body)
		t.Fatalf("expected 200, got %d body=%s", patchResp.StatusCode, string(raw))
	}

	// List features
	listResp := get(t, client, ts.URL+"/api/admin/tenants/1/features")
	if listResp.StatusCode != http.StatusOK {
		t.Fatalf("expected list features 200, got %d", listResp.StatusCode)
	}
	var listBody map[string]any
	decodeBody(t, listResp, &listBody)
	features, ok := listBody["features"].([]any)
	if !ok || len(features) != 1 {
		t.Fatalf("expected 1 feature, got %#v", listBody)
	}
	limits, _ := http.NewRequestWithContext(context.Background(), http.MethodPatch, ts.URL+"/api/admin/tenants/1/features", strings.NewReader(
		`{"features":[{"feature_name":"max_disk_mb","enabled":true,"limit_value":20},{"feature_name":"max_pids","enabled":true,"limit_value":64}]}`))
	limits.Header.Set("Content-Type", "application/json")
	limits.Header.Set("X-CSRF-Token", csrfToken)
	response, err := client.Do(limits)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		t.Fatalf("unexpected feature patch status %d", response.StatusCode)
	}
	var changed struct {
		Quota      int64 `json:"quota_job_id"`
		Containers int64 `json:"container_limits_job_id"`
	}
	decodeBody(t, response, &changed)
	for id, action := range map[int64]string{changed.Quota: "set_disk_quota", changed.Containers: "set_container_limits"} {
		job, err := store.Jobs().ByID(context.Background(), id)
		if err != nil || job.TenantID == nil || *job.TenantID != 1 || !strings.Contains(job.Payload, action) {
			t.Fatalf("missing tenant reconciliation job for %s: %+v %v", action, job, err)
		}
	}

}

func TestImpersonationStartStop(t *testing.T) {
	t.Parallel()

	db := mustOpenTestDB(t)
	store := sqlite.NewStore(db)
	seedAuthFixture(t, db)

	server := NewServer(store, Config{DisableAdminMFA: true, SessionTTL: time.Hour, CookieSecure: false})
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

	// Start impersonation
	startReq, _ := http.NewRequestWithContext(context.Background(), http.MethodPost, ts.URL+"/api/admin/impersonation/start", bytes.NewReader([]byte(`{"target_user_id":1}`)))
	startReq.Header.Set("Content-Type", "application/json")
	startReq.Header.Set("X-CSRF-Token", csrfToken)
	startResp, err := client.Do(startReq)
	if err != nil {
		t.Fatalf("start impersonation request: %v", err)
	}
	defer startResp.Body.Close()
	if startResp.StatusCode != http.StatusOK {
		raw, _ := io.ReadAll(startResp.Body)
		t.Fatalf("expected 200, got %d body=%s", startResp.StatusCode, string(raw))
	}
	var startBody map[string]any
	if err := json.NewDecoder(startResp.Body).Decode(&startBody); err != nil {
		t.Fatalf("decode start body: %v", err)
	}
	newCSRF, _ := startBody["csrf_token"].(string)
	if newCSRF == "" {
		t.Fatal("expected csrf_token in impersonation start response")
	}

	// Verify we are now impersonating client1
	meResp := get(t, client, ts.URL+"/api/me")
	if meResp.StatusCode != http.StatusOK {
		t.Fatalf("expected /api/me 200, got %d", meResp.StatusCode)
	}
	var meBody map[string]any
	decodeBody(t, meResp, &meBody)
	if meBody["username"] != "client1" {
		t.Fatalf("expected impersonating client1, got %v", meBody["username"])
	}

	for _, endpoint := range []struct{ method, path string }{
		{http.MethodPost, "/api/me/password"},
		{http.MethodPost, "/api/auth/reset-password"},
		{http.MethodPost, "/api/auth/mfa/totp/enroll"},
		{http.MethodPost, "/api/auth/mfa/totp/verify"},
		{http.MethodPost, "/api/auth/mfa/recovery-codes"},
		{http.MethodPost, "/api/auth/mfa/passkey/register/begin"},
		{http.MethodPost, "/api/auth/mfa/passkey/register/finish"},
		{http.MethodDelete, "/api/auth/mfa/passkeys/1"},
	} {
		req, err := http.NewRequestWithContext(t.Context(), endpoint.method, ts.URL+endpoint.path, strings.NewReader("{}"))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("X-CSRF-Token", newCSRF)
		response, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		response.Body.Close()
		if response.StatusCode != http.StatusForbidden {
			t.Fatalf("impersonated %s returned %d", endpoint.path, response.StatusCode)
		}
	}
	var audited int
	if err := db.QueryRow(`SELECT COUNT(*) FROM audit_logs WHERE actor_id=3 AND actor_role='admin' AND tenant_id=1
		AND action IN ('http.POST', 'http.DELETE') AND result='denied'`).Scan(&audited); err != nil || audited != 8 {
		t.Fatalf("impersonated denials attributed to initiating admin = %d, %v", audited, err)
	}

	// Stop impersonation
	stopReq, _ := http.NewRequestWithContext(context.Background(), http.MethodPost, ts.URL+"/api/admin/impersonation/stop", nil)
	stopReq.Header.Set("X-CSRF-Token", newCSRF)
	stopResp, err := client.Do(stopReq)
	if err != nil {
		t.Fatalf("stop impersonation request: %v", err)
	}
	defer stopResp.Body.Close()
	if stopResp.StatusCode != http.StatusOK {
		raw, _ := io.ReadAll(stopResp.Body)
		t.Fatalf("expected 200, got %d body=%s", stopResp.StatusCode, string(raw))
	}

	// Verify audit logs contain impersonation markers
	row := db.QueryRow(`SELECT COUNT(1) FROM audit_logs WHERE action = 'admin.impersonation.start'`)
	var count int
	if err := row.Scan(&count); err != nil {
		t.Fatalf("count audit logs: %v", err)
	}
	if count < 1 {
		t.Fatalf("expected impersonation.start audit entry, got %d", count)
	}
}

func TestAdminAuditLogs(t *testing.T) {
	t.Parallel()

	db := mustOpenTestDB(t)
	store := sqlite.NewStore(db)
	seedAuthFixture(t, db)

	server := NewServer(store, Config{DisableAdminMFA: true, SessionTTL: time.Hour, CookieSecure: false})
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

	resp := get(t, client, ts.URL+"/api/admin/audit-logs")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d", resp.StatusCode)
	}
	var body map[string]any
	decodeBody(t, resp, &body)
	if _, ok := body["audit_logs"]; !ok {
		t.Fatalf("expected audit_logs key in response")
	}
}

func TestMailcowDomainRequiresFeatureToggle(t *testing.T) {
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

	// Without mailcow feature enabled, should get 403
	resp := get(t, client, ts.URL+"/api/me/mailcow/domains")
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 without mailcow feature, got %d", resp.StatusCode)
	}
}

func TestMailcowDomainAndMailboxCRUD(t *testing.T) {
	db := mustOpenTestDB(t)
	store := sqlite.NewStore(db)
	seedAuthFixture(t, db)

	// Enable mailcow feature for tenant 1
	execSQL(t, db, `INSERT INTO feature_toggles (tenant_id, feature_name, enabled) VALUES (1, 'mailcow', 1)`)

	execSQL(t, db, `INSERT INTO sites (id, tenant_id, name, path) VALUES (21, 1, 'Mail', '/mail'), (22, 2, 'Foreign', '/foreign')`)
	execSQL(t, db, `INSERT INTO domains (site_id, hostname, verified, verification_status, proof_checked_at) VALUES (21, 'test.example.com', TRUE, 'verified', unixepoch()), (22, 'foreign.example.com', TRUE, 'verified', unixepoch())`)
	agent := agenttest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Agent-Signature") == "" {
			t.Error("missing agent signature")
		}
		_, _ = io.WriteString(w, `{"status":"ok","output":"confirmed"}`)
	}))
	t.Cleanup(agent.Close)
	server := NewServer(store, Config{AgentClient: agentclient.New(agent.URL, "key"), SessionTTL: time.Hour, CookieSecure: false, JobSecrets: jobTestKey(t)})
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
	for _, tc := range []struct {
		body string
		want int
	}{
		{`{"domain_name":"unverified.example.com"}`, http.StatusForbidden},
		{`{"domain_name":"foreign.example.com"}`, http.StatusForbidden},
		{`{"domain_name":"unverified.example.com","ownership_override":true}`, http.StatusBadRequest},
	} {
		req, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/me/mailcow/domains", strings.NewReader(tc.body))
		req.Header.Set("X-CSRF-Token", csrfToken)
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != tc.want {
			t.Fatalf("%s got %d want %d", tc.body, resp.StatusCode, tc.want)
		}
	}
	execSQL(t, db, `INSERT INTO mailcow_domains (id, tenant_id, domain_name) VALUES (42, 2, 'foreign.example.com');
		INSERT INTO mailcow_mailboxes (id, tenant_id, mailcow_domain_id, local_part) VALUES (42, 2, 42, 'foreign');`)
	for _, tc := range []struct{ method, path, body string }{
		{"POST", "/api/me/mailcow/dns?domain_id=42", `{"publish":true}`},
		{"PATCH", "/api/me/mailcow/domains?domain_id=42", `{"dns_provider":"manual"}`},
		{"GET", "/api/me/mailcow/usage?mailbox_id=42", ""},
	} {
		req, _ := http.NewRequest(tc.method, ts.URL+tc.path, strings.NewReader(tc.body))
		req.Header.Set("X-CSRF-Token", csrfToken)
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusNotFound {
			t.Fatalf("%s returned %d", tc.path, resp.StatusCode)
		}
	}

	// Create mailcow domain
	invalidDomainReq, err := http.NewRequestWithContext(context.Background(), http.MethodPost, ts.URL+"/api/me/mailcow/domains", bytes.NewReader([]byte(`{"domain_name":"example.test\ninvalid"}`)))
	if err != nil {
		t.Fatal(err)
	}
	invalidDomainReq.Header.Set("Content-Type", "application/json")
	invalidDomainReq.Header.Set("X-CSRF-Token", csrfToken)
	invalidDomainResp, err := client.Do(invalidDomainReq)
	if err != nil {
		t.Fatal(err)
	}
	invalidDomainResp.Body.Close()
	if invalidDomainResp.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 for invalid domain, got %d", invalidDomainResp.StatusCode)
	}

	createDomainReq, _ := http.NewRequestWithContext(context.Background(), http.MethodPost, ts.URL+"/api/me/mailcow/domains", bytes.NewReader([]byte(`{"domain_name":"Test.Example.COM","quota_mb":99999}`)))
	createDomainReq.Header.Set("Content-Type", "application/json")
	createDomainReq.Header.Set("X-CSRF-Token", csrfToken)
	createDomainResp, err := client.Do(createDomainReq)
	if err != nil {
		t.Fatalf("create domain request: %v", err)
	}
	defer createDomainResp.Body.Close()
	if createDomainResp.StatusCode != http.StatusAccepted {
		raw, _ := io.ReadAll(createDomainResp.Body)
		t.Fatalf("expected 202, got %d body=%s", createDomainResp.StatusCode, string(raw))
	}
	var domainBody map[string]any
	if err := json.NewDecoder(createDomainResp.Body).Decode(&domainBody); err != nil {
		t.Fatalf("decode: %v", err)
	}
	domainID := mustMapInt64(t, domainBody["domain"].(map[string]any), "id", "ID")

	// List domains
	listResp := get(t, client, ts.URL+"/api/me/mailcow/domains")
	if listResp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d", listResp.StatusCode)
	}
	var listBody map[string]any
	decodeBody(t, listResp, &listBody)
	domains := listBody["domains"].([]any)
	if len(domains) != 1 {
		t.Fatalf("expected 1 domain, got %d", len(domains))
	}

	if domains[0].(map[string]any)["MailcowActive"] != false || domains[0].(map[string]any)["QuotaMB"] != float64(1024) {
		t.Fatalf("domain activated before confirmation or quota bypassed: %#v", domains[0])
	}
	worker := jobs.NewWorker(store, server.cfg.AgentClient, slog.Default(), server.cfg.JobSecrets)
	if err := worker.ProcessOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	confirmed, err := store.MailcowDomains().ByID(context.Background(), domainID)
	if err != nil || !confirmed.MailcowActive {
		t.Fatalf("not confirmed: %+v %v", confirmed, err)
	}

	// Create mailbox
	createMbReq, _ := http.NewRequestWithContext(context.Background(), http.MethodPost, ts.URL+"/api/me/mailcow/mailboxes", bytes.NewReader([]byte(
		`{"mailcow_domain_id":`+strconv.FormatInt(domainID, 10)+`,"local_part":"admin","display_name":"Admin","password":"securepass123","quota_mb":99999}`,
	)))
	createMbReq.Header.Set("Content-Type", "application/json")
	createMbReq.Header.Set("X-CSRF-Token", csrfToken)
	createMbResp, err := client.Do(createMbReq)
	if err != nil {
		t.Fatalf("create mailbox request: %v", err)
	}
	defer createMbResp.Body.Close()
	if createMbResp.StatusCode != http.StatusAccepted {
		raw, _ := io.ReadAll(createMbResp.Body)
		t.Fatalf("expected 202, got %d body=%s", createMbResp.StatusCode, string(raw))
	}

	var mailboxJob struct {
		JobID int64 `json:"job_id"`
	}
	decodeBody(t, createMbResp, &mailboxJob)
	queued, err := store.Jobs().ByID(context.Background(), mailboxJob.JobID)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(queued.Payload, `"quota_mb":256`) || strings.Contains(queued.Payload, "securepass123") || !strings.Contains(queued.Payload, `"password":"enc:v1:`) {
		t.Fatal("mailbox job did not persist an encrypted password")
	}

	// List mailboxes
	listMbResp := get(t, client, ts.URL+"/api/me/mailcow/mailboxes")
	if listMbResp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d", listMbResp.StatusCode)
	}

	// Verify jobs were created
	row := db.QueryRow(`SELECT COUNT(1) FROM jobs WHERE payload LIKE '%mailcow_%'`)
	var count int
	if err := row.Scan(&count); err != nil {
		t.Fatalf("count jobs: %v", err)
	}
	if count < 2 {
		t.Fatalf("expected at least 2 mailcow jobs, got %d", count)
	}
}

func TestMailcowForwardingBranch(t *testing.T) {
	t.Parallel()

	db := mustOpenTestDB(t)
	store := sqlite.NewStore(db)
	seedAuthFixture(t, db)

	// Enable mailcow + add a mailcow domain
	execSQL(t, db, `INSERT INTO feature_toggles (tenant_id, feature_name, enabled) VALUES (1, 'mailcow', 1)`)
	execSQL(t, db, `INSERT INTO mailcow_domains (tenant_id, domain_name) VALUES (1, 'example.com')`)
	execSQL(t, db, `INSERT INTO sites (id,tenant_id,name,path) VALUES (99,1,'mail','/srv/clients/client1');
		INSERT INTO domains (site_id,hostname,verified,verification_status,proof_checked_at)
		VALUES (99,'example.com',TRUE,'verified',unixepoch())`)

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

	// Create forwarding rule — should enqueue mailcow_sync_aliases
	createReq, _ := http.NewRequestWithContext(context.Background(), http.MethodPost, ts.URL+"/api/me/email-forwarding-rules", bytes.NewReader([]byte(`{"source":"info@example.com","destination":"admin@example.com"}`)))
	createReq.Header.Set("Content-Type", "application/json")
	createReq.Header.Set("X-CSRF-Token", csrfToken)
	createResp, err := client.Do(createReq)
	if err != nil {
		t.Fatalf("create forwarding request: %v", err)
	}
	defer createResp.Body.Close()
	if createResp.StatusCode != http.StatusAccepted {
		raw, _ := io.ReadAll(createResp.Body)
		t.Fatalf("expected 202, got %d body=%s", createResp.StatusCode, string(raw))
	}

	// Verify that mailcow_sync_aliases job was created
	row := db.QueryRow(`SELECT COUNT(1) FROM jobs WHERE payload LIKE '%mailcow_sync_aliases%'`)
	var count int
	if err := row.Scan(&count); err != nil {
		t.Fatalf("count jobs: %v", err)
	}
	if count < 1 {
		t.Fatalf("expected mailcow_sync_aliases job, got %d", count)
	}
}

func TestClientPasswordChange(t *testing.T) {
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

	// An authenticated client may still have a legacy hash when changing passwords.
	execSQL(t, db, "UPDATE users SET password_hash = ? WHERE username = 'client1'", testLegacyClientHash)
	badRequest := httptest.NewRequest(http.MethodPost, "/api/me/password", strings.NewReader(
		`{"current_password":"wrong","new_password":"new-secure-pass-123"}`))
	badRequest.Header.Set("X-CSRF-Token", csrfToken)
	for _, cookie := range loginResp.Cookies() {
		badRequest.AddCookie(cookie)
	}
	denied := httptest.NewRecorder()
	server.Handler().ServeHTTP(denied, badRequest)
	if denied.Code != http.StatusUnauthorized {
		t.Fatalf("password change accepted wrong current password: %d", denied.Code)
	}

	// Change password
	changeReq, _ := http.NewRequestWithContext(context.Background(), http.MethodPost, ts.URL+"/api/me/password", bytes.NewReader([]byte(`{"current_password":"secret-client1","new_password":"new-secure-pass-123"}`)))
	changeReq.Header.Set("Content-Type", "application/json")
	changeReq.Header.Set("X-CSRF-Token", csrfToken)
	changeResp, err := client.Do(changeReq)
	if err != nil {
		t.Fatalf("change password request: %v", err)
	}
	defer changeResp.Body.Close()
	if changeResp.StatusCode != http.StatusOK {
		raw, _ := io.ReadAll(changeResp.Body)
		t.Fatalf("expected 200, got %d body=%s", changeResp.StatusCode, string(raw))
	}

	user, err := store.Users().ByUsername(t.Context(), "client1")
	if err != nil {
		t.Fatal(err)
	}
	if ok, rehash := auth.VerifyPassword(user.PasswordHash, "new-secure-pass-123"); !ok || rehash {
		t.Fatalf("changed password verification = %t, %t", ok, rehash)
	}

	// Verify new password works
	client2 := newTestClient(t)
	loginResp2 := postJSON(t, client2, ts.URL+"/api/auth/login", map[string]any{
		"username": "client1",
		"password": "new-secure-pass-123",
	})
	if loginResp2.StatusCode != http.StatusOK {
		t.Fatalf("expected login with new password 200, got %d", loginResp2.StatusCode)
	}
}

func TestAdminPasswordResetFlow(t *testing.T) {
	t.Parallel()

	db := mustOpenTestDB(t)
	store := sqlite.NewStore(db)
	seedAuthFixture(t, db)

	server := NewServer(store, Config{DisableAdminMFA: true, SessionTTL: time.Hour, CookieSecure: false})
	ts := httptest.NewServer(server.Handler())
	t.Cleanup(ts.Close)

	// Admin logs in and generates reset token
	adminClient := newTestClient(t)
	loginResp := postJSON(t, adminClient, ts.URL+"/api/auth/login", map[string]any{
		"username": "admin",
		"password": "secret-admin",
	})
	if loginResp.StatusCode != http.StatusOK {
		t.Fatalf("expected admin login 200, got %d", loginResp.StatusCode)
	}
	var loginBody map[string]any
	decodeBody(t, loginResp, &loginBody)
	csrfToken, _ := loginBody["csrf_token"].(string)

	resetReq, _ := http.NewRequestWithContext(context.Background(), http.MethodPost, ts.URL+"/api/admin/password-reset", bytes.NewReader([]byte(`{"target_user_id":1}`)))
	resetReq.Header.Set("Content-Type", "application/json")
	resetReq.Header.Set("X-CSRF-Token", csrfToken)
	resetResp, err := adminClient.Do(resetReq)
	if err != nil {
		t.Fatalf("reset request: %v", err)
	}
	defer resetResp.Body.Close()
	if resetResp.StatusCode != http.StatusOK {
		raw, _ := io.ReadAll(resetResp.Body)
		t.Fatalf("expected 200, got %d body=%s", resetResp.StatusCode, string(raw))
	}
	var resetBody map[string]any
	if err := json.NewDecoder(resetResp.Body).Decode(&resetBody); err != nil {
		t.Fatalf("decode: %v", err)
	}
	resetToken, _ := resetBody["reset_token"].(string)
	if resetToken == "" {
		t.Fatal("expected reset_token in response")
	}

	// Use the reset token (no auth required)
	useResetResp := postJSON(t, &http.Client{}, ts.URL+"/api/auth/reset-password", map[string]any{
		"token":        resetToken,
		"new_password": "reset-password-456",
	})
	if useResetResp.StatusCode != http.StatusOK {
		raw, _ := io.ReadAll(useResetResp.Body)
		t.Fatalf("expected 200, got %d body=%s", useResetResp.StatusCode, string(raw))
	}

	// Verify new password works
	client := newTestClient(t)
	finalLogin := postJSON(t, client, ts.URL+"/api/auth/login", map[string]any{
		"username": "client1",
		"password": "reset-password-456",
	})
	if finalLogin.StatusCode != http.StatusOK {
		t.Fatalf("expected login with reset password 200, got %d", finalLogin.StatusCode)
	}
}

func TestTenantSuspension(t *testing.T) {
	db := mustOpenTestDB(t)
	store := sqlite.NewStore(db)
	seedAuthFixture(t, db)
	execSQL(t, db, `INSERT INTO mailcow_domains (id,tenant_id,domain_name) VALUES (11,1,'owned.test'),(22,2,'foreign.test');
 INSERT INTO mailcow_mailboxes (tenant_id,mailcow_domain_id,local_part) VALUES (1,11,'owned'),(2,22,'foreign');`)

	server := NewServer(store, Config{DisableAdminMFA: true, SessionTTL: time.Hour, CookieSecure: false})
	ts := httptest.NewServer(server.Handler())
	t.Cleanup(ts.Close)

	// Admin suspends tenant 1
	adminClient := newTestClient(t)
	loginResp := postJSON(t, adminClient, ts.URL+"/api/auth/login", map[string]any{
		"username": "admin",
		"password": "secret-admin",
	})
	if loginResp.StatusCode != http.StatusOK {
		t.Fatalf("expected admin login 200, got %d", loginResp.StatusCode)
	}
	var loginBody map[string]any
	decodeBody(t, loginResp, &loginBody)
	csrfToken, _ := loginBody["csrf_token"].(string)

	suspendReq, _ := http.NewRequestWithContext(context.Background(), http.MethodPost, ts.URL+"/api/admin/tenants/status", bytes.NewReader([]byte(`{"tenant_id":1,"status":"suspended"}`)))
	suspendReq.Header.Set("Content-Type", "application/json")
	suspendReq.Header.Set("X-CSRF-Token", csrfToken)
	suspendResp, err := adminClient.Do(suspendReq)
	if err != nil {
		t.Fatalf("suspend request: %v", err)
	}
	defer suspendResp.Body.Close()
	if suspendResp.StatusCode != http.StatusAccepted {
		raw, _ := io.ReadAll(suspendResp.Body)
		t.Fatalf("expected 202, got %d body=%s", suspendResp.StatusCode, raw)
	}
	ctx := context.Background()
	var calls atomic.Int32
	agent := agenttest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var input agentclient.ExecuteRequest
		if err := json.NewDecoder(r.Body).Decode(&input); err != nil || input.Tenant != "t0000000000000001" || input.Action != "set_tenant_suspension" {
			t.Errorf("unexpected suspension request: %+v %v", input, err)
		}
		call := calls.Add(1)
		var service struct {
			Suspended bool
			JobID     int64 `json:"job_id"`
			UnixUID   int64 `json:"unix_uid"`
			Domains   []struct {
				Name      string
				Mailboxes []struct{ Address string }
			}
		}
		if err := json.Unmarshal(input.Payload, &service); err != nil || service.JobID != input.JobID || service.UnixUID != 20000 ||
			len(service.Domains) != 1 || service.Domains[0].Name != "owned.test" ||
			len(service.Domains[0].Mailboxes) != 1 || service.Domains[0].Mailboxes[0].Address != "owned@owned.test" ||
			service.Suspended != (call < 3) {
			t.Errorf("unexpected tenant service inventory: %+v %v", service, err)
		}
		if call == 1 {
			_, _ = io.WriteString(w, `{"status":"error"}`)
			return
		}
		_, _ = io.WriteString(w, `{"status":"ok","output":"applied"}`)
	}))
	defer agent.Close()
	tenant, err := store.Tenants().ByID(ctx, 1)
	if err != nil || tenant.Status != "active" {
		t.Fatalf("status changed before confirmation: %s %v", tenant.Status, err)
	}
	worker := jobs.NewWorker(store, agentclient.New(agent.URL, "token"), slog.Default(), nil)
	if err := worker.ProcessOnce(ctx); err != nil {
		t.Fatal(err)
	}

	tenant, err = store.Tenants().ByID(ctx, 1)
	if err != nil || tenant.Status != "active" {
		t.Fatalf("an unconfirmed response suspended the tenant: %v %v", tenant, err)
	}
	execSQL(t, db, `UPDATE jobs SET next_run_at=CURRENT_TIMESTAMP WHERE status='pending'`)
	if err := worker.ProcessOnce(ctx); err != nil {
		t.Fatal(err)
	}

	// Client1 should now be blocked
	clientHttp := newTestClient(t)
	clientLogin := postJSON(t, clientHttp, ts.URL+"/api/auth/login", map[string]any{
		"username": "client1",
		"password": "secret-client1",
	})
	if clientLogin.StatusCode != http.StatusOK {
		t.Fatalf("expected login 200 (session created), got %d", clientLogin.StatusCode)
	}
	meResp := get(t, clientHttp, ts.URL+"/api/me")
	if meResp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for suspended tenant, got %d", meResp.StatusCode)
	}
	restoreReq, _ := http.NewRequestWithContext(ctx, http.MethodPost, ts.URL+"/api/admin/tenants/status", strings.NewReader(`{"tenant_id":1,"status":"active"}`))
	restoreReq.Header.Set("Content-Type", "application/json")
	restoreReq.Header.Set("X-CSRF-Token", csrfToken)
	restoreResp, err := adminClient.Do(restoreReq)
	if err != nil {
		t.Fatal(err)
	}
	restoreResp.Body.Close()
	if restoreResp.StatusCode != http.StatusAccepted {
		t.Fatalf("restore enqueue returned %d", restoreResp.StatusCode)
	}
	if err := worker.ProcessOnce(ctx); err != nil {
		t.Fatal(err)
	}
	restored := get(t, clientHttp, ts.URL+"/api/me")
	defer restored.Body.Close()
	if restored.StatusCode != http.StatusOK {
		t.Fatalf("restored tenant status %d", restored.StatusCode)
	}

}

func TestSiteLimitEnforcement(t *testing.T) {
	t.Parallel()

	db := mustOpenTestDB(t)
	store := sqlite.NewStore(db)
	seedAuthFixture(t, db)

	// Set max_sites limit to 1
	execSQL(t, db, `INSERT INTO tenant_plans (tenant_id, plan_id, max_sites) VALUES (1, 1, 1)`)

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

	// First site should succeed
	req1, _ := http.NewRequestWithContext(context.Background(), http.MethodPost, ts.URL+"/api/me/sites", bytes.NewReader([]byte(`{"name":"site1"}`)))
	req1.Header.Set("Content-Type", "application/json")
	req1.Header.Set("X-CSRF-Token", csrfToken)
	resp1, err := client.Do(req1)
	if err != nil {
		t.Fatalf("first site request: %v", err)
	}
	defer resp1.Body.Close()
	if resp1.StatusCode != http.StatusCreated {
		raw, _ := io.ReadAll(resp1.Body)
		t.Fatalf("expected 201 for first site, got %d body=%s", resp1.StatusCode, string(raw))
	}

	// Second site should be blocked by limit
	req2, _ := http.NewRequestWithContext(context.Background(), http.MethodPost, ts.URL+"/api/me/sites", bytes.NewReader([]byte(`{"name":"site2"}`)))
	req2.Header.Set("Content-Type", "application/json")
	req2.Header.Set("X-CSRF-Token", csrfToken)
	resp2, err := client.Do(req2)
	if err != nil {
		t.Fatalf("second site request: %v", err)
	}
	defer resp2.Body.Close()
	if resp2.StatusCode != http.StatusForbidden {
		raw, _ := io.ReadAll(resp2.Body)
		t.Fatalf("expected 403 for second site (limit=1), got %d body=%s", resp2.StatusCode, string(raw))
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
		agent_id INTEGER,
  system_id TEXT NOT NULL UNIQUE,
  unix_uid INTEGER NOT NULL UNIQUE,
  service_status_job_id INTEGER NOT NULL DEFAULT 0,
		reseller_id TEXT NOT NULL DEFAULT 'operator',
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
 impersonator_id INTEGER NOT NULL DEFAULT 0,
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
        ip TEXT NOT NULL DEFAULT '',
        user_agent TEXT NOT NULL DEFAULT '',
        request_id TEXT NOT NULL DEFAULT '',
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
		runtime TEXT NOT NULL DEFAULT 'static',
		runtime_version TEXT NOT NULL DEFAULT '',
        deployment_status TEXT NOT NULL DEFAULT 'draft',
        routing_retry_at BIGINT NOT NULL DEFAULT 0,
		created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
		updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
	);
	CREATE TABLE domains (
 proof_checked_at INTEGER NOT NULL DEFAULT 0,
 proof_missing_since INTEGER NOT NULL DEFAULT 0,
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		site_id INTEGER NOT NULL,
		hostname TEXT NOT NULL,
		dns_status TEXT NOT NULL DEFAULT 'unknown',
		active INTEGER NOT NULL DEFAULT 1,
		verified BOOLEAN NOT NULL DEFAULT FALSE,
        verification_token TEXT NOT NULL DEFAULT '',
        verification_status TEXT NOT NULL DEFAULT 'pending',
        checked_at BIGINT NOT NULL DEFAULT 0,
        claim_expires_at BIGINT NOT NULL DEFAULT 0,
        routing TEXT NOT NULL DEFAULT '{}',
        routing_revision BIGINT NOT NULL DEFAULT 0,
        routing_applied BIGINT NOT NULL DEFAULT 0,
		created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
		updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
	);
 CREATE UNIQUE INDEX verified_hostname ON domains(lower(hostname)) WHERE verified;
 CREATE UNIQUE INDEX domains_site_hostname ON domains(site_id,lower(hostname));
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
            lease_until DATETIME,
            worker_id TEXT,
            idempotency_key TEXT UNIQUE,
		started_at DATETIME,
		finished_at DATETIME,
		error TEXT,
		created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
		updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
		node_id INTEGER,
		placement_generation INTEGER
	);
	CREATE TABLE feature_toggles (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		tenant_id INTEGER NOT NULL,
		feature_name TEXT NOT NULL,
		enabled INTEGER NOT NULL DEFAULT 1,
		limit_value INTEGER,
		created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
		updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
		UNIQUE(tenant_id, feature_name)
	);
	CREATE TABLE mailcow_domains (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		tenant_id INTEGER NOT NULL,
		domain_name TEXT NOT NULL UNIQUE,
		mailcow_active INTEGER NOT NULL DEFAULT 1,
 dns_provider TEXT NOT NULL DEFAULT 'manual',
 dns_token TEXT NOT NULL DEFAULT '',
 ownership_override INTEGER NOT NULL DEFAULT 0,
		max_mailboxes INTEGER NOT NULL DEFAULT 10,
		max_aliases INTEGER NOT NULL DEFAULT 50,
		quota_mb INTEGER NOT NULL DEFAULT 1024,
		created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
		updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
	);
	CREATE TABLE mailcow_managed_aliases (domain_id INTEGER, source TEXT, mailcow_id INTEGER);
 CREATE TABLE password_reset_tokens (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		user_id INTEGER NOT NULL,
		token TEXT NOT NULL UNIQUE,
		expires_at DATETIME NOT NULL,
		used INTEGER NOT NULL DEFAULT 0,
		created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
	);
	CREATE TABLE recovery_codes (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		user_id INTEGER NOT NULL,
		code_hash TEXT NOT NULL,
		used INTEGER NOT NULL DEFAULT 0,
		created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
	);
	CREATE TABLE resource_usage (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		tenant_id INTEGER NOT NULL,
		disk_bytes INTEGER NOT NULL DEFAULT 0,
        disk_limit_bytes BIGINT NOT NULL DEFAULT 0,
		container_count INTEGER NOT NULL DEFAULT 0,
		measured_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
	);
	CREATE TABLE webhooks (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		tenant_id INTEGER NOT NULL,
		url TEXT NOT NULL,
		events TEXT NOT NULL DEFAULT 'job.succeeded,job.failed',
		secret TEXT NOT NULL,
		active INTEGER NOT NULL DEFAULT 1,
		created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
		updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
	);
	CREATE TABLE agents (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		name TEXT NOT NULL UNIQUE,
		url TEXT NOT NULL,
		token TEXT NOT NULL,
		status TEXT NOT NULL DEFAULT 'active',
		state TEXT NOT NULL DEFAULT 'enabled',
		region TEXT NOT NULL DEFAULT 'default',
		arch TEXT NOT NULL DEFAULT '',
		host_mode TEXT NOT NULL DEFAULT '',
		public_ipv4 TEXT NOT NULL DEFAULT '',
		public_ipv6 TEXT NOT NULL DEFAULT '',
		ingress_endpoint TEXT NOT NULL DEFAULT '',
		backup_target_json TEXT NOT NULL DEFAULT '',
		capabilities_json TEXT NOT NULL DEFAULT '[]',
		capacity_cpu_millicores INTEGER NOT NULL DEFAULT 0,
		capacity_ram_mb INTEGER NOT NULL DEFAULT 0,
		capacity_disk_mb INTEGER NOT NULL DEFAULT 0,
		capacity_max_tenants INTEGER NOT NULL DEFAULT 0,
		reserved_cpu_millicores INTEGER NOT NULL DEFAULT 0,
		reserved_ram_mb INTEGER NOT NULL DEFAULT 0,
		reserved_disk_mb INTEGER NOT NULL DEFAULT 0,
		reserved_tenants INTEGER NOT NULL DEFAULT 0,
		agent_build TEXT NOT NULL DEFAULT '',
		protocol_version TEXT NOT NULL DEFAULT '',
		tls_san TEXT NOT NULL DEFAULT '',
		spki_pins_json TEXT NOT NULL DEFAULT '[]',
		signing_key_id TEXT NOT NULL DEFAULT '',
		secondary_signing_key_id TEXT NOT NULL DEFAULT '',
		secondary_token_enc TEXT NOT NULL DEFAULT '',
		last_seen_at DATETIME,
		created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
		updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
	);
	CREATE TABLE tenant_placements (
		tenant_id INTEGER PRIMARY KEY,
		web_node_id INTEGER,
		db_node_id INTEGER,
		mail_node_id INTEGER,
		generation INTEGER NOT NULL DEFAULT 1,
		pinned BOOLEAN NOT NULL DEFAULT FALSE,
		state TEXT NOT NULL DEFAULT 'active',
		created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
		updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
	);
	CREATE TABLE tenant_migrations (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		tenant_id INTEGER NOT NULL,
		source_node_id INTEGER,
		target_node_id INTEGER NOT NULL,
		status TEXT NOT NULL DEFAULT 'planned',
		placement_generation INTEGER NOT NULL DEFAULT 1,
		reserved_cpu_millicores INTEGER NOT NULL DEFAULT 0,
		reserved_ram_mb INTEGER NOT NULL DEFAULT 0,
		reserved_disk_mb INTEGER NOT NULL DEFAULT 0,
		reserved_tenants INTEGER NOT NULL DEFAULT 1,
		current_job_id INTEGER,
		bundle_sha256 TEXT NOT NULL DEFAULT '',
		bundle_bytes INTEGER NOT NULL DEFAULT 0,
		error TEXT NOT NULL DEFAULT '',
		actor_id INTEGER,
		idempotency_key TEXT UNIQUE,
		created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
		updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
		completed_at DATETIME
	);
	CREATE TABLE managed_databases (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		tenant_id INTEGER NOT NULL,
		db_name TEXT NOT NULL UNIQUE,
		size_limit_mb INTEGER NOT NULL DEFAULT 256,
		status TEXT NOT NULL DEFAULT 'active',
		created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
		updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
	);
	CREATE TABLE managed_database_users (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		tenant_id INTEGER NOT NULL,
		username TEXT NOT NULL UNIQUE,
		status TEXT NOT NULL DEFAULT 'active',
		created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
		updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
	);
	CREATE TABLE managed_database_grants (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		database_id INTEGER NOT NULL,
		user_id INTEGER NOT NULL,
		privilege TEXT NOT NULL DEFAULT 'ALL',
		created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
		UNIQUE(database_id, user_id)
	);
	CREATE TABLE backup_log (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		type TEXT NOT NULL,
		path TEXT NOT NULL,
		size_bytes INTEGER NOT NULL DEFAULT 0,
		status TEXT NOT NULL DEFAULT 'ok',
		created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
	);
	CREATE TABLE mailcow_mailboxes (
 provision_confirmed INTEGER NOT NULL DEFAULT FALSE,
		credentials_reset_required BOOLEAN NOT NULL DEFAULT FALSE,
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		tenant_id INTEGER NOT NULL,
		mailcow_domain_id INTEGER NOT NULL,
		local_part TEXT NOT NULL,
		display_name TEXT NOT NULL DEFAULT '',
		quota_mb INTEGER NOT NULL DEFAULT 256,
		active INTEGER NOT NULL DEFAULT 1,
		created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
		updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
		UNIQUE(mailcow_domain_id, local_part)
	);
	`)

	for _, name := range []string{"0026_tenant_drift.sql", "0029_plans.sql", "0030_billing.sql", "0035_stripe.sql", "0036_postgres_cleanup.sql", "0037_drift_recreation.sql", "0038_runtime_budget.sql", "0043_site_environment.sql", "0048_cron.sql", "0044_manual_dns_records.sql", "0054_wordpress.sql", "0055_wordpress_updates.sql", "0056_wordpress_staging.sql"} {
		raw, err := os.ReadFile("../../migrations/" + name)
		if err != nil {
			t.Fatal(err)
		}
		execSQL(t, db, string(raw))
	}

	execSQL(t, db, `INSERT INTO tenants (id, client_name, linux_user, base_path, system_id, unix_uid) VALUES (1, 'tenant-one', 'client1', '/srv/clients/client1', 't0000000000000001', 20000)`)
	execSQL(t, db, `INSERT INTO tenants (id, client_name, linux_user, base_path, system_id, unix_uid) VALUES (2, 'tenant-two', 'client2', '/srv/clients/client2', 't0000000000000002', 20001)`)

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

func jobTestKey(t *testing.T) *secretbox.Box {
	t.Helper()
	key, err := secretbox.ParseKey(strings.Repeat("ab", 32))
	if err != nil {
		t.Fatal(err)
	}
	return key
}
