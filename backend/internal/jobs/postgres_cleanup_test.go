package jobs

import (
	"database/sql"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"testing"
	"time"

	"github.com/emanuele/hostkit/backend/internal/storage/repository"
	"github.com/emanuele/hostkit/backend/internal/storage/sqlite"
	"github.com/emanuele/hostkit/backend/internal/storage/sqlite/migrator"
)

func TestExpirePostgresCleanup(t *testing.T) {
	ctx := t.Context()
	db := mustOpenDB(t)
	if err := migrator.Apply(db, os.DirFS("../../migrations"), false); err != nil {
		t.Fatal(err)
	}
	store := sqlite.NewStore(db)
	tenant, err := store.Tenants().Create(ctx, repository.Tenant{ClientName: "expiry", Status: "active"})
	if err != nil {
		t.Fatal(err)
	}
	database, err := store.ManagedDatabases().Create(ctx, repository.ManagedDatabase{
		TenantID: tenant.ID, Engine: "postgres", DBName: tenant.SystemID + "_expiry", Status: "over_quota", SizeLimitMB: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Microsecond)
	window := repository.CleanupWindow{DatabaseID: database.ID, TenantID: tenant.ID, OpenedBy: 10, OpenedAt: now.Add(-time.Minute), ExpiresAt: now}
	if err := store.PostgresCleanup().OpenWindow(ctx, window, true); err != nil {
		t.Fatal(err)
	}
	worker := NewWorker(store, nil, slog.Default(), nil)
	if err := worker.expirePostgresCleanup(ctx, now); err != nil {
		t.Fatal(err)
	}
	if _, err := store.PostgresCleanup().ActiveWindow(ctx, tenant.ID, window.DatabaseID); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("expired window still active: %v", err)
	}
	audit, err := store.AuditLogs().List(ctx, repository.AuditFilter{TenantID: &tenant.ID, Action: "database.cleanup.close", Limit: 5})
	if err != nil || len(audit) != 1 {
		t.Fatalf("expiry audit = %+v, %v", audit, err)
	}
	var closed repository.CleanupWindow
	if err := json.Unmarshal([]byte(audit[0].Metadata), &closed); err != nil || closed.ClosedAt == nil ||
		!closed.ClosedAt.Equal(now) || closed.ClosedReason != repository.CleanupExpired {
		t.Fatalf("expiry metadata = %+v, %v", closed, err)
	}
}
