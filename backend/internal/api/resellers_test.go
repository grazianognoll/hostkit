package api

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/emanuele/hostkit/backend/internal/auth"
	"github.com/emanuele/hostkit/backend/internal/storage/repository"
	"github.com/emanuele/hostkit/backend/internal/storage/sqlite"
	"github.com/emanuele/hostkit/backend/internal/storage/sqlite/migrator"
	_ "modernc.org/sqlite"
)

func TestResellerUpgradeBackfill(t *testing.T) {
	dir := t.TempDir()
	db, err := sql.Open("sqlite", "file:"+filepath.Join(dir, "upgrade.db")+"?_pragma=foreign_keys(1)")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	entries, err := os.ReadDir("../../migrations")
	if err != nil {
		t.Fatal(err)
	}
	tmp := t.TempDir()
	for _, entry := range entries {
		if entry.Name() >= "0060_resellers.sql" {
			continue
		}
		raw, err := os.ReadFile(filepath.Join("../../migrations", entry.Name()))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(tmp, entry.Name()), raw, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := migrator.Apply(db, os.DirFS(tmp), false); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO tenants (client_name, linux_user, base_path, system_id, unix_uid, status) VALUES ('pre-reseller','t00000000000000aa','/srv/clients/t00000000000000aa','t00000000000000aa',21000,'active')`); err != nil {
		t.Fatal(err)
	}
	if err := migrator.Apply(db, os.DirFS("../../migrations"), false); err != nil {
		t.Fatal(err)
	}
	var resellerID string
	if err := db.QueryRow(`SELECT reseller_id FROM tenants WHERE client_name='pre-reseller'`).Scan(&resellerID); err != nil || resellerID != "operator" {
		t.Fatalf("upgraded tenant reseller_id=%q err=%v", resellerID, err)
	}
	if err := db.QueryRow(`SELECT reseller_id FROM plans WHERE id=1`).Scan(&resellerID); err != nil || resellerID != "operator" {
		t.Fatalf("upgraded plan reseller_id=%q err=%v", resellerID, err)
	}
}

func TestResellerBackfillAndOperatorCompatibility(t *testing.T) {
	db, store := resellerTestStore(t)
	ctx := t.Context()
	operator, err := store.Resellers().ByID(ctx, repository.OperatorResellerID)
	if err != nil || operator.Slug != "operator" || operator.DisplayName != "Operator" || operator.Status != "active" {
		t.Fatalf("operator reseller: %+v %v", operator, err)
	}
	members, err := store.Resellers().Members(ctx, repository.OperatorResellerID)
	if err != nil || len(members) != 0 {
		t.Fatalf("operator should have no reseller login: %+v %v", members, err)
	}
	tenant, err := store.Tenants().Create(ctx, repository.Tenant{ClientName: "legacy-customer", Status: "active"})
	if err != nil {
		t.Fatalf("tenant create: %+v %v", tenant, err)
	}
	plan, err := store.Plans().ByID(ctx, 1)
	if err != nil {
		t.Fatalf("plan load: %+v %v", plan, err)
	}
	var resellerID string
	if err := db.QueryRow(`SELECT reseller_id FROM tenants WHERE id=?`, tenant.ID).Scan(&resellerID); err != nil || resellerID != "operator" {
		t.Fatalf("stored tenant reseller_id=%q err=%v", resellerID, err)
	}
}

func TestResellerIsolationAndLifecycle(t *testing.T) {
	_, ts, store := resellerTestServer(t)
	admin := resellerLogin(t, ts, "panel-admin", "AdminPass-12")
	createReseller(t, ts, admin, "alpha", 2, 20480, 2048)
	createReseller(t, ts, admin, "bravo", 2, 20480, 2048)
	addMember(t, ts, admin, "alpha", "alpha-owner", "ResellerA-12")
	addMember(t, ts, admin, "bravo", "bravo-owner", "ResellerB-12")

	alpha := resellerLogin(t, ts, "alpha-owner", "ResellerA-12")
	bravo := resellerLogin(t, ts, "bravo-owner", "ResellerB-12")
	planA := createResellerPlan(t, ts, alpha, "alpha-starter")
	planB := createResellerPlan(t, ts, bravo, "bravo-starter")
	customerA := createResellerCustomer(t, ts, alpha, "alpha-customer", planA)
	customerB := createResellerCustomer(t, ts, bravo, "bravo-customer", planB)

	for _, path := range []string{
		fmt.Sprintf("/api/reseller/customers/%d", customerB),
		fmt.Sprintf("/api/reseller/plans/%d", planB),
	} {
		resp := resellerJSON(t, ts, alpha, http.MethodGet, path, nil)
		if path[len(path)-1] != '/' && resp.StatusCode != http.StatusNotFound && resp.StatusCode != http.StatusMethodNotAllowed {
			t.Fatalf("foreign read %s status=%d", path, resp.StatusCode)
		}
	}
	if status := resellerJSON(t, ts, alpha, http.MethodGet, fmt.Sprintf("/api/reseller/customers/%d", customerB), nil).StatusCode; status != http.StatusNotFound {
		t.Fatalf("foreign customer read status=%d", status)
	}
	for _, action := range []string{"suspend", "unsuspend", "close"} {
		resp := resellerJSON(t, ts, alpha, http.MethodPost, fmt.Sprintf("/api/reseller/customers/%d/%s", customerB, action), map[string]any{})
		if resp.StatusCode != http.StatusNotFound {
			t.Fatalf("foreign %s status=%d", action, resp.StatusCode)
		}
	}
	if status := resellerJSON(t, ts, alpha, http.MethodPatch, fmt.Sprintf("/api/reseller/plans/%d", planB), map[string]any{
		"name": "stolen", "slug": "stolen-plan", "price_cents": 0, "limits": map[string]int64{},
	}).StatusCode; status != http.StatusNotFound {
		t.Fatalf("foreign plan patch status=%d", status)
	}

	listed := resellerJSON(t, ts, alpha, http.MethodGet, "/api/reseller/customers", nil)
	var body map[string]any
	decodeBody(t, listed, &body)
	customers, _ := body["customers"].([]any)
	if len(customers) != 1 {
		t.Fatalf("alpha customers=%#v", body)
	}

	if status := resellerJSON(t, ts, alpha, http.MethodPost, fmt.Sprintf("/api/reseller/customers/%d/suspend", customerA), map[string]any{}).StatusCode; status != http.StatusAccepted {
		t.Fatalf("suspend status=%d", status)
	}
	if status := resellerJSON(t, ts, alpha, http.MethodPost, fmt.Sprintf("/api/reseller/customers/%d/unsuspend", customerA), map[string]any{}).StatusCode; status != http.StatusAccepted {
		t.Fatalf("unsuspend status=%d", status)
	}

	overview := resellerJSON(t, ts, alpha, http.MethodGet, "/api/reseller/overview", nil)
	if overview.StatusCode != http.StatusOK {
		t.Fatalf("overview status=%d", overview.StatusCode)
	}
	audit := resellerJSON(t, ts, alpha, http.MethodGet, "/api/reseller/audit", nil)
	if audit.StatusCode != http.StatusOK {
		t.Fatalf("audit status=%d", audit.StatusCode)
	}

	if status := resellerJSON(t, ts, admin, http.MethodPatch, "/api/admin/resellers/alpha", map[string]any{"status": "suspended"}).StatusCode; status != http.StatusOK {
		t.Fatalf("suspend reseller status=%d", status)
	}
	blocked := resellerJSON(t, ts, alpha, http.MethodGet, "/api/reseller/overview", nil)
	if blocked.StatusCode != http.StatusForbidden && blocked.StatusCode != http.StatusUnauthorized {
		t.Fatalf("suspended reseller access status=%d", blocked.StatusCode)
	}

	_ = store
}

func TestResellerAllocationContentionAndReduction(t *testing.T) {
	_, ts, store := resellerTestServer(t)
	admin := resellerLogin(t, ts, "panel-admin", "AdminPass-12")
	createReseller(t, ts, admin, "limited", 1, 10240, 1024)
	addMember(t, ts, admin, "limited", "limited-owner", "ResellerL-12")
	session := resellerLogin(t, ts, "limited-owner", "ResellerL-12")
	planID := createResellerPlan(t, ts, session, "limited-starter")

	var success atomic.Int32
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			client := newTestClient(t)
			login := postJSON(t, client, ts.URL+"/api/auth/login", map[string]any{"username": "limited-owner", "password": "ResellerL-12"})
			var body map[string]any
			decodeBody(t, login, &body)
			csrf, _ := body["csrf_token"].(string)
			req, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/reseller/customers", bytes.NewReader(mustJSON(map[string]any{
				"client_name": fmt.Sprintf("race-%d", i), "password": "CustomerPw-12", "plan_id": planID,
			})))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("X-CSRF-Token", csrf)
			resp, err := client.Do(req)
			if err != nil {
				t.Errorf("race create: %v", err)
				return
			}
			defer resp.Body.Close()
			if resp.StatusCode == http.StatusAccepted {
				success.Add(1)
			}
		}(i)
	}
	wg.Wait()
	if success.Load() != 1 {
		t.Fatalf("expected one successful create, got %d", success.Load())
	}

	usage, err := store.Resellers().Usage(t.Context(), "limited")
	if err != nil || usage.Tenants != 1 {
		t.Fatalf("usage after race: %+v %v", usage, err)
	}
	reduce := resellerJSON(t, ts, admin, http.MethodPatch, "/api/admin/resellers/limited", map[string]any{"max_tenants": 0, "max_disk_mb": 1})
	if reduce.StatusCode != http.StatusConflict {
		t.Fatalf("reduce below commitment status=%d", reduce.StatusCode)
	}

	customers, err := store.Resellers().ListTenants(t.Context(), "limited")
	if err != nil || len(customers) != 1 {
		t.Fatalf("customers: %+v %v", customers, err)
	}
	closeResp := resellerJSON(t, ts, session, http.MethodPost, fmt.Sprintf("/api/reseller/customers/%d/close", customers[0].ID), map[string]any{})
	if closeResp.StatusCode != http.StatusAccepted {
		t.Fatalf("close status=%d", closeResp.StatusCode)
	}
	usage, err = store.Resellers().Usage(t.Context(), "limited")
	if err != nil || usage.Tenants != 0 {
		t.Fatalf("reservation not released: %+v %v", usage, err)
	}
}

func TestResellerMFARequired(t *testing.T) {
	db, store := resellerTestStore(t)
	hash, err := auth.HashPassword("ResellerM-12")
	if err != nil {
		t.Fatal(err)
	}
	user, err := store.Users().Create(t.Context(), repository.User{Role: repository.RoleReseller, Username: "mfa-reseller", PasswordHash: hash, Status: "active"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Resellers().Create(t.Context(), repository.Reseller{ID: "mfa-house", Slug: "mfa-house", DisplayName: "MFA House", Status: "active"}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Resellers().AddMember(t.Context(), repository.ResellerMembership{UserID: user.ID, ResellerID: "mfa-house", Role: "owner"}); err != nil {
		t.Fatal(err)
	}
	server := NewServer(store, Config{SessionTTL: time.Hour, CookieSecure: false, JobSecrets: jobTestKey(t)})
	ts := httptest.NewServer(server.Handler())
	t.Cleanup(ts.Close)
	resp := postJSON(t, newTestClient(t), ts.URL+"/api/auth/login", map[string]any{"username": "mfa-reseller", "password": "ResellerM-12"})
	var body map[string]any
	decodeBody(t, resp, &body)
	if resp.StatusCode != http.StatusForbidden || body["code"] != "mfa_enrollment_required" {
		t.Fatalf("expected reseller MFA enrollment, status=%d body=%#v", resp.StatusCode, body)
	}
	_ = db
}

func resellerTestStore(t *testing.T) (*sql.DB, *sqlite.Store) {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+filepath.Join(t.TempDir(), "resellers.db")+"?_pragma=foreign_keys(1)&_pragma=busy_timeout(10000)")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := migrator.Apply(db, os.DirFS("../../migrations"), false); err != nil {
		t.Fatal(err)
	}
	return db, sqlite.NewStore(db)
}

func resellerTestServer(t *testing.T) (*sql.DB, *httptest.Server, *sqlite.Store) {
	t.Helper()
	db, store := resellerTestStore(t)
	hash, err := auth.HashPassword("AdminPass-12")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Users().Create(t.Context(), repository.User{Role: repository.RoleAdmin, Username: "panel-admin", PasswordHash: hash, Status: "active"}); err != nil {
		t.Fatal(err)
	}
	server := NewServer(store, Config{SessionTTL: time.Hour, CookieSecure: false, DisableAdminMFA: true, JobSecrets: jobTestKey(t)})
	ts := httptest.NewServer(server.Handler())
	t.Cleanup(ts.Close)
	return db, ts, store
}

type resellerSession struct {
	client *http.Client
	csrf   string
}

func resellerLogin(t *testing.T, ts *httptest.Server, username, password string) resellerSession {
	t.Helper()
	client := newTestClient(t)
	resp := postJSON(t, client, ts.URL+"/api/auth/login", map[string]any{"username": username, "password": password})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("login %s status=%d", username, resp.StatusCode)
	}
	var body map[string]any
	decodeBody(t, resp, &body)
	csrf, _ := body["csrf_token"].(string)
	if csrf == "" {
		t.Fatalf("missing csrf for %s: %#v", username, body)
	}
	return resellerSession{client: client, csrf: csrf}
}

func resellerJSON(t *testing.T, ts *httptest.Server, session resellerSession, method, path string, payload any) *http.Response {
	t.Helper()
	var body *bytes.Reader
	if payload != nil {
		body = bytes.NewReader(mustJSON(payload))
	} else {
		body = bytes.NewReader(nil)
	}
	req, err := http.NewRequestWithContext(context.Background(), method, ts.URL+path, body)
	if err != nil {
		t.Fatal(err)
	}
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if method != http.MethodGet {
		req.Header.Set("X-CSRF-Token", session.csrf)
	}
	resp, err := session.client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = resp.Body.Close() })
	return resp
}

func createReseller(t *testing.T, ts *httptest.Server, admin resellerSession, slug string, maxTenants, maxDisk, maxRAM int64) {
	t.Helper()
	resp := resellerJSON(t, ts, admin, http.MethodPost, "/api/admin/resellers", map[string]any{
		"display_name": slug, "slug": slug, "max_tenants": maxTenants, "max_disk_mb": maxDisk, "max_ram_mb": maxRAM,
		"allowed_features": []string{"mysql", "mailcow"},
	})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create reseller %s status=%d", slug, resp.StatusCode)
	}
}

func addMember(t *testing.T, ts *httptest.Server, admin resellerSession, reseller, username, password string) {
	t.Helper()
	resp := resellerJSON(t, ts, admin, http.MethodPost, "/api/admin/resellers/"+reseller+"/members", map[string]any{
		"username": username, "password": password, "role": "owner",
	})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("add member %s status=%d", username, resp.StatusCode)
	}
}

func createResellerPlan(t *testing.T, ts *httptest.Server, session resellerSession, slug string) int64 {
	t.Helper()
	resp := resellerJSON(t, ts, session, http.MethodPost, "/api/reseller/plans", map[string]any{
		"name": slug, "slug": slug, "price_cents": 0, "currency": "USD", "interval": "monthly",
		"limits": map[string]int64{"max_sites": 2, "max_disk_mb": 1024, "max_memory_mb": 512, "max_cpu_cores": 1, "max_database_size_mb": 512, "mailcow_quota_mb": 256},
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("create plan %s status=%d", slug, resp.StatusCode)
	}
	var plan repository.Plan
	decodeBody(t, resp, &plan)
	return plan.ID
}

func createResellerCustomer(t *testing.T, ts *httptest.Server, session resellerSession, name string, planID int64) int64 {
	t.Helper()
	resp := resellerJSON(t, ts, session, http.MethodPost, "/api/reseller/customers", map[string]any{
		"client_name": name, "password": "CustomerPw-12", "plan_id": planID,
	})
	if resp.StatusCode != http.StatusAccepted {
		t.Fatalf("create customer %s status=%d", name, resp.StatusCode)
	}
	var body map[string]any
	decodeBody(t, resp, &body)
	customer, _ := body["customer"].(map[string]any)
	id, _ := customer["ID"].(float64)
	if id == 0 {
		id, _ = customer["id"].(float64)
	}
	if id == 0 {
		t.Fatalf("missing customer id: %#v", body)
	}
	return int64(id)
}

func mustJSON(v any) []byte {
	raw, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return raw
}
