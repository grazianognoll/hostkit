package api

import (
	"context"
	"database/sql"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/emanuele/hostkit/backend/internal/agentclient"
	"github.com/emanuele/hostkit/backend/internal/agenttest"
	"github.com/emanuele/hostkit/backend/internal/storage/postgres"
	"github.com/emanuele/hostkit/backend/internal/storage/repository"
	"github.com/emanuele/hostkit/backend/internal/storage/sqlite"
	"github.com/emanuele/hostkit/backend/internal/storage/sqlite/migrator"
	_ "github.com/lib/pq"
)

func TestAtomicQuotaAPIs(t *testing.T) {
	t.Run("SQLite", func(t *testing.T) {
		db, err := sql.Open("sqlite", "file:"+filepath.Join(t.TempDir(), "quota.db")+"?_pragma=foreign_keys(1)&_pragma=busy_timeout(10000)")
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		if err := migrator.Apply(db, os.DirFS("../../migrations"), false); err != nil {
			t.Fatal(err)
		}
		checkAtomicQuotaAPIs(t, db, sqlite.NewStore(db))
	})
	t.Run("PostgreSQL", func(t *testing.T) {
		dsn := os.Getenv("HOSTKIT_TEST_PG_DSN")
		if dsn == "" {
			t.Skip("set HOSTKIT_TEST_PG_DSN to a disposable PostgreSQL database")
		}
		admin, err := sql.Open("postgres", dsn)
		if err != nil {
			t.Fatal(err)
		}
		defer admin.Close()
		if _, err := admin.Exec("CREATE SCHEMA hostkit_ops_quota_test"); err != nil {
			t.Fatal(err)
		}
		defer admin.Exec("DROP SCHEMA hostkit_ops_quota_test CASCADE")
		config, err := url.Parse(dsn)
		if err != nil {
			t.Fatal(err)
		}
		q := config.Query()
		q.Set("search_path", "hostkit_ops_quota_test")
		config.RawQuery = q.Encode()
		db, err := sql.Open("postgres", config.String())
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		if err := migrator.Apply(db, os.DirFS("../../migrations-pg"), true); err != nil {
			t.Fatal(err)
		}
		checkAtomicQuotaAPIs(t, db, postgres.NewStore(db))
	})
}

func checkAtomicQuotaAPIs(t *testing.T, db *sql.DB, store repository.Store) {
	t.Helper()
	ctx := t.Context()
	tenant, err := store.Tenants().Create(ctx, repository.Tenant{ClientName: "quota-tenant", Status: "active"})
	if err != nil {
		t.Fatal(err)
	}
	user, err := store.Users().Create(ctx, repository.User{TenantID: &tenant.ID, Username: "quota-user", Role: repository.RoleClient, Status: "active", PasswordHash: "unused"})
	if err != nil {
		t.Fatal(err)
	}
	limit := int64(2)
	for _, feature := range []string{"max_sites", "max_domains", "max_databases", "max_database_users", "mailcow_aliases", "mailcow_mailboxes"} {
		if err := store.Plans().SetOverrides(ctx, tenant.ID, repository.LimitOverrides{feature: &limit}); err != nil {
			t.Fatal(err)
		}
	}
	for _, feature := range []string{"mysql", "mailcow"} {
		if _, err := store.FeatureToggles().Upsert(ctx, repository.FeatureToggle{TenantID: tenant.ID, FeatureName: feature, Enabled: true}); err != nil {
			t.Fatal(err)
		}
	}
	db.SetMaxOpenConns(8)
	server := NewServer(store, Config{JobSecrets: jobTestKey(t)})
	userContext := context.WithValue(ctx, principalContextKey{}, Principal{User: user})
	run := func(handler http.HandlerFunc, path string, want, rejected int, body func(int) string) {
		t.Helper()
		const count = 8
		var wg sync.WaitGroup
		start := make(chan struct{})
		statuses := make(chan *httptest.ResponseRecorder, count)
		for i := range count {
			wg.Add(1)
			go func() {
				defer wg.Done()
				req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body(i))).WithContext(userContext)
				rec := httptest.NewRecorder()
				<-start
				handler(rec, req)
				statuses <- rec
			}()
		}
		close(start)
		wg.Wait()
		close(statuses)
		created := 0
		for res := range statuses {
			switch res.Code {
			case want:
				created++
			case rejected:
			default:
				t.Errorf("%s returned %d: %s", path, res.Code, res.Body)
			}
		}
		if created != 2 {
			t.Fatalf("%s admitted %d requests, want 2", path, created)
		}
	}
	run(server.handleMeSites, "/api/me/sites", http.StatusCreated, http.StatusForbidden, func(i int) string {
		return fmt.Sprintf(`{"name":"site-%d"}`, i)
	})
	sites, err := store.Sites().ListByTenantID(ctx, tenant.ID)
	if err != nil || len(sites) != 2 {
		t.Fatalf("sites: %+v %v", sites, err)
	}
	run(server.handleMeSiteDomains, fmt.Sprintf("/api/me/sites/%d/domains", sites[0].ID), http.StatusAccepted, http.StatusForbidden, func(i int) string {
		return fmt.Sprintf(`{"hostname":"site-%d.example.test"}`, i)
	})
	run(server.handleMeDatabases, "/api/me/databases", http.StatusAccepted, http.StatusForbidden, func(i int) string {
		return fmt.Sprintf(`{"name":"db_%d"}`, i)
	})
	run(server.handleMeDatabaseUsers, "/api/me/database-users", http.StatusAccepted, http.StatusForbidden, func(i int) string {
		return fmt.Sprintf(`{"name":"user_%d","password":"strong-test-password"}`, i)
	})
	for _, hostname := range []string{"example.test", "allocated.example.test"} {
		proof, err := store.Domains().Create(ctx, repository.Domain{SiteID: sites[0].ID, Hostname: hostname, Active: true})
		if err != nil {
			t.Fatal(err)
		}
		if err := store.Domains().SetVerified(ctx, proof.ID, true); err != nil {
			t.Fatal(err)
		}
	}
	mail, err := store.MailcowDomains().Create(ctx, repository.MailcowDomain{TenantID: tenant.ID, DomainName: "example.test", MailcowActive: true, MaxMailboxes: 2, MaxAliases: 2, QuotaMB: 10})
	if err != nil {
		t.Fatal(err)
	}
	run(server.handleMeMailcowMailboxes, "/api/me/mailcow/mailboxes", http.StatusAccepted, http.StatusConflict, func(i int) string {
		return fmt.Sprintf(`{"mailcow_domain_id":%d,"local_part":"mail%d","password":"strong-test-password","quota_mb":4}`, mail.ID, i)
	})
	mailboxCount := int64(8)
	if err := store.Plans().SetOverrides(ctx, tenant.ID, repository.LimitOverrides{"mailcow_mailboxes": &mailboxCount}); err != nil {
		t.Fatal(err)
	}
	allocated, err := store.MailcowDomains().Create(ctx, repository.MailcowDomain{TenantID: tenant.ID, DomainName: "allocated.example.test", MailcowActive: true, MaxMailboxes: 8, MaxAliases: 2, QuotaMB: 8})
	if err != nil {
		t.Fatal(err)
	}
	run(server.handleMeMailcowMailboxes, "/api/me/mailcow/mailboxes", http.StatusAccepted, http.StatusConflict, func(i int) string {
		return fmt.Sprintf(`{"mailcow_domain_id":%d,"local_part":"mail%d","password":"strong-test-password","quota_mb":4}`, allocated.ID, i)
	})

	run(server.handleMeEmailForwardingRules, "/api/me/email-forwarding-rules", http.StatusAccepted, http.StatusForbidden, func(i int) string {
		return fmt.Sprintf(`{"source":"alias%d@example.test","destination":"box@example.net"}`, i)
	})

	limit = 3
	if err := store.Plans().SetOverrides(ctx, tenant.ID, repository.LimitOverrides{"max_sites": &limit}); err != nil {
		t.Fatal(err)
	}
	agent := agenttest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Agent-Signature") == "" {
			t.Error("disk check lacked a signature")
		}
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok", "output": `{"disk_bytes":10737418240,"container_count":0}`})
	}))
	defer agent.Close()
	server.cfg.AgentClient = agentclient.New(agent.URL, "test")
	req := httptest.NewRequest(http.MethodPost, "/api/me/sites", strings.NewReader(`{"name":"blocked-by-disk"}`)).WithContext(userContext)
	rec := httptest.NewRecorder()
	server.handleMeSites(rec, req)
	if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "disk limit") {
		t.Fatalf("disk block: %d %s", rec.Code, rec.Body)
	}
	if _, err := db.Exec("UPDATE audit_logs SET result='tampered'"); err == nil {
		t.Fatal("audit rows allowed an update")
	}
}
