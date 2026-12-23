package jobs

import (
	"context"
	"database/sql"
	"os"
	"testing"

	"github.com/emanuele/hostkit/backend/internal/placement"
	"github.com/emanuele/hostkit/backend/internal/storage/repository"
	"github.com/emanuele/hostkit/backend/internal/storage/sqlite"
	"github.com/emanuele/hostkit/backend/internal/storage/sqlite/migrator"
	_ "modernc.org/sqlite"
)

func TestStalePlacementGenerationFailsJob(t *testing.T) {
	db, err := sql.Open("sqlite", "file:"+t.TempDir()+"/fence.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := migrator.Apply(db, os.DirFS("../../migrations"), false); err != nil {
		t.Fatal(err)
	}
	store := sqlite.NewStore(db)
	ctx := context.Background()
	node, err := store.Agents().Create(ctx, repository.Agent{Name: "n1", URL: "https://n1.example", Token: "token", Status: "active", CapacityMaxTenants: 4})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Agents().TouchLastSeen(ctx, node.ID); err != nil {
		t.Fatal(err)
	}
	tenant, err := store.Tenants().Create(ctx, repository.Tenant{ClientName: "fence", Status: "active"})
	if err != nil {
		t.Fatal(err)
	}
	placed, err := placement.PlaceTenant(ctx, store, tenant.ID, nil)
	if err != nil {
		t.Fatal(err)
	}
	job, err := store.Jobs().Create(ctx, repository.Job{Type: "agent_action", ActorID: 1, TenantID: &tenant.ID, Payload: `{"action":"collect_resource_usage","input":{}}`, Status: repository.JobPending})
	if err != nil {
		t.Fatal(err)
	}
	if job.PlacementGeneration == nil || *job.PlacementGeneration != placed.Generation {
		t.Fatalf("job was not stamped with placement generation: %+v", job)
	}
	placed.Generation = 2
	if _, err := store.Placements().Upsert(ctx, placed); err != nil {
		t.Fatal(err)
	}
	if err := placement.FenceJob(ctx, store, job); err == nil {
		t.Fatal("stale job generation was accepted")
	}
}
