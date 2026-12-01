package jobs

import (
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"sync/atomic"
	"testing"

	"github.com/emanuele/hostkit/backend/internal/agentclient"
	"github.com/emanuele/hostkit/backend/internal/agenttest"
	"github.com/emanuele/hostkit/backend/internal/storage/sqlite"
	"github.com/emanuele/hostkit/backend/internal/storage/sqlite/migrator"

	"github.com/emanuele/hostkit/backend/internal/storage/repository"
)

func TestPostgresObjectDrift(t *testing.T) {
	const scope = "tenant_database:tenant_reader"
	desired := inventoryTarget{PostgresObjectGrants: map[string]postgresObjectGrant{
		"grant:" + scope: {ID: 15, Privilege: "SELECT"},
	}}
	actual := tenantInventory{Sections: map[string]map[string]string{postgresObjectInventory: {
		scope + ":table:missing":                        "-",
		scope + ":table:extra":                          "SELECT,UPDATE",
		scope + `:sequence:"has:colon"`:                 "SELECT",
		scope + ":default_table:owner":                  "-",
		"tenant_database:tenant_ungranted:table:extras": "INSERT",
	}}}
	drifts := diffInventory(7, desired, actual)
	if len(drifts) != 4 {
		t.Fatalf("got %v", drifts)
	}
	for key, d := range drifts {
		action, input := correctiveAction(repository.Tenant{ID: 7}, desired, actual, d, drifts)
		switch key.resource {
		case scope + ":table:missing", scope + ":default_table:owner":
			if d.Actual != "absent" || d.Expected != "SELECT" || action != postgresObjectRepairAction || input["grant_id"] != int64(15) {
				t.Fatalf("missing privilege repair: %+v %s %v", d, action, input)
			}
		default:
			if action != "" {
				t.Fatalf("unexpected extra privilege repair: %+v %s", d, action)
			}
		}
	}
}

func TestPostgresObjectRepairScope(t *testing.T) {
	ctx := t.Context()
	sqlDB := mustOpenDB(t)
	if err := migrator.Apply(sqlDB, os.DirFS("../../migrations"), false); err != nil {
		t.Fatal(err)
	}
	store := sqlite.NewStore(sqlDB)
	createGrant := func(name string) (repository.Tenant, repository.ManagedDatabase, repository.ManagedDatabaseUser, repository.ManagedDatabaseGrant) {
		t.Helper()
		tenant, err := store.Tenants().Create(ctx, repository.Tenant{ClientName: name, Status: "active"})
		if err != nil {
			t.Fatal(err)
		}
		db, err := store.ManagedDatabases().Create(ctx, repository.ManagedDatabase{
			TenantID: tenant.ID, Engine: "postgres", DBName: tenant.SystemID + "_db", Status: "over_quota", SizeLimitMB: 100,
		})
		if err != nil {
			t.Fatal(err)
		}
		user, err := store.ManagedDatabaseUsers().Create(ctx, repository.ManagedDatabaseUser{
			TenantID: tenant.ID, Engine: "postgres", Username: tenant.SystemID + "_reader", Status: "active",
		})
		if err != nil {
			t.Fatal(err)
		}
		grant, err := store.ManagedDatabaseGrants().Create(ctx, repository.ManagedDatabaseGrant{
			DatabaseID: db.ID, UserID: user.ID, Privilege: "SELECT",
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := store.SetDatabaseOperation(ctx, "grant", tenant.ID, grant.ID, repository.DatabaseOperation{Status: "active"}); err != nil {
			t.Fatal(err)
		}
		return tenant, db, user, grant
	}
	tenant, db, user, grant := createGrant("repair owner")
	_, _, _, other := createGrant("other tenant")
	d, err := store.Drift().Create(ctx, repository.Drift{TenantID: tenant.ID, Kind: postgresObjectInventory,
		Resource: db.DBName + ":" + user.Username + ":table:missing", Expected: "SELECT", Actual: "absent"})
	if err != nil {
		t.Fatal(err)
	}
	var called atomic.Int32
	agent := agenttest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		called.Add(1)
		var request agentclient.ExecuteRequest
		var fields map[string]string
		if json.NewDecoder(r.Body).Decode(&request) != nil || json.Unmarshal(request.Payload, &fields) != nil ||
			request.Tenant != tenant.SystemID || request.Action != "postgres_repair_object_grants" ||
			fields["db_name"] != db.DBName || fields["username"] != user.Username || fields["privilege"] != "SELECT" {
			t.Error("unexpected signed repair request")
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		_, _ = w.Write([]byte(`{"status":"ok"}`))
	}))
	client := agentclient.New(agent.URL, "test")
	w := NewWorker(store, client, slog.Default(), nil)
	repair := func(grantID int64) error {
		raw, err := json.Marshal(map[string]any{"grant_id": grantID, "db_name": "spoofed", "privilege": "ALL"})
		if err != nil {
			t.Fatal(err)
		}
		return w.repairPostgresObjects(ctx, tenant, client, JobPayload{Input: raw, ReconcileDriftID: d.ID})
	}
	if err := repair(other.ID); !errors.Is(err, errRepairSuperseded) || called.Load() != 0 {
		t.Fatalf("cross-tenant repair reached the agent or returned an unexpected error: %v", err)
	}
	if err := repair(grant.ID); err != nil || called.Load() != 1 {
		t.Fatalf("own repair did not reach the agent: %v", err)
	}
	if err := store.SetDatabaseOperation(ctx, "grant", tenant.ID, grant.ID, repository.DatabaseOperation{Status: "deleting"}); err != nil {
		t.Fatal(err)
	}
	if err := repair(grant.ID); !errors.Is(err, errRepairSuperseded) || called.Load() != 1 {
		t.Fatalf("stale repair reached the agent or returned an unexpected error: %v", err)
	}
}
