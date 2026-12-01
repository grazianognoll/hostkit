package repository_test

import (
	"context"
	"database/sql"
	"errors"
	"io/fs"
	"os"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/emanuele/hostkit/backend/internal/storage/postgres"
	"github.com/emanuele/hostkit/backend/internal/storage/repository"
	"github.com/emanuele/hostkit/backend/internal/storage/sqlite"
	"github.com/emanuele/hostkit/backend/internal/storage/sqlite/migrator"
)

func TestWebsiteClaimMigrationAndReservation(t *testing.T) {
	t.Run("SQLite", func(t *testing.T) {
		db, err := sql.Open("sqlite", "file::memory:?_pragma=foreign_keys(1)")
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		db.SetMaxOpenConns(1)
		checkWebsiteClaims(t, db, sqlite.NewStore(db), false, os.DirFS("../../../migrations"), "0017_website_claims.sql")
	})
	t.Run("PostgreSQL", func(t *testing.T) {
		dsn := os.Getenv("HOSTKIT_TEST_POSTGRES_DSN")
		if dsn == "" {
			t.Skip("requires a disposable PostgreSQL database")
		}
		db, err := sql.Open("postgres", dsn)
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		db.SetMaxOpenConns(1)
		if _, err := db.Exec(`CREATE SCHEMA hostkit_website_test; SET search_path TO hostkit_website_test`); err != nil {
			t.Fatal(err)
		}
		defer db.Exec(`DROP SCHEMA hostkit_website_test CASCADE`)
		checkWebsiteClaims(t, db, postgres.NewStore(db), true, os.DirFS("../../../migrations-pg"), "0007_website_claims.sql")
	})
}

func checkWebsiteClaims(t *testing.T, db *sql.DB, store repository.Store, pg bool, migrations fs.FS, upgrade string) {
	t.Helper()
	old := fstest.MapFS{}
	paths, err := fs.Glob(migrations, "*.sql")
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range paths {
		if name >= upgrade {
			continue
		}
		raw, err := fs.ReadFile(migrations, name)
		if err != nil {
			t.Fatal(err)
		}
		old[name] = &fstest.MapFile{Data: raw}
	}
	if err := migrator.Apply(db, old, pg); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	owner, err := store.Tenants().Create(ctx, repository.Tenant{ClientName: "website-owner", Status: "active"})
	if err != nil {
		t.Fatal(err)
	}
	other, err := store.Tenants().Create(ctx, repository.Tenant{ClientName: "website-other", Status: "active"})
	if err != nil {
		t.Fatal(err)
	}
	insertID := func(stmt string, args ...any) int64 {
		t.Helper()
		if pg {
			for _, param := range []string{"$1", "$2"} {
				stmt = strings.Replace(stmt, "?", param, 1)
			}
		}
		var id int64
		if err := db.QueryRow(stmt, args...).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	legacySite := insertID(`INSERT INTO sites (tenant_id,name,path) VALUES (?,'legacy','/public/www') RETURNING id`, owner.ID)
	legacyDomain := insertID(`INSERT INTO domains (site_id,hostname,verified) VALUES (?,'Example.COM',TRUE) RETURNING id`, legacySite)
	forward := insertID(`INSERT INTO email_forward_rules (tenant_id,domain_id,source,destination) VALUES (?,?,'a@example.com','b@example.net') RETURNING id`, owner.ID, legacyDomain)
	if err := migrator.Apply(db, migrations, pg); err != nil {
		t.Fatal(err)
	}
	got, err := store.Domains().ByID(ctx, legacyDomain)
	if err != nil || got.Hostname != "example.com" || !got.Verified || got.VerificationStatus != "verified" || got.RoutingRevision != 1 {
		t.Fatalf("legacy binding was not preserved for refresh: %+v %v", got, err)
	}
	link, err := store.EmailForwardRules().ByID(ctx, forward)
	if err != nil || link.DomainID == nil || *link.DomainID != legacyDomain {
		t.Fatalf("legacy email link lost: %+v %v", link, err)
	}
	site, err := store.Sites().Create(ctx, repository.Site{TenantID: other.ID, Name: "new"})
	if err != nil {
		t.Fatal(err)
	}
	claim, err := store.Domains().Create(ctx, repository.Domain{SiteID: site.ID, Hostname: "EXAMPLE.com", Active: true})
	if err != nil {
		t.Fatalf("pending claim must coexist: %v", err)
	}
	if err := store.Domains().SetVerified(ctx, claim.ID, true); !errors.Is(err, repository.ErrDomainClaimConflict) {
		t.Fatalf("duplicate verified claim: %v", err)
	}
	if err := store.Domains().SetVerified(ctx, legacyDomain, false); err != nil {
		t.Fatal(err)
	}
	if err := store.Domains().ConfirmRouting(ctx, legacyDomain, got.RoutingRevision); err != nil {
		t.Fatal(err)
	}
	if err := store.Domains().SetVerified(ctx, claim.ID, true); !errors.Is(err, repository.ErrDomainClaimConflict) {
		t.Fatalf("stale acknowledgment released hostname: %v", err)
	}
	const stamp = 100
	if err := store.Domains().ClaimCheck(ctx, legacyDomain, stamp, stamp, stamp+100, "random"); err != nil {
		t.Fatal(err)
	}
	if err := store.Domains().ConfirmRouting(ctx, legacyDomain, got.RoutingRevision+1); err != nil {
		t.Fatal(err)
	}
	if err := store.Domains().FinishCheck(ctx, legacyDomain, stamp, "revoking", "revoking", "pointing", false); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("in-flight DNS check changed a confirmed revocation: %v", err)
	}
	if err := store.Domains().SetVerified(ctx, claim.ID, true); err != nil {
		t.Fatalf("could not acquire released hostname: %v", err)
	}

	if err := store.Sites().DeleteConfirmed(ctx, other.ID, legacySite); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Sites().ByID(ctx, legacySite); err != nil {
		t.Fatalf("foreign lifecycle changed site: %v", err)
	}
	if err := store.Sites().DeleteConfirmed(ctx, owner.ID, legacySite); err != nil {
		t.Fatal(err)
	}
	link, err = store.EmailForwardRules().ByID(ctx, forward)
	if err != nil || link.DomainID != nil {
		t.Fatalf("deleted site left email link: %+v %v", link, err)
	}
	if _, err := store.Domains().ByID(ctx, legacyDomain); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("site deletion did not release domain: %v", err)
	}
	actor := insertID(`INSERT INTO users (tenant_id,role,username,password_hash) VALUES (?,'client','website-test','hash') RETURNING id`, owner.ID)
	queue := func(tenant int64) repository.Job {
		t.Helper()
		job, err := store.Jobs().Create(ctx, repository.Job{TenantID: &tenant, ActorID: actor, Type: "agent_action", Payload: "{}", Status: repository.JobPending})
		if err != nil {
			t.Fatal(err)
		}
		return job
	}
	first, second, independent := queue(owner.ID), queue(owner.ID), queue(other.ID)
	claimJob := func(want int64) repository.Job {
		t.Helper()
		job, err := store.Jobs().ClaimNextPending(ctx)
		if err != nil || job.ID != want {
			t.Fatalf("claimed job %d (%v), want %d", job.ID, err, want)
		}
		return job
	}
	claimJob(first.ID)
	claimJob(independent.ID)
	if _, err := store.Jobs().ClaimNextPending(ctx); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("a second job ran concurrently for same tenant: %v", err)
	}
	lease := `UPDATE jobs SET lease_until=datetime('now','-11 minutes') WHERE id=?`
	if pg {
		lease = `UPDATE jobs SET lease_until=NOW()-INTERVAL '11 minutes' WHERE id=$1`
	}
	if _, err := db.Exec(lease, first.ID); err != nil {
		t.Fatal(err)
	}
	recovered := claimJob(first.ID)
	if err := store.Jobs().Finish(repository.WithJobOwner(ctx, recovered), first.ID, repository.JobSucceeded, "{}", nil); err != nil {
		t.Fatal(err)
	}
	claimJob(second.ID)
}
