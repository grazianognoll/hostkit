package api

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/emanuele/hostkit/backend/internal/storage/repository"
	"github.com/emanuele/hostkit/backend/internal/storage/sqlite"
)

func TestAdminAgentsEmptyListEncodesJSONArray(t *testing.T) {
	db := mustOpenTestDB(t)
	seedAuthFixture(t, db)
	server := NewServer(sqlite.NewStore(db), Config{DisableAdminMFA: true, JobSecrets: jobTestKey(t)})
	ts := httptest.NewServer(server.Handler())
	t.Cleanup(ts.Close)

	client := newTestClient(t)
	login := postJSON(t, client, ts.URL+"/api/auth/login", map[string]any{"username": "admin", "password": "secret-admin"})
	if login.StatusCode != http.StatusOK {
		t.Fatalf("admin login status=%d", login.StatusCode)
	}
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, ts.URL+"/api/admin/agents", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("list agents status=%d", resp.StatusCode)
	}
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	var body map[string]json.RawMessage
	if err := json.Unmarshal(raw, &body); err != nil {
		t.Fatal(err)
	}
	if string(body["agents"]) != "[]" {
		t.Fatalf("empty agents encoded as %s", raw)
	}
}

func TestResellerPlanDefaultsClampToAllocationCeilings(t *testing.T) {
	_, ts, _ := resellerTestServer(t)
	admin := resellerLogin(t, ts, "panel-admin", "AdminPass-12")
	resp := resellerJSON(t, ts, admin, http.MethodPost, "/api/admin/resellers", map[string]any{
		"display_name": "ceiling", "slug": "ceiling", "max_tenants": 2,
		"max_sites": 3, "max_disk_mb": 2048, "max_db_mb": 1024, "max_ram_mb": 512, "max_cpu_millicores": 1000,
		"allowed_features": []string{"mysql"},
	})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create reseller status=%d", resp.StatusCode)
	}
	addMember(t, ts, admin, "ceiling", "ceiling-owner", "ResellerC-12")
	owner := resellerLogin(t, ts, "ceiling-owner", "ResellerC-12")

	created := resellerJSON(t, ts, owner, http.MethodPost, "/api/reseller/plans", map[string]any{
		"name": "Starter", "slug": "starter", "price_cents": 0,
	})
	if created.StatusCode != http.StatusOK {
		t.Fatalf("default plan status=%d", created.StatusCode)
	}
	var plan repository.Plan
	decodeBody(t, created, &plan)
	if plan.Limits["max_sites"] != 3 || plan.Limits["max_disk_mb"] != 2048 || plan.Limits["max_database_size_mb"] != 1024 ||
		plan.Limits["max_memory_mb"] != 512 || plan.Limits["max_cpu_cores"] != 1 {
		t.Fatalf("unspecified defaults were not clamped: %#v", plan.Limits)
	}

	over := resellerJSON(t, ts, owner, http.MethodPost, "/api/reseller/plans", map[string]any{
		"name": "Too big", "slug": "too-big", "price_cents": 0,
		"limits": map[string]int64{"max_disk_mb": 4096},
	})
	if over.StatusCode != http.StatusConflict {
		t.Fatalf("explicit over-ceiling status=%d", over.StatusCode)
	}
}

func TestActivateProvisionedOnlyMovesProvisioningTenants(t *testing.T) {
	_, store := resellerTestStore(t)
	pending, err := store.Tenants().Create(t.Context(), repository.Tenant{ClientName: "pending-pay", Status: "pending_payment"})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Tenants().ActivateProvisioned(t.Context(), pending.ID); err != nil {
		t.Fatal(err)
	}
	got, err := store.Tenants().ByID(t.Context(), pending.ID)
	if err != nil || got.Status != "pending_payment" {
		t.Fatalf("pending_payment changed: %+v %v", got, err)
	}
	ready, err := store.Tenants().Create(t.Context(), repository.Tenant{ClientName: "ready", Status: "provisioning"})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Tenants().ActivateProvisioned(t.Context(), ready.ID); err != nil {
		t.Fatal(err)
	}
	got, err = store.Tenants().ByID(t.Context(), ready.ID)
	if err != nil || got.Status != "active" {
		t.Fatalf("provisioning tenant status = %+v %v", got, err)
	}
}
