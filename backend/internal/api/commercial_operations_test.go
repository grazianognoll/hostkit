package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/emanuele/hostkit/backend/internal/agentclient"
	"github.com/emanuele/hostkit/backend/internal/agenttest"
	"github.com/emanuele/hostkit/backend/internal/alerting"
	"github.com/emanuele/hostkit/backend/internal/billing"
	"github.com/emanuele/hostkit/backend/internal/jobs"
	"github.com/emanuele/hostkit/backend/internal/storage/postgres"
	"github.com/emanuele/hostkit/backend/internal/storage/repository"
	"github.com/emanuele/hostkit/backend/internal/storage/sqlite"
	"github.com/emanuele/hostkit/backend/internal/storage/sqlite/migrator"
)

func TestCommercialOperationsStorage(t *testing.T) {
	for _, pg := range []bool{false, true} {
		t.Run(map[bool]string{false: "SQLite", true: "PostgreSQL"}[pg], func(t *testing.T) {
			ctx := t.Context()
			driver, dsn, dir, cutoff := "sqlite", "file:"+filepath.Join(t.TempDir(), "ops.db")+"?_pragma=foreign_keys(1)&_pragma=busy_timeout(10000)", "../../migrations", "0027_operations_monitoring.sql"
			if pg {
				driver, dsn, dir, cutoff = "postgres", os.Getenv("HOSTKIT_TEST_PG_DSN"), "../../migrations-pg", "0017_operations_monitoring.sql"
				if dsn == "" {
					t.Skip("requires disposable PostgreSQL")
				}
				conn, err := sql.Open(driver, dsn)
				if err != nil {
					t.Fatal(err)
				}
				defer conn.Close()
				execSQL(t, conn, "CREATE SCHEMA hostkit_commercial_test")
				defer conn.Exec("DROP SCHEMA hostkit_commercial_test CASCADE")
				u, err := url.Parse(dsn)
				if err != nil {
					t.Fatal(err)
				}
				q := u.Query()
				q.Set("search_path", "hostkit_commercial_test")
				u.RawQuery = q.Encode()
				dsn = u.String()
			}
			db, err := sql.Open(driver, dsn)
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			db.SetMaxOpenConns(8)
			files := os.DirFS(dir)
			if err := migrator.Apply(db, migrationSubset{files, cutoff}, pg); err != nil {
				t.Fatal(err)
			}
			var store repository.Store = sqlite.NewStore(db)
			if pg {
				store = postgres.NewStore(db)
			}
			tenant, err := store.Tenants().Create(ctx, repository.Tenant{ClientName: "legacy", Status: "active"})
			if err != nil {
				t.Fatal(err)
			}
			for _, feature := range []repository.FeatureToggle{
				{TenantID: tenant.ID, FeatureName: "max_sites", Enabled: true, LimitValue: ptr(int64(2))},
				{TenantID: tenant.ID, FeatureName: "max_domains", Enabled: false, LimitValue: ptr(int64(3))},
				{TenantID: tenant.ID, FeatureName: "backup_window_minutes", Enabled: true, LimitValue: ptr(int64(0))},
			} {
				if _, err := store.FeatureToggles().Upsert(ctx, feature); err != nil {
					t.Fatal(err)
				}
			}
			if err := migrator.Apply(db, files, pg); err != nil {
				t.Fatal(err)
			}
			foreign, err := store.Tenants().Create(ctx, repository.Tenant{ClientName: "foreign", Status: "active"})
			if err != nil {
				t.Fatal(err)
			}
			testPlanChanges(t, db, store, tenant, foreign)
			testDailyUsageAndOutbox(t, db, store, tenant, foreign)
			testAdminOutbox(t, store, tenant, foreign)
			testConcurrentAlertClaim(t, db)
		})
	}
}

func testPlanChanges(t *testing.T, db *sql.DB, store repository.Store, tenant, foreign repository.Tenant) {
	t.Helper()
	ctx := t.Context()
	inherited, err := store.Plans().ForTenant(ctx, tenant.ID)
	if err != nil || inherited.Plan.Slug != "default" || inherited.Effective["max_sites"] != 2 || inherited.Effective["max_domains"] != 20 || inherited.Effective["backup_window_minutes"] != 180 {
		t.Fatalf("legacy limits %+v, %v", inherited, err)
	}
	foreignLimits, err := repository.EffectiveLimits(ctx, store, foreign.ID)
	if err != nil || foreignLimits["max_sites"] != 10 {
		t.Fatalf("foreign limits %+v, %v", foreignLimits, err)
	}
	user, err := store.Users().Create(ctx, repository.User{Username: "operator", PasswordHash: "unused", Role: repository.RoleAdmin, Status: "active"})
	if err != nil {
		t.Fatal(err)
	}
	domain, err := store.MailcowDomains().Create(ctx, repository.MailcowDomain{TenantID: tenant.ID, DomainName: "legacy.example.test", MaxMailboxes: 10, MaxAliases: 50, QuotaMB: 1024, MailcowActive: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.ManagedDatabases().Create(ctx, repository.ManagedDatabase{TenantID: tenant.ID, DBName: tenant.SystemID + "_test", Engine: "postgres", Status: "active", SizeLimitMB: 256}); err != nil {
		t.Fatal(err)
	}
	s := NewServer(store, Config{JobSecrets: jobTestKey(t), BackupsEnabled: true})
	run := func(handler http.HandlerFunc, method, parameter, id, body string, want int) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(method, "/", strings.NewReader(body))
		r.SetPathValue(parameter, id)
		r = r.WithContext(context.WithValue(ctx, principalContextKey{}, Principal{User: user}))
		w := httptest.NewRecorder()
		handler(w, r)
		if w.Code != want {
			t.Fatalf("%s %s got %d want %d: %s", method, body, w.Code, want, w.Body)
		}
		return w
	}
	client, err := store.Users().Create(ctx, repository.User{TenantID: &foreign.ID, Username: "client", PasswordHash: "unused", Role: repository.RoleClient, Status: "active"})
	if err != nil {
		t.Fatal(err)
	}
	session, err := store.Sessions().Create(ctx, repository.Session{UserID: client.ID, TokenID: "client-session", CSRFToken: "client-csrf", ExpiresAt: time.Now().Add(time.Hour), LastSeenAt: time.Now()})
	if err != nil {
		t.Fatal(err)
	}
	paths := []string{fmt.Sprintf("/api/admin/tenants/%d/plan", tenant.ID), fmt.Sprintf("/api/admin/tenants/%d/billing/usage?from=2026-11-01&to=2026-12-01", tenant.ID)}
	router := s.Handler()
	for _, path := range paths {
		request := httptest.NewRequest(http.MethodGet, path, nil)
		request.AddCookie(&http.Cookie{Name: sessionCookieName, Value: session.TokenID})
		w := httptest.NewRecorder()
		router.ServeHTTP(w, request)
		if w.Code != http.StatusForbidden {
			t.Fatalf("client reached %s: %d %s", path, w.Code, w.Body)
		}
	}
	run(s.handlePlans, http.MethodPost, "plan", "", `{"name":"bad","slug":"../bad"}`, 400)
	run(s.handlePlans, http.MethodPost, "plan", "", `{"name":"bad","slug":"bad","limits":{"max_cpu_cores":129}}`, 400)
	run(s.handlePlans, http.MethodPost, "plan", "", `{"name":"bad","slug":"bad","limits":{"max_sites); drop table plans":1}}`, 400)
	body := `{"name":"Growth","slug":"growth","limits":{"max_sites":30,"max_disk_mb":512,"max_cpu_cores":4,"max_database_size_mb":128,"mailcow_mailbox_quota_mb":64,"backup_start_minute_utc":0,"backup_window_minutes":1440}}`
	response := run(s.handlePlans, http.MethodPost, "plan", "", body, 201)
	var plan repository.Plan
	if err := json.Unmarshal(response.Body.Bytes(), &plan); err != nil {
		t.Fatal(err)
	}
	id := strconv.FormatInt(tenant.ID, 10)
	run(s.handleTenantPlan, http.MethodPatch, "tenant", id, fmt.Sprintf(`{"plan_id":%d,"overrides":{"max_sites":0}}`, plan.ID), 200)
	effective, err := store.Plans().ForTenant(ctx, tenant.ID)
	if err != nil || effective.Effective["max_sites"] != 0 || effective.Effective["max_cpu_cores"] != 4 {
		t.Fatalf("assigned %+v %v", effective, err)
	}
	run(s.handleTenantPlan, http.MethodPatch, "tenant", id, `{"overrides":{"max_sites":null}}`, 200)
	effective, err = store.Plans().ForTenant(ctx, tenant.ID)
	if err != nil || effective.Effective["max_sites"] != 30 {
		t.Fatalf("cleared %+v %v", effective, err)
	}
	run(s.handleTenantPlan, http.MethodPatch, "tenant", id, `{"overrides":{"max_sites":null}}`, 200)
	run(s.handleTenantPlan, http.MethodPatch, "tenant", id, `{"tenant_id":999,"overrides":{"max_sites":1}}`, 400)
	run(s.handlePlans, http.MethodDelete, "plan", strconv.FormatInt(plan.ID, 10), "", 409)
	run(s.handlePlans, http.MethodPut, "plan", strconv.FormatInt(plan.ID, 10),
		strings.Replace(body, `"max_disk_mb":512`, `"max_disk_mb":600`, 1), 200)
	run(s.handleTenantPlan, http.MethodGet, "tenant", id, "", 200)
	effective, err = store.Plans().ForTenant(ctx, tenant.ID)
	if err != nil || effective.Effective["max_disk_mb"] != 600 {
		t.Fatalf("catalog change %+v %v", effective, err)
	}
	// The scheduler spreads tenants across the window. Test the final UTC
	// minute explicitly so the assertion does not depend on today's jitter.
	checkedAt := time.Now().UTC()
	endOfDay := time.Date(checkedAt.Year(), checkedAt.Month(), checkedAt.Day(), 23, 59, 59, 0, time.UTC)
	prior := repository.DefaultLimits()
	for key, value := range effective.Effective {
		prior[key] = value
	}
	prior["backup_window_minutes"] = 180
	if err := store.WithDatabaseTransaction(ctx, tenant.ID, func(ctx context.Context) error {
		_, err := s.queuePlanJobs(ctx, user, tenant, prior, effective.Effective, endOfDay)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	rows, err := db.QueryContext(ctx, `SELECT tenant_id,payload FROM jobs ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	counts := make(map[string]int)
	for rows.Next() {
		var tenantID int64
		var raw []byte
		var p jobs.JobPayload
		if err := rows.Scan(&tenantID, &raw); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			t.Fatal(err)
		}
		if tenantID != tenant.ID {
			t.Fatalf("queued job for foreign tenant %d", tenantID)
		}
		if p.Action == jobs.PlanMailQuotaAction {
			var target struct {
				ID int64 `json:"domain_id"`
			}
			if err := json.Unmarshal(p.Input, &target); err != nil || target.ID != domain.ID {
				t.Fatalf("unexpected mail reapplication %s", p.Input)
			}
		}
		counts[p.Action]++
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	for action, want := range map[string]int{"set_disk_quota": 2, "set_container_limits": 1, jobs.PlanDatabaseQuotaAction: 1, jobs.PlanMailQuotaAction: 1, "backup_run": 1} {
		if counts[action] != want {
			t.Fatalf("job count %s = %d, want %d (%v)", action, counts[action], want, counts)
		}
	}
	var events int
	if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM billing_outbox WHERE event_type='plan.changed' AND tenant_id=$1`, tenant.ID).Scan(&events); err != nil || events != 3 {
		t.Fatalf("plan change events %d, %v", events, err)
	}
}

func testDailyUsageAndOutbox(t *testing.T, db *sql.DB, store repository.Store, tenant, foreign repository.Tenant) {
	t.Helper()
	ctx := t.Context()
	var probes atomic.Int32
	agent := agenttest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req agentclient.ExecuteRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Tenant != tenant.SystemID {
			t.Errorf("unexpected tenant probe %+v %v", req, err)
			w.WriteHeader(400)
			return
		}
		probes.Add(1)
		output := `{"disk_bytes":17,"container_count":1}`
		if req.Action == "postgres_database_usage" {
			output = `{"usage_bytes":21}`
		}
		_ = json.NewEncoder(w).Encode(agentclient.ExecuteResponse{Status: "ok", Output: output})
	}))
	defer agent.Close()
	s := NewServer(store, Config{AgentClient: agentclient.New(agent.URL, "test")})
	at := time.Now().UTC().Truncate(time.Second)
	for range 2 {
		if err := s.snapshotUsage(ctx, tenant, at); err != nil {
			t.Fatal(err)
		}
	}
	from, to := at.Format(time.DateOnly), at.AddDate(0, 0, 1).Format(time.DateOnly)
	records, err := store.Billing().Usage(ctx, tenant.ID, from, to)
	if err != nil || len(records) != 1 || probes.Load() != 2 {
		t.Fatalf("snapshots %+v probes %d, %v", records, probes.Load(), err)
	}
	rec := records[0]
	if rec.DiskBytes == nil || *rec.DiskBytes != 17 || rec.PostgresBytes == nil || *rec.PostgresBytes != 21 || rec.Databases != 1 || rec.BackupBytes != nil {
		t.Fatalf("snapshot %+v", rec)
	}
	summary := summarizeUsage(append(records, repository.UsageRecord{DiskBytes: ptr(int64(19))}))
	if summary["disk_bytes"] != (usageMetric{Samples: 2, Peak: 19, Average: 18}) || summary["postgres_bytes"].Samples != 1 {
		t.Fatalf("summary %+v", summary)
	}
	if other, err := store.Billing().Usage(ctx, foreign.ID, from, to); err != nil || len(other) != 0 {
		t.Fatalf("foreign usage %+v, %v", other, err)
	}
	if err := store.Tenants().ConfirmServiceStatus(ctx, foreign.ID, 1, "suspended"); err != nil {
		t.Fatal(err)
	}
	if err := store.Tenants().ConfirmServiceStatus(ctx, foreign.ID, 2, "active"); err != nil {
		t.Fatal(err)
	}
	execSQL(t, db, "DELETE FROM tenants WHERE id=$1", foreign.ID)

	now := at.Add(time.Minute)
	var failedID string
	sent := make(map[string]int)
	types := make(map[string]int)
	send := func(_ context.Context, raw []byte, id string) error {
		var e repository.BillingEvent
		if err := json.Unmarshal(raw, &e); err != nil || e.ID != id {
			t.Fatalf("event %s %v", raw, err)
		}
		sent[id]++
		if failedID == "" {
			failedID = id
			return errors.New("receiver unavailable")
		}
		types[e.Type]++
		return nil
	}
	for {
		worked, err := billing.Deliver(ctx, store.Billing(), send, func() time.Time { return now })
		if err != nil {
			t.Fatal(err)
		}
		if !worked {
			break
		}
	}
	if sent[failedID] != 1 {
		t.Fatalf("event retried before backoff %+v", sent)
	}
	now = now.Add(5 * time.Second)
	if worked, err := billing.Deliver(ctx, repository.SQLBilling{DB: db}, send, func() time.Time { return now }); err != nil || !worked || sent[failedID] != 2 {
		t.Fatalf("persisted retry %v %v %+v", worked, err, sent)
	}
	if err := store.Billing().Enqueue(ctx, repository.BillingEvent{ID: "lease-test", Type: "usage.daily", TenantID: tenant.ID, OccurredAt: now.Unix(), Data: json.RawMessage("{}")}); err != nil {
		t.Fatal(err)
	}
	lease, err := store.Billing().Claim(ctx, now, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Billing().Claim(ctx, now.Add(time.Second), time.Minute); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("claimed live lease: %v", err)
	}
	replacement, err := store.Billing().Claim(ctx, now.Add(time.Minute), time.Minute)
	if err != nil || replacement.ID != lease.ID || replacement.Attempts != lease.Attempts+1 {
		t.Fatalf("reclaim %+v %v", replacement, err)
	}
	if err := store.Billing().Complete(ctx, lease, now, "", time.Time{}); err != nil {
		t.Fatal(err)
	}
	var status string
	if err := db.QueryRowContext(ctx, "SELECT status FROM billing_outbox WHERE event_id=$1", lease.ID).Scan(&status); err != nil || status != "delivering" {
		t.Fatalf("stale claim completed delivery %s %v", status, err)
	}

	for event, want := range map[string]int{"tenant.created": 1, "tenant.suspended": 1, "tenant.unsuspended": 1, "tenant.deleted": 1, "plan.changed": 3, "usage.daily": 1} {
		if types[event] != want {
			t.Fatalf("event %s got %d want %d (%+v)", event, types[event], want, types)
		}
	}
}

func testConcurrentAlertClaim(t *testing.T, db *sql.DB) {
	t.Helper()
	ctx := t.Context()
	now := time.Now().UTC()
	c := alerting.Condition{Name: "disk", Resource: "tenant/1"}
	state := alerting.SQLState{DB: db}
	var sends atomic.Int32
	send := func(context.Context, alerting.Event) error { sends.Add(1); return nil }
	var wg sync.WaitGroup
	for i := range 16 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			alerting.NewPersisted(time.Hour, send, state).Evaluate(ctx, now.Add(time.Duration(i)*time.Millisecond), []alerting.Condition{c})
		}()
	}
	wg.Wait()
	restarted := alerting.NewPersisted(time.Hour, send, state)
	restarted.Evaluate(ctx, now.Add(time.Minute), nil)
	restarted.Evaluate(ctx, now.Add(90*time.Second), []alerting.Condition{c})
	if sends.Load() != 1 {
		t.Fatalf("duplicate alert sends %d", sends.Load())
	}
	recent, err := restarted.RecentContext(ctx)
	if err != nil || len(recent) != 1 || recent[0].Delivery != "sent" {
		t.Fatalf("history %+v, %v", recent, err)
	}
	restarted.Observe(ctx, now.Add(4*time.Minute), nil, false)
	restarted.Evaluate(ctx, now.Add(4*time.Minute+time.Second), []alerting.Condition{c})
	if sends.Load() != 1 {
		t.Fatalf("partial snapshot reset cooldown: %d", sends.Load())
	}
	restarted.Evaluate(ctx, now.Add(7*time.Minute), nil)
	restarted.Evaluate(ctx, now.Add(8*time.Minute), []alerting.Condition{c})
	if sends.Load() != 2 {
		t.Fatalf("recovered alert did not fire: %d", sends.Load())
	}
}

type migrationSubset struct {
	fs.FS
	through string
}

func (m migrationSubset) ReadDir(dir string) ([]fs.DirEntry, error) {
	entries, err := fs.ReadDir(m.FS, dir)
	if err != nil {
		return nil, err
	}
	var result []fs.DirEntry
	for _, entry := range entries {
		if entry.Name() <= m.through {
			result = append(result, entry)
		}
	}
	return result, nil
}

func testAdminOutbox(t *testing.T, store repository.Store, tenant, foreign repository.Tenant) {
	t.Helper()

	ctx := t.Context()
	at := time.Now().UTC()
	const eventID = "retry:test"
	event := repository.BillingEvent{ID: eventID, Type: "usage.daily", TenantID: tenant.ID, OccurredAt: at.Unix(), Data: json.RawMessage("{}")}
	// Other previously queued fixtures may be pending. Drain them before claiming this event.
	for {
		prior, err := store.Billing().Claim(ctx, at, time.Minute)
		if errors.Is(err, sql.ErrNoRows) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		if err := store.Billing().Complete(ctx, prior, at, "", at); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.Billing().Enqueue(ctx, event); err != nil {
		t.Fatal(err)
	}
	claimed, err := store.Billing().Claim(ctx, at, time.Minute)
	if err != nil || claimed.ID != eventID {
		t.Fatalf("claim %+v: %v", claimed, err)
	}
	s := NewServer(store, Config{BillingDeliveryEnabled: true})
	run := func(method string, id int64, query, body string, want int) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(method, "/api/admin/tenants/billing/outbox"+query, strings.NewReader(body))
		r.SetPathValue("tenant", strconv.FormatInt(id, 10))
		w := httptest.NewRecorder()
		s.handleBillingOutbox(w, r)
		if w.Code != want {
			t.Fatalf("%s: got %d want %d (%s)", method, w.Code, want, w.Body.String())
		}
		return w
	}
	run(http.MethodPost, tenant.ID, "", `{"event_id":"retry:test"}`, http.StatusConflict)
	if err := store.Billing().Complete(ctx, claimed, at, "delivery failed", at.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	run(http.MethodGet, tenant.ID, "?offset=-1", "", http.StatusBadRequest)
	run(http.MethodPost, tenant.ID, "", `{"event_id":"bad\u0000value"}`, http.StatusBadRequest)
	run(http.MethodPost, foreign.ID, "", `{"event_id":"retry:test"}`, http.StatusConflict)
	if w := run(http.MethodGet, foreign.ID, "", "", http.StatusOK); strings.Contains(w.Body.String(), eventID) {
		t.Fatal("foreign delivery listed")
	}
	if w := run(http.MethodGet, tenant.ID, "", "", http.StatusOK); !strings.Contains(w.Body.String(), "delivery failed") {
		t.Fatal("missing failed delivery status")
	}
	run(http.MethodPost, tenant.ID, "", `{"event_id":"retry:test"}`, http.StatusNoContent)
	retried, err := store.Billing().Claim(ctx, time.Now().Add(time.Second), time.Minute)
	if err != nil || retried.ID != eventID || retried.Attempts != 2 {
		t.Fatalf("retry %+v: %v", retried, err)
	}
	if err := store.Billing().Complete(ctx, retried, at, "", at); err != nil {
		t.Fatal(err)
	}
	run(http.MethodPost, tenant.ID, "", `{"event_id":"retry:test"}`, http.StatusConflict)
	s.cfg.BillingDeliveryEnabled = false
	run(http.MethodPost, tenant.ID, "", `{"event_id":"retry:test"}`, http.StatusConflict)
}
