package repository_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/emanuele/hostkit/backend/internal/storage/postgres"
	"github.com/emanuele/hostkit/backend/internal/storage/repository"
	"github.com/emanuele/hostkit/backend/internal/storage/sqlite"
	"github.com/emanuele/hostkit/backend/internal/storage/sqlite/migrator"
)

func TestDatabaseLimitConcurrent(t *testing.T) {
	t.Run("SQLite", func(t *testing.T) {
		db := openDatabaseLimitStore(t, "sqlite", "file:"+filepath.Join(t.TempDir(), "limit.db")+"?_pragma=busy_timeout(10000)&_pragma=foreign_keys(1)", os.DirFS("../../../migrations"))
		checkDatabaseLimit(t, sqlite.NewStore(db))
	})
	t.Run("PostgreSQL", func(t *testing.T) {
		dsn := os.Getenv("HOSTKIT_TEST_PG_DATABASE_LIMIT_DSN")
		if dsn == "" {
			t.Skip("requires an empty disposable PostgreSQL database")
		}
		db := openDatabaseLimitStore(t, "postgres", dsn, os.DirFS("../../../migrations-pg"))
		checkDatabaseLimit(t, postgres.NewStore(db))
	})
}

func openDatabaseLimitStore(t *testing.T, driver, dsn string, migrations fs.FS) *sql.DB {
	t.Helper()
	db, err := sql.Open(driver, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	db.SetMaxOpenConns(8)
	if err := migrator.Apply(db, migrations, driver == "postgres"); err != nil {
		t.Fatal(err)
	}
	return db
}

func checkDatabaseLimit(t *testing.T, store repository.Store) {
	t.Helper()
	ctx := context.Background()
	tenant, err := store.Tenants().Create(ctx, repository.Tenant{ClientName: "database-owner", Status: "active"})
	if err != nil {
		t.Fatal(err)
	}

	const attempts, limit = 20, 3
	results := make(chan error, attempts)
	start := make(chan struct{})
	var workers sync.WaitGroup
	for i := range attempts {
		workers.Add(1)
		go func() {
			defer workers.Done()
			<-start
			_, err := store.ManagedDatabases().CreateWithinLimit(ctx, repository.ManagedDatabase{
				TenantID: tenant.ID, DBName: fmt.Sprintf("%s_db%d", tenant.SystemID, i),
				SizeLimitMB: 256, Status: "active",
			}, limit)
			results <- err
		}()
	}
	close(start)
	workers.Wait()
	close(results)

	successes := 0
	for err := range results {
		switch {
		case err == nil:
			successes++
		case errors.Is(err, repository.ErrDatabaseLimit):
		default:
			t.Errorf("unexpected create error: %v", err)
		}
	}
	rows, err := store.ManagedDatabases().ListByTenantID(ctx, tenant.ID)
	if err != nil || len(rows) != limit || successes != limit {
		t.Fatalf("created %d databases and read %d rows, want %d of each (list error %v)", successes, len(rows), limit, err)
	}
}
