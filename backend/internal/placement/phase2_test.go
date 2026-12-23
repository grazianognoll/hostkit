package placement

import (
	"context"
	"net/netip"
	"testing"
	"time"

	"github.com/emanuele/hostkit/backend/internal/storage/repository"
)

func TestPublicIPsPreferNodeThenFallback(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	node, err := store.Agents().Create(ctx, repository.Agent{
		Name: "edge-a", URL: "https://a.example", Token: "token", Status: "active",
		PublicIPv4: "203.0.113.10", PublicIPv6: "2001:db8::10", CapacityMaxTenants: 4,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Agents().TouchLastSeen(ctx, node.ID); err != nil {
		t.Fatal(err)
	}
	tenant, err := store.Tenants().Create(ctx, repository.Tenant{ClientName: "dns-node", Status: "active"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := PlaceTenant(ctx, store, tenant.ID, &node.ID); err != nil {
		t.Fatal(err)
	}
	global := map[netip.Addr]bool{netip.MustParseAddr("198.51.100.1"): true}
	got, err := PublicIPsForTenant(ctx, store, tenant.ID, global)
	if err != nil {
		t.Fatal(err)
	}
	if got.Source != "node" || len(got.IPv4) != 1 || got.IPv4[0] != "203.0.113.10" || len(got.IPv6) != 1 || got.IPv6[0] != "2001:db8::10" {
		t.Fatalf("node targets %+v", got)
	}

	empty, err := store.Agents().Create(ctx, repository.Agent{Name: "edge-b", URL: "https://b.example", Token: "token", Status: "active", CapacityMaxTenants: 4})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Agents().TouchLastSeen(ctx, empty.ID); err != nil {
		t.Fatal(err)
	}
	fallbackTenant, err := store.Tenants().Create(ctx, repository.Tenant{ClientName: "dns-fallback", Status: "active"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := PlaceTenant(ctx, store, fallbackTenant.ID, &empty.ID); err != nil {
		t.Fatal(err)
	}
	fallback, err := PublicIPsForTenant(ctx, store, fallbackTenant.ID, global)
	if err != nil {
		t.Fatal(err)
	}
	if fallback.Source != "global" || len(fallback.IPv4) != 1 || fallback.IPv4[0] != "198.51.100.1" {
		t.Fatalf("fallback targets %+v", fallback)
	}
}

func TestMigrationReservesCapacityAndRejectsOverlap(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	mustActor(t, store)
	source := mustNode(t, store, "source", 4)
	target := mustNode(t, store, "target", 1)
	tenant := mustTenant(t, store, "mover", source.ID)

	if err := store.WithDatabaseTransaction(ctx, tenant.ID, func(ctx context.Context) error {
		_, err := PlanMigration(ctx, store, tenant.ID, target.ID, 1, "once")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	reserved, err := store.Agents().ByID(ctx, target.ID)
	if err != nil {
		t.Fatal(err)
	}
	if reserved.ReservedTenants != 1 {
		t.Fatalf("target reservation %+v", reserved)
	}
	if err := store.WithDatabaseTransaction(ctx, tenant.ID, func(ctx context.Context) error {
		_, err := PlanMigration(ctx, store, tenant.ID, target.ID, 1, "")
		return err
	}); err != ErrMigrationActive {
		t.Fatalf("concurrent migration: %v", err)
	}

	other := mustTenant(t, store, "other", source.ID)
	if err := store.WithDatabaseTransaction(ctx, other.ID, func(ctx context.Context) error {
		_, err := PlanMigration(ctx, store, other.ID, target.ID, 1, "")
		return err
	}); err != ErrNoCapacity {
		t.Fatalf("overcommit: %v", err)
	}
}

func TestMigrationHappyPathBumpsGenerationAndRollbackKeepsTenant(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	mustActor(t, store)
	source := mustNode(t, store, "source", 4)
	target := mustNode(t, store, "target", 4)
	tenant := mustTenant(t, store, "mover", source.ID)
	placed, err := store.Placements().ByTenantID(ctx, tenant.ID)
	if err != nil {
		t.Fatal(err)
	}
	var migration repository.TenantMigration
	if err := store.WithDatabaseTransaction(ctx, tenant.ID, func(ctx context.Context) error {
		var err error
		migration, err = PlanMigration(ctx, store, tenant.ID, target.ID, 1, "")
		return err
	}); err != nil {
		t.Fatal(err)
	}

	for i := 0; i < 8 && migration.Status != "completed" && migration.Status != "failed"; i++ {
		migration = advanceAndFinish(t, store, migration.ID, migration.Status == "verifying")
	}
	if migration.Status != "completed" {
		t.Fatalf("status %s error %s", migration.Status, migration.Error)
	}
	moved, err := store.Placements().ByTenantID(ctx, tenant.ID)
	if err != nil {
		t.Fatal(err)
	}
	if moved.WebNodeID == nil || *moved.WebNodeID != target.ID || moved.Generation != placed.Generation+1 {
		t.Fatalf("placement %+v", moved)
	}
	staleGen := placed.Generation
	stale, err := store.Jobs().Create(ctx, repository.Job{Type: "agent_action", ActorID: 1, TenantID: &tenant.ID, Payload: `{"action":"collect_resource_usage","input":{}}`, Status: repository.JobPending, NodeID: placed.WebNodeID, PlacementGeneration: &staleGen})
	if err != nil {
		t.Fatal(err)
	}
	if err := FenceJob(ctx, store, stale); err == nil {
		t.Fatal("stale source job was accepted after cutover")
	}
	sourceAfter, _ := store.Agents().ByID(ctx, source.ID)
	targetAfter, _ := store.Agents().ByID(ctx, target.ID)
	if sourceAfter.ReservedTenants != 0 || targetAfter.ReservedTenants != 1 {
		t.Fatalf("reservations source=%d target=%d", sourceAfter.ReservedTenants, targetAfter.ReservedTenants)
	}

	rollbackTenant := mustTenant(t, store, "stay", source.ID)
	var rollback repository.TenantMigration
	if err := store.WithDatabaseTransaction(ctx, rollbackTenant.ID, func(ctx context.Context) error {
		var err error
		rollback, err = PlanMigration(ctx, store, rollbackTenant.ID, target.ID, 1, "")
		if err != nil {
			return err
		}
		rollback, err = AdvanceMigration(ctx, store, rollback.ID, false)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	rolled, err := RollbackMigration(ctx, store, rollback.ID)
	if err != nil {
		t.Fatal(err)
	}
	if rolled.Status != "rolling_back" && rolled.Status != "rolled_back" {
		t.Fatalf("rollback status %s", rolled.Status)
	}
	stay, err := store.Placements().ByTenantID(ctx, rollbackTenant.ID)
	if err != nil {
		t.Fatal(err)
	}
	if stay.WebNodeID == nil || *stay.WebNodeID != source.ID {
		t.Fatalf("rollback moved tenant %+v", stay)
	}
	targetAfterRollback, _ := store.Agents().ByID(ctx, target.ID)
	if targetAfterRollback.ReservedTenants != 1 {
		t.Fatalf("target reservation after rollback %d", targetAfterRollback.ReservedTenants)
	}
}

func TestTopologyValidation(t *testing.T) {
	if _, err := ValidatePublicIPv4("203.0.113.8"); err != nil {
		t.Fatal(err)
	}
	if _, err := ValidatePublicIPv4("2001:db8::1"); err == nil {
		t.Fatal("expected ipv4 rejection")
	}
	if _, err := ValidateIngressEndpoint("https://edge.example.test"); err != nil {
		t.Fatal(err)
	}
	if _, err := ValidateIngressEndpoint("not a host"); err == nil {
		t.Fatal("expected ingress rejection")
	}
}

func mustActor(t *testing.T, store repository.Store) {
	t.Helper()
	if _, err := store.Users().Create(context.Background(), repository.User{Role: repository.RoleAdmin, Username: "operator", PasswordHash: "hash", Status: "active"}); err != nil {
		t.Fatal(err)
	}
}

func mustNode(t *testing.T, store repository.Store, name string, slots int64) repository.Agent {
	t.Helper()
	node, err := store.Agents().Create(context.Background(), repository.Agent{
		Name: name, URL: "https://" + name + ".example", Token: "token", Status: "active", CapacityMaxTenants: slots,
	})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	node.LastSeenAt = &now
	if err := store.Agents().TouchLastSeen(context.Background(), node.ID); err != nil {
		t.Fatal(err)
	}
	return node
}

func mustTenant(t *testing.T, store repository.Store, name string, nodeID int64) repository.Tenant {
	t.Helper()
	tenant, err := store.Tenants().Create(context.Background(), repository.Tenant{ClientName: name, Status: "active"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := PlaceTenant(context.Background(), store, tenant.ID, &nodeID); err != nil {
		t.Fatal(err)
	}
	return tenant
}

func advanceAndFinish(t *testing.T, store repository.Store, id int64, cutover bool) repository.TenantMigration {
	t.Helper()
	ctx := context.Background()
	migration, err := AdvanceMigration(ctx, store, id, cutover)
	if err != nil {
		t.Fatal(err)
	}
	if migration.CurrentJobID != nil {
		job, err := store.Jobs().ClaimNextPending(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if job.ID != *migration.CurrentJobID {
			t.Fatalf("claimed job %d, want migration job %d", job.ID, *migration.CurrentJobID)
		}
		if err := store.Jobs().Finish(repository.WithJobOwner(ctx, job), job.ID, repository.JobSucceeded, job.Payload, nil); err != nil {
			t.Fatal(err)
		}
		finished, err := store.Jobs().ByID(ctx, job.ID)
		if err != nil {
			t.Fatal(err)
		}
		if err := OnMigrationJob(ctx, store, finished); err != nil {
			t.Fatal(err)
		}
		migration, err = store.Migrations().ByID(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
	}
	return migration
}
