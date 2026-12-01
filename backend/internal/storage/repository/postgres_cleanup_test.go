package repository_test

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/emanuele/hostkit/backend/internal/storage/postgres"
	"github.com/emanuele/hostkit/backend/internal/storage/repository"
	"github.com/emanuele/hostkit/backend/internal/storage/sqlite"
)

func TestPostgresCleanupStorage(t *testing.T) {
	t.Run("SQLite", func(t *testing.T) {
		db := openDatabaseLimitStore(t, "sqlite", filepath.Join(t.TempDir(), "cleanup.db"), os.DirFS("../../../migrations"))
		checkCleanupStorage(t, sqlite.NewStore(db))
	})
	t.Run("PostgreSQL", func(t *testing.T) {
		dsn := os.Getenv("HOSTKIT_TEST_PG_CLEANUP_DSN")
		if dsn == "" {
			t.Skip("set HOSTKIT_TEST_PG_CLEANUP_DSN to a disposable PostgreSQL control database")
		}
		db := openDatabaseLimitStore(t, "postgres", dsn, os.DirFS("../../../migrations-pg"))
		checkCleanupStorage(t, postgres.NewStore(db))
	})
}

func checkCleanupStorage(t *testing.T, store repository.Store) {
	t.Helper()
	ctx := t.Context()
	tenant, err := store.Tenants().Create(ctx, repository.Tenant{ClientName: "cleanup-storage", Status: "active"})
	if err != nil {
		t.Fatal(err)
	}
	db, err := store.ManagedDatabases().Create(ctx, repository.ManagedDatabase{
		TenantID: tenant.ID, DBName: tenant.SystemID + "_cleanup", Engine: "postgres", Status: "over_quota", SizeLimitMB: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Microsecond)
	window := repository.CleanupWindow{
		TenantID: tenant.ID, DatabaseID: db.ID, OpenedBy: 1, OpenedAt: now.Add(-time.Hour), ExpiresAt: now,
	}
	cleanup := store.PostgresCleanup()
	wrongTenant := window
	wrongTenant.TenantID++
	if err := cleanup.OpenWindow(ctx, wrongTenant, true); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("cross-tenant window insert = %v", err)
	}
	if err := cleanup.OpenWindow(ctx, window, true); err != nil {
		t.Fatal(err)
	}
	duplicate := window
	duplicate.OpenedAt = window.OpenedAt.Add(time.Minute)
	if err := cleanup.OpenWindow(ctx, duplicate, false); err == nil {
		t.Fatal("stored two open windows on one database")
	}
	if got, err := cleanup.ActiveWindow(ctx, tenant.ID, db.ID); err != nil || got != window {
		t.Fatalf("round trip = %+v, %v", got, err)
	}
	if _, err := cleanup.ActiveWindow(ctx, tenant.ID+1, db.ID); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("cross-tenant lookup = %v", err)
	}
	if due, err := cleanup.DueWindows(ctx, now.Add(-time.Microsecond)); err != nil || len(due) != 0 {
		t.Fatalf("window became due early: %+v, %v", due, err)
	}
	due, err := cleanup.DueWindows(ctx, now)
	if err != nil || len(due) != 1 || due[0] != window {
		t.Fatalf("windows due = %+v, %v", due, err)
	}
	for i := 0; i < 2; i++ {
		err := store.WithDatabaseTransaction(ctx, tenant.ID, func(ctx context.Context) error {
			return repository.CloseCleanupWindow(ctx, store, due[0], now, repository.CleanupExpired)
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	if logs, err := store.AuditLogs().List(ctx, repository.AuditFilter{TenantID: &tenant.ID, Action: "database.cleanup.close", Limit: 20}); err != nil ||
		len(logs) != 1 || logs[0].ActorRole != "system" {
		t.Fatalf("expiry audit entries = %+v, %v", logs, err)
	}
	adminWindow := window
	adminWindow.OpenedAt, adminWindow.ExpiresAt = now, now.Add(time.Hour)
	if err := cleanup.OpenWindow(ctx, adminWindow, false); err != nil {
		t.Fatal(err)
	}
	for _, check := range []struct {
		since time.Time
		count int
	}{
		{now.Add(-2 * time.Hour), 1}, {now.Add(-time.Hour), 0},
	} {
		if count, err := cleanup.CountCustomerOpens(ctx, tenant.ID, check.since); err != nil || count != check.count {
			t.Fatalf("opens since %v = %d, %v", check.since, count, err)
		}
	}
}
