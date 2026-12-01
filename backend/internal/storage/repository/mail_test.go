package repository_test

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"testing"

	"github.com/emanuele/hostkit/backend/internal/storage/postgres"
	"github.com/emanuele/hostkit/backend/internal/storage/repository"
	"github.com/emanuele/hostkit/backend/internal/storage/sqlite"
	"github.com/emanuele/hostkit/backend/internal/storage/sqlite/migrator"
)

func TestMailIntegrationStorage(t *testing.T) {
	for _, engine := range []string{"sqlite", "postgres"} {
		t.Run(engine, func(t *testing.T) {
			pg := engine == "postgres"
			dsn := "file::memory:?_pragma=foreign_keys(1)"
			path := "../../../migrations"
			if pg {
				dsn = os.Getenv("HOSTKIT_TEST_POSTGRES_DSN")
				if dsn == "" {
					t.Skip("requires a disposable PostgreSQL database")
				}
				path += "-pg"
			}
			db, err := sql.Open(engine, dsn)
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			db.SetMaxOpenConns(1)
			var store repository.Store = sqlite.NewStore(db)
			if pg {
				if _, err := db.Exec(`CREATE SCHEMA hostkit_mail_test; SET search_path TO hostkit_mail_test`); err != nil {
					t.Fatal(err)
				}
				defer db.Exec(`DROP SCHEMA hostkit_mail_test CASCADE`)
				store = postgres.NewStore(db)
			}
			if err := migrator.Apply(db, os.DirFS(path), pg); err != nil {
				t.Fatal(err)
			}
			checkMailStorage(t, store)
		})
	}
}

func checkMailStorage(t *testing.T, store repository.Store) {
	t.Helper()
	ctx := context.Background()
	owner, err := store.Tenants().Create(ctx, repository.Tenant{ClientName: "owner", Status: "active"})
	if err != nil {
		t.Fatal(err)
	}
	other, err := store.Tenants().Create(ctx, repository.Tenant{ClientName: "other", Status: "active"})
	if err != nil {
		t.Fatal(err)
	}
	domains := store.MailcowDomains()
	domain, err := domains.Create(ctx, repository.MailcowDomain{
		TenantID: owner.ID, DomainName: "example.test", MaxMailboxes: 3, MaxAliases: 10, QuotaMB: 500, OwnershipOverride: true,
	})
	if err != nil || domain.DNSProvider != "manual" || !domain.OwnershipOverride || domain.MailcowActive {
		t.Fatalf("mail domain: %+v %v", domain, err)
	}
	if err := domains.SetDNSSettings(ctx, domain.ID, other.ID, "cloudflare", "foreign"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("foreign DNS settings write: %v", err)
	}
	if err := domains.SetDNSSettings(ctx, domain.ID, owner.ID, "cloudflare", "encrypted-value"); err != nil {
		t.Fatal(err)
	}
	loaded, err := domains.ByID(ctx, domain.ID)
	if err != nil || loaded.DNSProvider != "cloudflare" || loaded.DNSToken != "encrypted-value" {
		t.Fatalf("stored DNS settings: %+v %v", loaded, err)
	}
	err = store.WithDatabaseTransaction(ctx, owner.ID, func(ctx context.Context) error {
		return domains.SaveManagedAliases(ctx, owner.ID, domain.ID, map[string]int{"forward@example.test": 27})
	})
	if err != nil {
		t.Fatal(err)
	}
	err = store.WithDatabaseTransaction(ctx, other.ID, func(ctx context.Context) error {
		return domains.SaveManagedAliases(ctx, other.ID, domain.ID, nil)
	})
	if !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("foreign alias mutation: %v", err)
	}
	aliases, err := domains.ManagedAliases(ctx, domain.ID)
	if err != nil || len(aliases) != 1 || aliases["forward@example.test"] != 27 {
		t.Fatalf("stored aliases: %v %v", aliases, err)
	}
	if err := domains.DeleteByID(ctx, domain.ID); err != nil {
		t.Fatal(err)
	}
	aliases, err = domains.ManagedAliases(ctx, domain.ID)
	if err != nil || len(aliases) != 0 {
		t.Fatalf("orphaned aliases: %v %v", aliases, err)
	}
}
