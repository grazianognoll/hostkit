package placement

import (
	"context"
	"database/sql"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/emanuele/hostkit/backend/internal/storage/repository"
	"github.com/emanuele/hostkit/backend/internal/storage/sqlite"
	"github.com/emanuele/hostkit/backend/internal/storage/sqlite/migrator"
	_ "modernc.org/sqlite"
)

func testStore(t *testing.T) repository.Store {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+t.TempDir()+"/place.db?_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := migrator.Apply(db, os.DirFS("../../migrations"), false); err != nil {
		t.Fatal(err)
	}
	return sqlite.NewStore(db)
}

func seen() *time.Time {
	now := time.Now()
	return &now
}

func TestRankFiltersAndTieBreaks(t *testing.T) {
	now := time.Now()
	req := Request{CPUMillicores: 1000, RAMMB: 512, DiskMB: 1024, Tenants: 1, HostMode: "systemd", Region: "eu", Arch: "amd64", Capabilities: []string{"web"}}
	nodes := []repository.Agent{
		{ID: 3, State: "enabled", Region: "eu", Arch: "amd64", HostMode: "systemd", CapabilitiesJSON: `["web"]`, CapacityCPUMillicores: 8000, CapacityRAMMB: 8192, CapacityDiskMB: 100000, CapacityMaxTenants: 10, LastSeenAt: seen()},
		{ID: 1, State: "enabled", Region: "eu", Arch: "amd64", HostMode: "systemd", CapabilitiesJSON: `["web"]`, CapacityCPUMillicores: 8000, CapacityRAMMB: 8192, CapacityDiskMB: 100000, CapacityMaxTenants: 10, LastSeenAt: seen()},
		{ID: 2, State: "draining", Region: "eu", Arch: "amd64", HostMode: "systemd", CapabilitiesJSON: `["web"]`, CapacityMaxTenants: 10, LastSeenAt: seen()},
		{ID: 4, State: "enabled", Region: "us", Arch: "amd64", HostMode: "systemd", CapabilitiesJSON: `["web"]`, CapacityMaxTenants: 10, LastSeenAt: seen()},
		{ID: 5, State: "enabled", Region: "eu", Arch: "arm64", HostMode: "systemd", CapabilitiesJSON: `["web"]`, CapacityMaxTenants: 10, LastSeenAt: seen()},
		{ID: 6, State: "enabled", Region: "eu", Arch: "amd64", HostMode: "container", CapabilitiesJSON: `["web"]`, CapacityMaxTenants: 10, LastSeenAt: seen()},
		{ID: 7, State: "enabled", Region: "eu", Arch: "amd64", HostMode: "systemd", CapabilitiesJSON: `["mail"]`, CapacityMaxTenants: 10, LastSeenAt: seen()},
	}
	ranked := Rank(nodes, req, now)
	if len(ranked) != 2 || ranked[0].ID != 1 || ranked[1].ID != 3 {
		t.Fatalf("ranked %+v", ranked)
	}
}

func TestPlaceTenantFallsBackToLocalAndHonorsDrain(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	tenant, err := store.Tenants().Create(ctx, repository.Tenant{ClientName: "local-only", Status: "provisioning"})
	if err != nil {
		t.Fatal(err)
	}
	placed, err := PlaceTenant(ctx, store, tenant.ID, nil)
	if err != nil || placed.WebNodeID != nil || placed.Generation != 1 {
		t.Fatalf("local fallback %+v %v", placed, err)
	}

	node, err := store.Agents().Create(ctx, repository.Agent{Name: "drain", URL: "https://drain.example", Token: "token", Status: "active", State: "draining", CapacityMaxTenants: 4})
	if err != nil {
		t.Fatal(err)
	}
	_ = store.Agents().TouchLastSeen(ctx, node.ID)
	other, err := store.Tenants().Create(ctx, repository.Tenant{ClientName: "needs-node", Status: "provisioning"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := PlaceTenant(ctx, store, other.ID, nil); err != ErrNoCapacity {
		t.Fatalf("draining node accepted a new placement: %v", err)
	}
	if _, err := PlaceTenant(ctx, store, other.ID, &node.ID); err != ErrPinnedRejected {
		t.Fatalf("pinned draining node accepted: %v", err)
	}
}

func TestConcurrentReservationsDoNotOverbook(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	node, err := store.Agents().Create(ctx, repository.Agent{
		Name: "one-slot", URL: "https://one.example", Token: "token", Status: "active",
		CapacityMaxTenants: 1, CapacityCPUMillicores: 8000, CapacityRAMMB: 8192, CapacityDiskMB: 102400,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Agents().TouchLastSeen(ctx, node.ID); err != nil {
		t.Fatal(err)
	}
	var tenants []repository.Tenant
	for i := 0; i < 2; i++ {
		tenant, err := store.Tenants().Create(ctx, repository.Tenant{ClientName: "race-" + string(rune('a'+i)), Status: "provisioning"})
		if err != nil {
			t.Fatal(err)
		}
		tenants = append(tenants, tenant)
	}
	var success atomic.Int64
	var wg sync.WaitGroup
	for _, tenant := range tenants {
		wg.Add(1)
		go func(tenant repository.Tenant) {
			defer wg.Done()
			err := store.WithDatabaseTransaction(ctx, 0, func(ctx context.Context) error {
				_, err := PlaceTenant(ctx, store, tenant.ID, nil)
				return err
			})
			if err == nil {
				success.Add(1)
			}
		}(tenant)
	}
	wg.Wait()
	if success.Load() != 1 {
		t.Fatalf("successful placements = %d, want 1", success.Load())
	}
	updated, err := store.Agents().ByID(ctx, node.ID)
	if err != nil || updated.ReservedTenants != 1 {
		t.Fatalf("reserved tenants %+v %v", updated, err)
	}
}

func TestFenceRejectsStaleGenerationAndQuarantine(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	node, err := store.Agents().Create(ctx, repository.Agent{Name: "web", URL: "https://web.example", Token: "token", Status: "active", CapacityMaxTenants: 4})
	if err != nil {
		t.Fatal(err)
	}
	_ = store.Agents().TouchLastSeen(ctx, node.ID)
	tenant, err := store.Tenants().Create(ctx, repository.Tenant{ClientName: "fenced", Status: "active"})
	if err != nil {
		t.Fatal(err)
	}
	placed, err := PlaceTenant(ctx, store, tenant.ID, nil)
	if err != nil {
		t.Fatal(err)
	}
	generation := placed.Generation
	job := repository.Job{TenantID: &tenant.ID, NodeID: placed.WebNodeID, PlacementGeneration: &generation}
	if err := FenceJob(ctx, store, job); err != nil {
		t.Fatal(err)
	}
	placed.Generation = 2
	if _, err := store.Placements().Upsert(ctx, placed); err != nil {
		t.Fatal(err)
	}
	if err := FenceJob(ctx, store, job); err == nil {
		t.Fatal("stale generation was accepted")
	}
	placed.Generation = 1
	if _, err := store.Placements().Upsert(ctx, placed); err != nil {
		t.Fatal(err)
	}
	node.State = "quarantined"
	if _, err := store.Agents().Update(ctx, node); err != nil {
		t.Fatal(err)
	}
	if err := FenceJob(ctx, store, job); err != ErrNodeQuarantined {
		t.Fatalf("quarantine fence: %v", err)
	}
}
