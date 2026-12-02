package api

import (
	"bytes"
	"crypto/rand"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/emanuele/hostkit/backend/internal/alerting"
	"github.com/emanuele/hostkit/backend/internal/apikeys"
	"github.com/emanuele/hostkit/backend/internal/auth"
	"github.com/emanuele/hostkit/backend/internal/storage/postgres"
	"github.com/emanuele/hostkit/backend/internal/storage/repository"
	"github.com/emanuele/hostkit/backend/internal/storage/sqlite"
	"github.com/emanuele/hostkit/backend/internal/storage/sqlite/migrator"
)

type keyFixture struct {
	db                                  *sql.DB
	store                               repository.Store
	handler                             http.Handler
	cfg                                 apikeys.Config
	user, other, admin                  repository.User
	session, otherSession, adminSession repository.Session
	foreignSite                         int64
}

const fixtureKeyPassword = "api-key-step-up-fixture"

func setupAPIKeyTest(t *testing.T, pg bool) keyFixture {
	t.Helper()
	driver, dir := "sqlite", "migrations"
	dsn := "file:" + filepath.Join(t.TempDir(), "keys.db") + "?_pragma=foreign_keys(1)&_pragma=busy_timeout(10000)"
	if pg {
		driver, dir = "postgres", "migrations-pg"
		dsn = os.Getenv("HOSTKIT_TEST_PG_DSN")
		if dsn == "" {
			t.Skip("set HOSTKIT_TEST_PG_DSN to a disposable PostgreSQL database")
		}
		adminDB, err := sql.Open(driver, dsn)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { adminDB.Close() })
		schema := "hostkit_api_keys_" + strings.ToLower(rand.Text())
		if _, err := adminDB.Exec("CREATE SCHEMA " + schema); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if _, err := adminDB.Exec("DROP SCHEMA " + schema + " CASCADE"); err != nil {
				t.Error(err)
			}
		})
		config, err := url.Parse(dsn)
		if err != nil {
			t.Fatal(err)
		}
		q := config.Query()
		q.Set("search_path", schema)
		config.RawQuery = q.Encode()
		dsn = config.String()
	}
	db, err := sql.Open(driver, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	if err := migrator.Apply(db, os.DirFS("../../"+dir), pg); err != nil {
		t.Fatal(err)
	}
	var store repository.Store = sqlite.NewStore(db)
	if pg {
		store = postgres.NewStore(db)
	}
	cfg := apikeys.Config{Pepper: bytes.Repeat([]byte{31}, 32), MaxActive: 2, MaxRate: 300}
	s := NewServer(store, Config{APIKeys: cfg, DisableAdminMFA: true, TrustedProxyCIDRs: "192.0.2.0/24", BackupsEnabled: true})
	s.ConfigureOperations(store.Operations(), alerting.New(time.Hour, nil))
	ctx := t.Context()
	hash, err := auth.HashPassword(fixtureKeyPassword)
	if err != nil {
		t.Fatal(err)
	}
	account := func(name string, role repository.Role) (repository.User, repository.Session) {
		var tenantID *int64
		if role == repository.RoleClient {
			tenant, err := store.Tenants().Create(ctx, repository.Tenant{ClientName: name, Status: "active"})
			if err != nil {
				t.Fatal(err)
			}
			tenantID = &tenant.ID
		}
		user, err := store.Users().Create(ctx, repository.User{Username: name, Role: role, TenantID: tenantID, PasswordHash: hash, Status: "active"})
		if err != nil {
			t.Fatal(err)
		}
		session, err := store.Sessions().Create(ctx, repository.Session{
			UserID: user.ID, TokenID: "key-test-session-" + name, CSRFToken: "key-test-csrf",
			ExpiresAt: time.Now().Add(time.Hour),
		})
		if err != nil {
			t.Fatal(err)
		}
		return user, session
	}
	user, session := account("keys-owner", repository.RoleClient)
	other, otherSession := account("keys-other", repository.RoleClient)
	admin, adminSession := account("keys-admin", repository.RoleAdmin)
	foreignSite, err := store.Sites().Create(ctx, repository.Site{TenantID: *other.TenantID, Name: "foreign", Path: "/public/www", Metadata: "{}"})
	if err != nil {
		t.Fatal(err)
	}
	return keyFixture{db, store, s.Handler(), cfg, user, other, admin, session, otherSession, adminSession, foreignSite.ID}
}

func (f keyFixture) call(method, path string, session *repository.Session, key, body, forwarded string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if session != nil {
		req.AddCookie(&http.Cookie{Name: sessionCookieName, Value: session.TokenID})
		req.Header.Set(csrfHeaderName, session.CSRFToken)
	}
	if key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	if forwarded != "" {
		req.Header.Set("X-Forwarded-For", forwarded)
	}
	out := httptest.NewRecorder()
	f.handler.ServeHTTP(out, req)
	return out
}

func expectKeyStatus(t *testing.T, out *httptest.ResponseRecorder, status int, code string) {
	t.Helper()
	if out.Code != status || (code != "" && !strings.Contains(out.Body.String(), `"code":"`+code+`"`)) {
		t.Errorf("expected %d %s, got %d %s", status, code, out.Code, out.Body.String())
	}
}

func (f keyFixture) issue(t *testing.T, user repository.User, session repository.Session, scopes []string, rate int, expiry *time.Time, cidrs ...string) (repository.APIKey, string) {
	t.Helper()
	token, prefix, secret := apikeys.Generate()
	key, err := f.store.APIKeys().Create(t.Context(), repository.APIKey{
		UserID: user.ID, TenantID: user.TenantID, Name: "test integration", Prefix: prefix,
		SecretHash: apikeys.Digest(f.cfg.Pepper, secret), Scopes: scopes, RateLimit: rate,
		ExpiresAt: expiry, IPAllowlist: cidrs,
	}, user.PasswordHash, session.TokenID, 200)
	if err != nil {
		t.Fatal(err)
	}
	return key, token
}

func TestEveryRegisteredRouteHasExplicitKeyPolicy(t *testing.T) {
	mux := NewServer(nil, Config{}).routes()
	for pattern := range mux.patterns {
		if mux.policies[pattern] == nil {
			t.Errorf("route %q does not declare an API key policy", pattern)
		}
	}
	if len(mux.policies) != len(mux.patterns) {
		t.Fatal("API key policy registry does not match mux")
	}
}

func TestKeyRouteAuthorization(t *testing.T) {
	f := setupAPIKeyTest(t, false)
	_, read := f.issue(t, f.user, f.session, []string{apikeys.Read}, 300, nil)
	_, deploy := f.issue(t, f.user, f.session, []string{apikeys.Deploy}, 300, nil)
	_, write := f.issue(t, f.user, f.session, []string{apikeys.SitesWrite}, 300, nil)
	_, adminRead := f.issue(t, f.admin, f.adminSession, []string{apikeys.AdminRead}, 300, nil)
	_, adminWrite := f.issue(t, f.admin, f.adminSession, []string{apikeys.AdminWrite}, 300, nil)
	foreign := fmt.Sprintf("/api/me/sites/%d", f.foreignSite)

	for _, tc := range []struct {
		method, path, key string
		want              int
		code              string
	}{
		{GET, "/api/me/sites", read, 200, ""},
		{GET, "/api/me/sites", deploy, 403, "scope_forbidden"},
		{GET, "/api/me/sites", write, 403, "scope_forbidden"},
		{POST, "/api/me/sites", deploy, 403, "scope_forbidden"},
		{POST, "/api/me/sites/deploy", write, 403, "scope_forbidden"},
		{POST, "/api/me/sites/deploy", deploy, 409, ""},
		{POST, foreign + "/deploy", deploy, 404, ""},
		{GET, foreign + "/status", read, 404, ""},
		{DELETE, foreign, write, 404, ""},
		{GET, "/api/me/domains/999/dns-status", read, 404, ""},
		{GET, "/api/me/jobs/999", read, 404, ""},
		{GET, "/api/me/billing", read, 403, "scope_forbidden"},
		{GET, "/api/admin/jobs", read, 403, "key_not_permitted"},
		{GET, "/api/admin/jobs", adminRead, 200, ""},
		{GET, "/api/admin/tenants", adminRead, 200, ""},
		{GET, "/api/admin/plans", adminRead, 200, ""},
		{GET, "/api/admin/health", adminRead, 200, ""},
		{GET, "/api/admin/jobs", adminWrite, 403, "scope_forbidden"},
		{POST, "/api/admin/jobs", adminRead, 403, "key_not_permitted"},
		{GET, "/api/admin/tenants/1", adminRead, 403, "key_not_permitted"},
		{GET, "/api/me/sites", adminRead, 403, "key_not_permitted"},
		{GET, "/api/me/profile", read, 403, "key_not_permitted"},
		{POST, "/api/me/password", read, 403, "key_not_permitted"},
		{POST, "/api/me/sftp/password", read, 403, "key_not_permitted"},
		{GET, "/api/me/ssh-keys", read, 403, "key_not_permitted"},
		{POST, "/api/auth/login", read, 403, "key_not_permitted"},
		{POST, "/api/auth/logout", read, 403, "key_not_permitted"},
		{POST, "/api/auth/reset-password", read, 403, "key_not_permitted"},
		{GET, "/api/auth/mfa/passkeys", read, 403, "key_not_permitted"},
		{POST, "/api/auth/mfa/recovery-codes", read, 403, "key_not_permitted"},
		{POST, "/api/me/billing/checkout", read, 403, "key_not_permitted"},
		{POST, "/api/me/billing/portal", read, 403, "key_not_permitted"},
		{GET, "/api/me/api-keys", read, 403, "key_not_permitted"},
		{POST, "/api/me/api-keys", read, 403, "key_not_permitted"},
		{DELETE, "/api/me/api-keys/1", read, 403, "key_not_permitted"},
		{POST, "/api/me/api-keys/revoke-all", read, 403, "key_not_permitted"},
		{GET, "/api/admin/api-keys", adminRead, 403, "key_not_permitted"},
		{DELETE, "/api/admin/api-keys/1", adminRead, 403, "key_not_permitted"},
		{POST, "/api/admin/tenants/1/api-keys/revoke-all", adminRead, 403, "key_not_permitted"},
		{POST, "/api/admin/impersonation/start", adminRead, 403, "key_not_permitted"},
		{POST, "/api/admin/tenants/status", adminRead, 403, "key_not_permitted"},
		{GET, "/api/me/future-route", read, 403, "key_not_permitted"},
	} {
		t.Run(tc.method+" "+tc.path+" "+tc.code, func(t *testing.T) {
			expectKeyStatus(t, f.call(tc.method, tc.path, nil, tc.key, "", ""), tc.want, tc.code)
		})
	}
}

func TestKeyAuthenticationAndAudit(t *testing.T) {
	f := setupAPIKeyTest(t, false)
	var log bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&log, nil)))
	t.Cleanup(func() { slog.SetDefault(old) })

	const canary = "CANARY_API_KEY_SECRET_32_BYTES!!"
	prefix := "canary2345"
	secret := base64.RawURLEncoding.EncodeToString([]byte(canary))
	token := "hk_live_" + prefix + "_" + secret
	key, err := f.store.APIKeys().Create(t.Context(), repository.APIKey{
		UserID: f.user.ID, TenantID: f.user.TenantID, Name: "canary", Prefix: prefix,
		SecretHash: apikeys.Digest(f.cfg.Pepper, []byte(canary)), Scopes: []string{apikeys.Deploy, apikeys.Read},
		RateLimit: 10, IPAllowlist: []string{"198.51.100.0/24"},
	}, f.user.PasswordHash, f.session.TokenID, 10)
	if err != nil {
		t.Fatal(err)
	}
	_, expired := f.issue(t, f.user, f.session, []string{apikeys.Read}, 60, ptr(time.Now().Add(-time.Hour)))
	limited, limitedToken := f.issue(t, f.user, f.session, []string{apikeys.Read}, 1, nil)
	revoked, revokedToken := f.issue(t, f.user, f.session, []string{apikeys.Read}, 60, nil)
	if _, err := f.store.APIKeys().Revoke(t.Context(), keyOwner(f.user), revoked.ID, f.user.ID); err != nil {
		t.Fatal(err)
	}
	_, _, newSecret := apikeys.Generate()
	unknown, _, _ := apikeys.Generate()
	wrong := "hk_live_" + prefix + "_" + base64.RawURLEncoding.EncodeToString(newSecret)
	for _, tc := range []struct {
		name, token, ip string
		session         *repository.Session
		want            int
		code            string
	}{
		{"unknown", unknown, "", nil, 401, "invalid_api_key"},
		{"wrong", wrong, "", nil, 401, "invalid_api_key"},
		{"expired", expired, "", nil, 401, "invalid_api_key"},
		{"revoked", revokedToken, "", nil, 401, "invalid_api_key"},
		{"cookie", token, "", &f.session, 400, "ambiguous_credentials"},
		{"bad IP", token, "198.51.100.24, 198.51.101.12", nil, 403, "ip_not_allowed"},
		{"bad IP repeated", token, "198.51.101.12", nil, 403, "ip_not_allowed"},
		{"valid", token, "198.51.100.24", nil, 200, ""},
		{"valid again", token, "198.51.100.25", nil, 200, ""},
		{"limited first use", limitedToken, "", nil, 200, ""},
		{"limited replay", limitedToken, "", nil, 429, "rate_limited"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out := f.call(GET, "/api/me/sites", tc.session, tc.token, "", tc.ip)
			expectKeyStatus(t, out, tc.want, tc.code)
			if tc.want == 429 && out.Header().Get("Retry-After") != "60" {
				t.Error("expected Retry-After for key limit")
			}
		})
	}
	unknownResponse := f.call(GET, "/api/me/sites", nil, unknown, "", "")
	if got := f.call(GET, "/api/me/sites", nil, wrong, "", ""); got.Body.String() != unknownResponse.Body.String() {
		t.Fatal("credential probes had different responses")
	}
	usage, err := f.store.APIKeys().ByPrefix(t.Context(), key.Prefix)
	if err != nil || usage.LastUsedAt == nil || usage.LastUsedIP != "198.51.100.24" {
		t.Errorf("usage was not throttled: %v", err)
	}
	out := f.call(GET, "/api/me/audit-logs", nil, token, "", "198.51.100.24")
	expectKeyStatus(t, out, 200, "")
	if !strings.Contains(out.Body.String(), `"via_api_key":{"id":`) {
		t.Error("audit response lacks public attribution")
	}
	ctx := t.Context()
	if _, err := f.store.Sites().Create(ctx, repository.Site{TenantID: *f.user.TenantID, Name: "integration", Path: "/public/www", Metadata: "{}"}); err != nil {
		t.Fatal(err)
	}
	queued := f.call(POST, "/api/me/sites/deploy", nil, token, "", "198.51.100.24")
	expectKeyStatus(t, queued, 202, "")
	var result struct {
		JobID int64 `json:"job_id"`
	}
	if err := json.Unmarshal(queued.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	job, err := f.store.Jobs().ByID(ctx, result.JobID)
	if err != nil || job.TenantID == nil || *job.TenantID != *f.user.TenantID || job.ActorID != f.user.ID {
		t.Fatalf("job did not use the stored owner: %v", err)
	}
	if strings.Contains(job.Payload, secret) || strings.Contains(job.Payload, canary) || strings.Contains(strings.ToLower(job.Payload), "authorization") {
		t.Fatal("job payload contains bearer material")
	}
	expectKeyStatus(t, f.call(GET, fmt.Sprintf("/api/me/jobs/%d", job.ID), nil, token, "", "198.51.100.24"), 200, "")
	_, other := f.issue(t, f.other, f.otherSession, []string{apikeys.Read}, 60, nil)
	expectKeyStatus(t, f.call(GET, fmt.Sprintf("/api/me/jobs/%d", job.ID), nil, other, "", ""), 404, "")

	entries, err := f.store.AuditLogs().ListRecent(t.Context(), 100)
	if err != nil {
		t.Fatal(err)
	}
	rejectedIP := 0
	for _, entry := range entries {
		if entry.ViaAPIKey != nil && entry.ViaAPIKey.ID == key.ID && entry.Action == "api_key.rejected" {
			rejectedIP++
		}
	}
	if rejectedIP != 1 {
		t.Errorf("rejected IP audit entries: %d", rejectedIP)
	}
	serialized, err := json.Marshal(entries)
	if err != nil || strings.Contains(string(serialized), secret) || strings.Contains(string(serialized), canary) ||
		strings.Contains(log.String(), secret) || strings.Contains(log.String(), canary) ||
		strings.Contains(out.Body.String(), secret) {
		t.Fatal("API key secret leaked")
	}
	if err := f.store.Tenants().ConfirmServiceStatus(t.Context(), *f.user.TenantID, 0, "suspended"); err != nil {
		t.Fatal(err)
	}
	expectKeyStatus(t, f.call(GET, "/api/me/sites", nil, token, "", "198.51.100.24"), 403, "tenant_unavailable")
	f.user.Status = "disabled"
	if _, err := f.store.Users().Update(t.Context(), f.user); err != nil {
		t.Fatal(err)
	}
	disabledKey, err := f.store.APIKeys().ByPrefix(t.Context(), limited.Prefix)
	if err != nil || disabledKey.RevokedAt == nil {
		t.Fatal("disabling a creator must persist revocation")
	}
	expectKeyStatus(t, f.call(GET, "/api/me/sites", nil, limitedToken, "", ""), 401, "invalid_api_key")
}

func TestAPIKeyManagementAndStorage(t *testing.T) {
	for _, pg := range []bool{false, true} {
		name := "SQLite"
		if pg {
			name = "PostgreSQL"
		}
		t.Run(name, func(t *testing.T) {
			f := setupAPIKeyTest(t, pg)
			const path = "/api/me/api-keys"
			create := func(session *repository.Session, body string) *httptest.ResponseRecorder {
				return f.call(POST, path, session, "", body, "")
			}
			withScopes := func(scopes string) string {
				return fmt.Sprintf(`{"name":"Integration","scopes":%s,"current_password":%q}`, scopes, fixtureKeyPassword)
			}
			for _, tc := range []struct {
				body string
				want int
				code string
			}{
				{`{"name":"Integration","scopes":["read"]}`, 403, "invalid_current_password"},
				{withScopes(`["admin:read"]`), 403, "scope_forbidden"},
				{withScopes(`["mail:write"]`), 403, "scope_forbidden"},
				{withScopes(`["dns:write"]`), 403, "scope_forbidden"},
				{withScopes(`["databases:write"]`), 403, "scope_forbidden"},
				{`{"name":"x","scopes":["read"],"expires_in_days":"never"}`, 400, "invalid_expiry"},
				{`{"name":"x","scopes":["read"],"expires_in_days":366}`, 400, "invalid_expiry"},
				{`{"name":"x","scopes":["read"],"rate_limit_per_minute":301}`, 400, "invalid_rate_limit"},
				{`{"name":"x","scopes":["read"],"ip_allowlist":["10.0.0.1/33"]}`, 400, "invalid_cidr"},
				{`{"name":"x","scopes":["read"],"tenant_id":2}`, 400, "invalid_key_input"},
			} {
				expectKeyStatus(t, create(&f.session, tc.body), tc.want, tc.code)
			}
			req := httptest.NewRequest(POST, path, strings.NewReader(withScopes(`["read"]`)))
			req.AddCookie(&http.Cookie{Name: sessionCookieName, Value: f.session.TokenID})
			out := httptest.NewRecorder()
			f.handler.ServeHTTP(out, req)
			expectKeyStatus(t, out, 403, "")
			created := create(&f.session, withScopes(`["read","deploy","read"]`))
			expectKeyStatus(t, created, 201, "")
			var result struct {
				Item   apiKeyView
				Secret string
			}
			if err := json.Unmarshal(created.Body.Bytes(), &result); err != nil || result.Secret == "" {
				t.Fatal("creation did not return the secret")
			}
			if result.Item.TenantID == nil || *result.Item.TenantID != *f.user.TenantID || result.Item.ExpiresAt == nil ||
				result.Item.RateLimit != 60 || strings.Join(result.Item.Scopes, ",") != "deploy,read" {
				t.Fatal("incorrect key defaults and owner")
			}
			expectKeyStatus(t, f.call(GET, "/api/me/sites", nil, result.Secret, "", ""), 200, "")
			listed := f.call(GET, path, &f.session, "", "", "")
			if strings.Contains(listed.Body.String(), result.Secret) || strings.Contains(listed.Body.String(), "secret_hash") {
				t.Fatal("inventory leaked secret material")
			}
			foreign := f.call(GET, path, &f.otherSession, "", "", "")
			if strings.Contains(foreign.Body.String(), result.Item.Prefix) {
				t.Fatal("foreign inventory showed the key")
			}
			idPath := fmt.Sprintf("%s/%d", path, result.Item.ID)
			expectKeyStatus(t, f.call(DELETE, idPath, &f.otherSession, "", "", ""), 204, "")
			expectKeyStatus(t, f.call(GET, "/api/me/sites", nil, result.Secret, "", ""), 200, "")
			expectKeyStatus(t, create(&f.session, withScopes(`["read"]`)), 201, "")
			expectKeyStatus(t, create(&f.session, withScopes(`["read"]`)), 409, "key_limit_reached")
			for _, route := range []struct{ method, path string }{
				{GET, "/api/admin/api-keys"}, {DELETE, fmt.Sprintf("/api/admin/api-keys/%d", result.Item.ID)},
				{POST, fmt.Sprintf("/api/admin/tenants/%d/api-keys/revoke-all", *f.other.TenantID)},
			} {
				expectKeyStatus(t, f.call(route.method, route.path, &f.session, "", "", ""), 403, "")
			}
			expectKeyStatus(t, create(&f.adminSession, withScopes(`["read"]`)), 403, "scope_forbidden")
			expectKeyStatus(t, create(&f.adminSession, withScopes(`["admin:read"]`)), 201, "")
			all := f.call(GET, "/api/admin/api-keys", &f.adminSession, "", "", "")
			expectKeyStatus(t, all, 200, "")
			if !strings.Contains(all.Body.String(), result.Item.Prefix) || strings.Contains(all.Body.String(), result.Secret) {
				t.Fatal("admin inventory is missing public attribution or exposed the credential")
			}
			_, other := f.issue(t, f.other, f.otherSession, []string{apikeys.Read}, 60, nil)
			expectKeyStatus(t, f.call(POST, path+"/revoke-all", &f.session, "", "", ""), 204, "")
			expectKeyStatus(t, f.call(DELETE, idPath, &f.session, "", "", ""), 204, "")
			expectKeyStatus(t, f.call(GET, "/api/me/sites", nil, result.Secret, "", ""), 401, "invalid_api_key")
			expectKeyStatus(t, f.call(GET, "/api/me/sites", nil, other, "", ""), 200, "")
			expectKeyStatus(t, f.call(POST, fmt.Sprintf("/api/admin/tenants/%d/api-keys/revoke-all", *f.other.TenantID), &f.adminSession, "", "", ""), 204, "")
			expectKeyStatus(t, f.call(GET, "/api/me/sites", nil, other, "", ""), 401, "invalid_api_key")
			temporary, err := f.store.Users().Create(t.Context(), repository.User{
				Username: "key-deletion-test", Role: repository.RoleAdmin, Status: "active", PasswordHash: f.admin.PasswordHash,
			})
			if err != nil {
				t.Fatal(err)
			}
			session, err := f.store.Sessions().Create(t.Context(), repository.Session{
				UserID: temporary.ID, TokenID: "api-key-delete-session", ExpiresAt: time.Now().Add(time.Hour),
			})
			if err != nil {
				t.Fatal(err)
			}
			toDelete, _ := f.issue(t, temporary, session, []string{apikeys.AdminRead}, 60, nil)
			conn, err := f.db.Conn(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()
			if !pg {
				if _, err := conn.ExecContext(t.Context(), "PRAGMA foreign_keys=OFF"); err != nil {
					t.Fatal(err)
				}
				defer conn.ExecContext(t.Context(), "PRAGMA foreign_keys=ON")
			}
			if _, err := conn.ExecContext(t.Context(), "DELETE FROM users WHERE id=$1", temporary.ID); err != nil {
				t.Fatal(err)
			}
			if _, err := f.store.APIKeys().ByPrefix(t.Context(), toDelete.Prefix); !errors.Is(err, sql.ErrNoRows) {
				t.Errorf("deleted creator's key remains in inventory: %v", err)
			}
		})
	}
}

func TestAPIKeyActiveCapIsAtomic(t *testing.T) {
	f := setupAPIKeyTest(t, false)
	var wg sync.WaitGroup
	results := make(chan error, 5)
	for range cap(results) {
		wg.Go(func() {
			_, prefix, secret := apikeys.Generate()
			_, err := f.store.APIKeys().Create(t.Context(), repository.APIKey{
				UserID: f.user.ID, TenantID: f.user.TenantID, Name: "concurrent integration", Prefix: prefix,
				SecretHash: apikeys.Digest(f.cfg.Pepper, secret), Scopes: []string{apikeys.Read}, RateLimit: 60,
			}, f.user.PasswordHash, f.session.TokenID, 1)
			results <- err
		})
	}
	wg.Wait()
	close(results)
	created := 0
	for err := range results {
		if err == nil {
			created++
		} else if !errors.Is(err, repository.ErrAPIKeyLimit) {
			t.Fatal(err)
		}
	}
	if created != 1 {
		t.Fatalf("created %d keys at limit 1", created)
	}
}

func TestAPIKeyResourceIsolation(t *testing.T) {
	f := setupAPIKeyTest(t, false)
	ctx := t.Context()
	for _, feature := range []string{"mysql", "mailcow"} {
		if _, err := f.store.FeatureToggles().Upsert(ctx, repository.FeatureToggle{
			TenantID: *f.user.TenantID, FeatureName: feature, Enabled: true,
		}); err != nil {
			t.Fatal(err)
		}
	}
	_, key := f.issue(t, f.user, f.session, []string{apikeys.Read, apikeys.SitesWrite, apikeys.DatabasesWrite, apikeys.MailWrite, apikeys.DNSWrite, apikeys.BackupsWrite}, 80, nil)
	foreignTenant := *f.other.TenantID
	domain, err := f.store.Domains().Create(ctx, repository.Domain{SiteID: f.foreignSite, Hostname: "foreign.example.test", Active: true})
	if err != nil {
		t.Fatal(err)
	}
	db, err := f.store.ManagedDatabases().Create(ctx, repository.ManagedDatabase{TenantID: foreignTenant, Engine: "mysql", DBName: "foreign_database", Status: "active"})
	if err != nil {
		t.Fatal(err)
	}
	dbUser, err := f.store.ManagedDatabaseUsers().Create(ctx, repository.ManagedDatabaseUser{TenantID: foreignTenant, Engine: "mysql", Username: "foreign_db_user", Status: "active"})
	if err != nil {
		t.Fatal(err)
	}
	grant, err := f.store.ManagedDatabaseGrants().Create(ctx, repository.ManagedDatabaseGrant{DatabaseID: db.ID, UserID: dbUser.ID, Privilege: "ALL", Status: "active"})
	if err != nil {
		t.Fatal(err)
	}
	mail, err := f.store.MailcowDomains().Create(ctx, repository.MailcowDomain{TenantID: foreignTenant, DomainName: "foreign.example.test", MailcowActive: true})
	if err != nil {
		t.Fatal(err)
	}
	box, err := f.store.MailcowMailboxes().Create(ctx, repository.MailcowMailbox{TenantID: foreignTenant, MailcowDomainID: mail.ID, LocalPart: "inbox", Active: true})
	if err != nil {
		t.Fatal(err)
	}
	rule, err := f.store.EmailForwardRules().Create(ctx, repository.EmailForwardRule{TenantID: foreignTenant, Source: "forward@foreign.example.test", Destination: "destination@example.test", Enabled: true})
	if err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		method, path, body string
		want               int
	}{
		{GET, fmt.Sprintf("/api/me/sites/%d/domains", f.foreignSite), "", 403},
		{GET, fmt.Sprintf("/api/me/domains/%d/dns-status", domain.ID), "", 404},
		{POST, fmt.Sprintf("/api/me/domains/%d/check", domain.ID), "", 404},
		{DELETE, fmt.Sprintf("/api/me/databases?database_id=%d", db.ID), "", 404},
		{DELETE, fmt.Sprintf("/api/me/database-users?user_id=%d", dbUser.ID), "", 404},
		{POST, "/api/me/database-grants", fmt.Sprintf(`{"database_id":%d,"user_id":%d,"privilege":"ALL"}`, db.ID, dbUser.ID), 404},
		{DELETE, fmt.Sprintf("/api/me/database-grants?grant_id=%d", grant.ID), "", 404},
		{DELETE, fmt.Sprintf("/api/me/mailcow/domains?domain_id=%d", mail.ID), "", 403},
		{DELETE, fmt.Sprintf("/api/me/mailcow/mailboxes?mailbox_id=%d", box.ID), "", 404},
		{POST, fmt.Sprintf("/api/me/mailcow/dns?domain_id=%d", mail.ID), `{"publish":true}`, 404},
		{DELETE, fmt.Sprintf("/api/me/email-forwarding-rules?rule_id=%d", rule.ID), "", 403},
		{POST, fmt.Sprintf("/api/me/backups?tenant_id=%d", foreignTenant), fmt.Sprintf(`{"action":"restore","restore":{"kind":"mysql","resource_id":%d,"snapshot":%q,"target":"s3","mode":"export","confirm":true}}`, db.ID, strings.Repeat("a", 64)), 404},
	} {
		t.Run(tc.method+" "+tc.path, func(t *testing.T) {
			expectKeyStatus(t, f.call(tc.method, tc.path, nil, key, tc.body, ""), tc.want, "")
		})
	}
	if _, err := f.store.FeatureToggles().Upsert(ctx, repository.FeatureToggle{
		TenantID: *f.user.TenantID, FeatureName: "mailcow", Enabled: false,
	}); err != nil {
		t.Fatal(err)
	}
	expectKeyStatus(t, f.call(DELETE, fmt.Sprintf("/api/me/mailcow/mailboxes?mailbox_id=%d", box.ID), nil, key, "", ""), 403, "scope_forbidden")
}

func TestAPIKeyStepUpAndTenantRateLimit(t *testing.T) {
	f := setupAPIKeyTest(t, false)
	f.cfg.AllowNonExpiring = true
	s := NewServer(f.store, Config{APIKeys: f.cfg})
	f.handler = s.Handler()
	input := fmt.Sprintf(`{"name":"Persistent integration","scopes":["read"],"expires_in_days":"never","current_password":%q}`, fixtureKeyPassword)
	created := f.call(POST, "/api/me/api-keys", &f.session, "", input, "")
	expectKeyStatus(t, created, 201, "")
	var result struct {
		Item   apiKeyView
		Secret string
	}
	if err := json.Unmarshal(created.Body.Bytes(), &result); err != nil || result.Item.ExpiresAt != nil {
		t.Fatal("enabled non-expiring key did not persist")
	}
	for range 4 {
		expectKeyStatus(t, f.call(POST, "/api/me/api-keys", &f.session, "", `{"name":"test","scopes":["read"],"current_password":"wrong"}`, ""), 403, "invalid_current_password")
	}
	stepUp := f.call(POST, "/api/me/api-keys", &f.session, "", input, "")
	expectKeyStatus(t, stepUp, 429, "rate_limited")
	if stepUp.Header().Get("Retry-After") == "" {
		t.Error("step-up limit did not report Retry-After")
	}

	tenantRateKey := fmt.Sprintf("tenant:%d", *f.user.TenantID)
	for s.apiLimiter.Allow(tenantRateKey, time.Now()) {
	}
	limited := f.call(GET, "/api/me/sites", nil, result.Secret, "", "")
	expectKeyStatus(t, limited, 429, "rate_limited")
	if limited.Header().Get("Retry-After") == "" {
		t.Error("tenant API limit did not report Retry-After")
	}
}
