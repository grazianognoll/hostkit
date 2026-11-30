package backend

import (
	"database/sql"
	"io/fs"
	"os"
	"testing"
	"time"

	"github.com/emanuele/hostkit/backend/internal/storage/repository"
	"github.com/emanuele/hostkit/backend/internal/storage/sqlite/migrator"
	_ "github.com/lib/pq"
	_ "modernc.org/sqlite"
)

func TestSchemaCheckRequiresAllEmbeddedMigrations(t *testing.T) {
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	if CheckSchema(t.Context(), db, "sqlite") == nil {
		t.Fatal("empty database ready")
	}
	sub, err := fs.Sub(migrations, "migrations")
	if err != nil {
		t.Fatal(err)
	}
	if err := migrator.Apply(db, sub, false); err != nil {
		t.Fatal(err)
	}
	if err := CheckSchema(t.Context(), db, "sqlite"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("DELETE FROM schema_migrations WHERE name='0001_init.sql'"); err != nil {
		t.Fatal(err)
	}
	if CheckSchema(t.Context(), db, "sqlite") == nil {
		t.Fatal("migration gap accepted")
	}
}

// Use a disposable, empty PostgreSQL database when the test DSN is supplied.
func TestOperationsStorage(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) {
			dsn, dir := ":memory:", "migrations"
			if driver == "postgres" {
				dsn, dir = os.Getenv("HOSTKIT_TEST_MONITOR_POSTGRES_DSN"), "migrations-pg"
				if dsn == "" {
					t.Skip("no disposable PostgreSQL test database configured")
				}
			}
			db, err := sql.Open(driver, dsn)
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			db.SetMaxOpenConns(1)
			sub, err := fs.Sub(migrations, dir)
			if err != nil {
				t.Fatal(err)
			}
			if err := migrator.Apply(db, sub, driver == "postgres"); err != nil {
				t.Fatal(err)
			}
			ctx := t.Context()
			if err := CheckSchema(ctx, db, driver); err != nil {
				t.Fatal(err)
			}
			var actor, tenant int64
			if err := db.QueryRowContext(ctx, `INSERT INTO users(role,username,password_hash) VALUES ('admin','monitor-test','unused') RETURNING id`).Scan(&actor); err != nil {
				t.Fatal(err)
			}
			if err := db.QueryRowContext(ctx, `INSERT INTO tenants (client_name,linux_user,base_path,system_id,unix_uid) VALUES ('monitor','t0000000000000001','/srv/monitor','t0000000000000001',20000) RETURNING id`).Scan(&tenant); err != nil {
				t.Fatal(err)
			}
			now := time.Now().UTC()
			jobs := repository.SQLJobs{DB: db, Postgres: driver == "postgres"}
			for _, job := range []repository.Job{
				{Type: "agent_action", Status: repository.JobPending, Payload: `{"action":"collect_resource_usage"}`},
				{Type: "backup_run", Status: repository.JobDead, Payload: `{}`, FinishedAt: &now},
			} {
				job.ActorID, job.TenantID = actor, &tenant
				if _, err := jobs.Create(ctx, job); err != nil {
					t.Fatal(err)
				}
			}
			drift := repository.SQLDrift{DB: db}
			if _, err := drift.Create(ctx, repository.Drift{TenantID: tenant, Kind: "unix", Resource: "account", Expected: "present", Actual: "missing"}); err != nil {
				t.Fatal(err)
			}
			ops := repository.SQLOperations{DB: db, Postgres: driver == "postgres"}
			queue, err := ops.JobCounts(ctx)
			if err != nil || len(queue) != 2 {
				t.Fatalf("queue %+v: %v", queue, err)
			}
			if queue[0].Oldest.IsZero() || queue[1].Oldest.IsZero() {
				t.Fatal("missing job creation timestamp")
			}
			terminal, err := ops.TerminalCounts(ctx, now.Add(-time.Hour))
			if err != nil || len(terminal) != 1 || terminal[0].Action != "backup_run" || terminal[0].Status != repository.JobDead {
				t.Fatalf("terminal %+v: %v", terminal, err)
			}
			if count, err := ops.BackupFailures(ctx, tenant, now.Add(-time.Hour)); err != nil || count != 1 {
				t.Fatalf("backup failures %d: %v", count, err)
			}
			if count, err := ops.BackupFailures(ctx, tenant+1, now.Add(-time.Hour)); err != nil || count != 0 {
				t.Fatalf("foreign backup failures %d: %v", count, err)
			}
			if counts, err := ops.DriftCounts(ctx); err != nil || len(counts) != 1 || counts[0].Kind != "unix" || counts[0].Oldest.IsZero() {
				t.Fatalf("drift %+v: %v", counts, err)
			}
		})
	}
}
