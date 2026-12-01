package api

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/emanuele/hostkit/backend/internal/agentclient"
	"github.com/emanuele/hostkit/backend/internal/agenttest"
	"github.com/emanuele/hostkit/backend/internal/jobs"
	"github.com/emanuele/hostkit/backend/internal/storage/repository"
	"github.com/emanuele/hostkit/backend/internal/storage/sqlite"
)

func TestTenantQuotaGuardsSiteCreation(t *testing.T) {
	db := mustOpenTestDB(t)
	seedAuthFixture(t, db)
	store := sqlite.NewStore(db)
	ctx := context.Background()
	tenant, err := store.Tenants().ByID(ctx, 1)
	if err != nil {
		t.Fatal(err)
	}
	limit := int64(1)
	if err := store.Plans().SetOverrides(ctx, tenant.ID, repository.LimitOverrides{"max_disk_mb": &limit}); err != nil {
		t.Fatal(err)
	}
	var disk atomic.Int64
	disk.Store(1 << 20)
	agent := agenttest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request agentclient.ExecuteRequest
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil || request.Tenant != tenant.SystemID ||
			request.Action != "collect_resource_usage" || r.Header.Get("X-Agent-Signature") == "" {
			t.Errorf("unexpected agent measurement request: %+v %v", request, err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		var payload struct {
			Tenant string `json:"tenant_linux_user"`
		}
		if err := json.Unmarshal(request.Payload, &payload); err != nil || payload.Tenant != tenant.SystemID {
			t.Errorf("usage payload crossed tenant boundaries: %+v %v", payload, err)
		}
		if disk.Load() < 0 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		output, _ := json.Marshal(map[string]int64{"disk_bytes": disk.Load()})
		_ = json.NewEncoder(w).Encode(agentclient.ExecuteResponse{Status: "ok", Output: string(output)})
	}))
	defer agent.Close()
	server := NewServer(store, Config{AgentClient: agentclient.New(agent.URL, "token")})
	principal := Principal{User: repository.User{TenantID: &tenant.ID}}
	ctx = context.WithValue(ctx, principalContextKey{}, principal)
	site := func(body string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodPost, "/api/me/sites", strings.NewReader(body)).WithContext(ctx)
		out := httptest.NewRecorder()
		server.handleMeSites(out, r)
		return out
	}
	if out := site(`{"name":"test","tenant_id":2}`); out.Code != http.StatusBadRequest {
		t.Fatalf("site creation accepted a supplied tenant: %d %s", out.Code, out.Body)
	}
	if out := site(`{"name":"test"}`); out.Code != http.StatusForbidden {
		t.Fatalf("over-quota creation: %d %s", out.Code, out.Body)
	}
	out := httptest.NewRecorder()
	server.handleMeResourceUsage(out, httptest.NewRequest(http.MethodGet, "/api/me/resource-usage", nil).WithContext(ctx))
	if out.Code != http.StatusOK || !strings.Contains(out.Body.String(), `"over_quota":true`) || !strings.Contains(out.Body.String(), `"disk_limit_bytes":1048576`) {
		t.Fatalf("usage response: %d %s", out.Code, out.Body)
	}
	disk.Store(-1)
	if out := site(`{"name":"test"}`); out.Code != http.StatusServiceUnavailable {
		t.Fatalf("site creation accepted without fresh usage: %d %s", out.Code, out.Body)
	}
	disk.Store((1 << 20) - 1)
	if out := site(`{"name":"test"}`); out.Code != http.StatusCreated {
		t.Fatalf("under-quota creation: %d %s", out.Code, out.Body)
	}
	sites, err := store.Sites().ListByTenantID(ctx, tenant.ID)
	if err != nil || len(sites) != 1 {
		t.Fatalf("tenant's created sites: %v %v", sites, err)
	}
}

func TestResourceJobsResolvePlanAndSitesFromStorage(t *testing.T) {
	db := mustOpenTestDB(t)
	seedAuthFixture(t, db)
	store := sqlite.NewStore(db)
	ctx := context.Background()
	tenant, err := store.Tenants().ByID(ctx, 1)
	if err != nil {
		t.Fatal(err)
	}
	owned, err := store.Sites().Create(ctx, repository.Site{TenantID: 1, Name: "owned"})
	if err != nil {
		t.Fatal(err)
	}
	foreign, err := store.Sites().Create(ctx, repository.Site{TenantID: 2, Name: "foreign"})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Sites().ConfirmDeployment(ctx, 1, owned.ID, "active"); err != nil {
		t.Fatal(err)
	}
	for _, item := range []repository.Domain{
		{SiteID: owned.ID, Hostname: "verified.example", Active: true},
		{SiteID: owned.ID, Hostname: "unchecked.example", Active: true, DNSStatus: "configured"},
		{SiteID: owned.ID, Hostname: "inactive.example"},
		{SiteID: foreign.ID, Hostname: "foreign.example", Active: true},
	} {
		domain, err := store.Domains().Create(ctx, item)
		if err != nil {
			t.Fatal(err)
		}
		if item.Active && item.Hostname != "unchecked.example" {
			if err := store.Domains().SetVerified(ctx, domain.ID, true); err != nil {
				t.Fatal(err)
			}
		}
	}
	maxMemory := int64(64)
	if err := store.Plans().SetOverrides(ctx, 1, repository.LimitOverrides{"max_memory_mb": &maxMemory}); err != nil {
		t.Fatal(err)
	}
	agent := agenttest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request agentclient.ExecuteRequest
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil || request.Tenant != tenant.SystemID {
			t.Errorf("wrong agent request tenant: %+v %v", request, err)
		}
		if request.Action == "set_container_limits" {
			var input struct {
				Sites []struct {
					ID      int64
					Runtime string
					Domains []string
				} `json:"sites"`
				UID          int64   `json:"unix_uid"`
				CPU          float64 `json:"cpu_cores"`
				Memory       int     `json:"memory_mb"`
				PIDs         int     `json:"pids_limit"`
				TotalCPU     int     `json:"total_cpu_cores"`
				TotalMemory  int     `json:"total_memory_mb"`
				TotalPIDs    int     `json:"total_pids"`
				Slots        int     `json:"runtime_slots"`
				ServiceCount int     `json:"runtime_services"`
			}
			if err := json.Unmarshal(request.Payload, &input); err != nil ||
				len(input.Sites) != 1 || input.Sites[0].ID != owned.ID || input.Sites[0].Runtime != "static" || len(input.Sites[0].Domains) != 1 || input.Sites[0].Domains[0] != "verified.example" || input.UID != tenant.UnixUID ||
				input.CPU != 2 || input.Memory != 64 || input.PIDs != 256 ||
				input.TotalCPU != 8 || input.TotalMemory != 5120 || input.TotalPIDs != 1280 || input.Slots != 20 || input.ServiceCount != 1 {
				t.Errorf("input escaped authoritative resource scope: %+v %v", input, err)
			}
		}
		_ = json.NewEncoder(w).Encode(agentclient.ExecuteResponse{Status: "ok", Output: `{"disk_bytes":123,"container_count":1}`})
	}))
	defer agent.Close()
	worker := jobs.NewWorker(store, agentclient.New(agent.URL, "token"), slog.Default(), nil)
	for action, input := range map[string]map[string]any{
		"set_container_limits":   {"sITEs": []map[string]any{{"id": foreign.ID, "domains": []string{"foreign.example"}}}, "unix_uid": 77, "cpu_cores": 400, "memory_mb": 999, "pidſ_limit": 1, "TOTAL_CPU_CORES": 128, "total_memory_mb": 262144, "total_pidſ": 4096, "runtime_slotſ": 500, "runtime_serviceſ": 0},
		"collect_resource_usage": {"disk_limit_mb": 5},
	} {
		raw, _ := json.Marshal(input)
		payload, _ := json.Marshal(jobs.JobPayload{Action: action, Input: raw})
		job, err := store.Jobs().Create(ctx, repository.Job{TenantID: &tenant.ID, ActorID: 1, Type: "agent_action", Payload: string(payload), Status: repository.JobPending})
		if err != nil {
			t.Fatal(err)
		}
		if err := worker.ProcessOnce(ctx); err != nil {
			t.Fatal(err)
		}
		updated, err := store.Jobs().ByID(ctx, job.ID)
		if err != nil || updated.Status != repository.JobSucceeded {
			t.Fatalf("resource job did not succeed: %+v %v", updated, err)
		}
	}
	measured, err := store.ResourceUsages().LatestByTenantID(ctx, tenant.ID)
	if err != nil || measured.DiskBytes != 123 || measured.DiskLimitBytes != 10240*1024*1024 {
		t.Fatalf("persisted usage: %+v %v", measured, err)
	}
}
