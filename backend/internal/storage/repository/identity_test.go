package repository_test

import (
	"context"
	"database/sql"
	"io/fs"
	"os"
	"regexp"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/emanuele/hostkit/backend/internal/storage/postgres"
	"github.com/emanuele/hostkit/backend/internal/storage/repository"
	"github.com/emanuele/hostkit/backend/internal/storage/sqlite"
	"github.com/emanuele/hostkit/backend/internal/storage/sqlite/migrator"

	_ "github.com/lib/pq"
	_ "modernc.org/sqlite"
)

func TestTenantIdentityMigrationAndAllocation(t *testing.T) {
	check := func(t *testing.T, db *sql.DB, postgresDialect bool, store repository.Store, directory string, firstIdentity string) {
		t.Helper()
		db.SetMaxOpenConns(1)
		migrations := os.DirFS(directory)
		paths, err := fs.Glob(migrations, "*.sql")
		if err != nil {
			t.Fatal(err)
		}
		old := fstest.MapFS{}
		for _, name := range paths {
			if name >= firstIdentity {
				continue
			}
			data, err := fs.ReadFile(migrations, name)
			if err != nil {
				t.Fatal(err)
			}
			old[name] = &fstest.MapFile{Data: data}
		}
		if err := migrator.Apply(db, old, postgresDialect); err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(`INSERT INTO tenants (client_name, linux_user, base_path) VALUES
   ('foo','foo','/srv/clients/foo'), ('foo-bar','foo-bar','/srv/clients/foo-bar')`); err != nil {
			t.Fatal(err)
		}
		if err := migrator.Apply(db, migrations, postgresDialect); err != nil {
			t.Fatal(err)
		}
		ctx := context.Background()
		first, err := store.Tenants().ByClientName(ctx, "foo")
		if err != nil || first.SystemID != "t0000000000000001" || first.UnixUID != 20000 || first.LinuxUser != first.SystemID || first.BasePath != "/srv/clients/"+first.SystemID {
			t.Fatalf("bad backfill: %+v %v", first, err)
		}
		second, err := store.Tenants().ByClientName(ctx, "foo-bar")
		if err != nil || second.SystemID != "t0000000000000002" || second.UnixUID != 20001 {
			t.Fatalf("bad second backfill: %+v %v", second, err)
		}
		t.Setenv("TENANT_UID_MIN", "20000")
		t.Setenv("TENANT_UID_MAX", "20002")
		t.Setenv("CLIENTS_ROOT", "/srv/clients")
		third, err := store.Tenants().Create(ctx, repository.Tenant{ClientName: "foo_bar", LinuxUser: "foo", Status: "active"})
		if err != nil || !regexp.MustCompile(`^t[0-9a-f]{16}$`).MatchString(third.SystemID) || third.UnixUID != 20002 || third.LinuxUser != third.SystemID {
			t.Fatalf("bad allocation: %+v %v", third, err)
		}
		for _, other := range []repository.Tenant{second, third} {
			if strings.HasPrefix(first.SystemID+"_test", other.SystemID+"_") || strings.HasPrefix(other.SystemID+"_test", first.SystemID+"_") {
				t.Fatalf("tenant namespaces overlap: %s %s", first.SystemID, other.SystemID)
			}
		}
		if _, err := store.Tenants().Create(ctx, repository.Tenant{ClientName: "out-of-range", Status: "active"}); err == nil {
			t.Fatal("allocated outside reserved UID range")
		}
		if _, err := db.Exec(`UPDATE tenants SET system_id='t0000000000000003' WHERE id=1`); err == nil {
			t.Fatal("updated system identity")
		}
		if _, err := db.Exec(`UPDATE tenants SET unix_uid=55555 WHERE id=1`); err == nil {
			t.Fatal("updated Unix UID")
		}
		if err := store.Tenants().ConfirmServiceStatus(ctx, first.ID, 5, "suspended"); err != nil {
			t.Fatal(err)
		}
		if err := store.Tenants().ConfirmServiceStatus(ctx, first.ID, 4, "active"); err != nil {
			t.Fatal(err)
		}
		confirmed, err := store.Tenants().ByID(ctx, first.ID)
		if err != nil || confirmed.Status != "suspended" {
			t.Fatalf("older confirmation changed panel status: %+v %v", confirmed, err)
		}
	}
	t.Run("SQLite", func(t *testing.T) {
		db, err := sql.Open("sqlite", ":memory:")
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		check(t, db, false, sqlite.NewStore(db), "../../../migrations", "0013_tenant_identity.sql")
	})
	t.Run("PostgreSQL", func(t *testing.T) {
		dsn := os.Getenv("HOSTKIT_TEST_POSTGRES_DSN")
		if dsn == "" {
			t.Skip("requires an empty disposable PostgreSQL database")
		}
		db, err := sql.Open("postgres", dsn)
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		db.SetMaxOpenConns(1)
		if _, err := db.Exec("CREATE SCHEMA hostkit_identity_test; SET search_path TO hostkit_identity_test"); err != nil {
			t.Fatal(err)
		}
		defer db.Exec("DROP SCHEMA hostkit_identity_test CASCADE")
		check(t, db, true, postgres.NewStore(db), "../../../migrations-pg", "0003_tenant_identity.sql")
	})
}
