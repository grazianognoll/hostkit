package repository_test

import (
	"os"
	"testing"

	"github.com/emanuele/hostkit/backend/internal/storage/postgres"
	"github.com/emanuele/hostkit/backend/internal/storage/repository"
	"github.com/emanuele/hostkit/backend/internal/storage/sqlite"
)

func TestManagedDatabaseGrantScope(t *testing.T) {
	t.Run("SQLiteWithoutForeignKeys", func(t *testing.T) {
		db := openDatabaseLimitStore(t, "sqlite", ":memory:", os.DirFS("../../../migrations"))
		db.SetMaxOpenConns(1)
		checkManagedDatabaseGrantScope(t, sqlite.NewStore(db))
	})
	t.Run("PostgreSQL", func(t *testing.T) {
		dsn := os.Getenv("HOSTKIT_TEST_PG_DATABASE_SCOPE_DSN")
		if dsn == "" {
			t.Skip("requires a disposable PostgreSQL panel database")
		}
		db := openDatabaseLimitStore(t, "postgres", dsn, os.DirFS("../../../migrations-pg"))
		checkManagedDatabaseGrantScope(t, postgres.NewStore(db))
	})
}

func checkManagedDatabaseGrantScope(t *testing.T, store repository.Store) {
	ctx := t.Context()
	a, err := store.Tenants().Create(ctx, repository.Tenant{ClientName: "scope-a", Status: "active"})
	if err != nil {
		t.Fatal(err)
	}
	b, err := store.Tenants().Create(ctx, repository.Tenant{ClientName: "scope-b", Status: "active"})
	if err != nil {
		t.Fatal(err)
	}
	db, err := store.ManagedDatabases().Create(ctx, repository.ManagedDatabase{
		TenantID: a.ID, Engine: "postgres", DBName: a.SystemID + "_range", Status: "active", SizeLimitMB: 20,
	})
	if err != nil {
		t.Fatal(err)
	}
	db.Status, db.QuotaBlockLimitMB = "over_quota", db.SizeLimitMB
	if _, err := store.ManagedDatabases().Update(ctx, db); err != nil {
		t.Fatal(err)
	}
	dbs, err := store.ManagedDatabases().ListByTenantID(ctx, a.ID)
	if err != nil || len(dbs) != 1 || dbs[0].Status != "over_quota" || dbs[0].QuotaBlockLimitMB != db.SizeLimitMB {
		t.Fatalf("quota metadata did not round-trip: %+v, %v", dbs, err)
	}
	for _, tc := range []struct {
		tenant repository.Tenant
		engine string
		name   string
		want   bool
	}{
		{a, "mysql", "wrong_engine", false},
		{b, "postgres", "wrong_tenant", false},
		{a, "postgres", "valid", true},
	} {
		u, err := store.ManagedDatabaseUsers().Create(ctx, repository.ManagedDatabaseUser{
			TenantID: tc.tenant.ID, Engine: tc.engine, Username: tc.tenant.SystemID + "_" + tc.name, Status: "active",
		})
		if err != nil {
			t.Fatal(err)
		}
		g, err := store.ManagedDatabaseGrants().Create(ctx, repository.ManagedDatabaseGrant{
			DatabaseID: db.ID, UserID: u.ID, Privilege: "ALL",
		})
		if (err == nil) != tc.want {
			t.Errorf("%s: unexpected grant result %v", tc.name, err)
		}
		if tc.want {
			op, err := store.DatabaseOperation(ctx, "grant", a.ID, g.ID)
			if err != nil || op.Status != "active" {
				t.Fatalf("grant lifecycle metadata = %+v, %v", op, err)
			}
		}
	}
}
