package repository_test

import (
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/emanuele/hostkit/backend/internal/storage/postgres"
	"github.com/emanuele/hostkit/backend/internal/storage/repository"
	"github.com/emanuele/hostkit/backend/internal/storage/sqlite"
	"github.com/emanuele/hostkit/backend/internal/storage/sqlite/migrator"
	"github.com/lib/pq"
)

func TestCredentialTransactions(t *testing.T) {
	t.Run("SQLite", func(t *testing.T) {
		db := openDatabaseLimitStore(t, "sqlite", "file:"+filepath.Join(t.TempDir(), "auth.db")+"?_pragma=busy_timeout(10000)", os.DirFS("../../../migrations"))
		checkCredentialTransactions(t, db, sqlite.NewStore(db))
	})
	t.Run("PostgreSQL", func(t *testing.T) {
		dsn := os.Getenv("HOSTKIT_TEST_POSTGRES_DSN")
		if dsn == "" {
			t.Skip("requires a disposable PostgreSQL database")
		}
		if strings.HasPrefix(dsn, "postgres://") || strings.HasPrefix(dsn, "postgresql://") {
			var err error
			dsn, err = pq.ParseURL(dsn)
			if err != nil {
				t.Fatal(err)
			}
		}
		admin, err := sql.Open("postgres", dsn)
		if err != nil {
			t.Fatal(err)
		}
		defer admin.Close()
		if _, err := admin.Exec(`CREATE SCHEMA hostkit_credentials_test`); err != nil {
			t.Fatal(err)
		}
		defer admin.Exec(`DROP SCHEMA hostkit_credentials_test CASCADE`)
		db, err := sql.Open("postgres", dsn+" search_path=hostkit_credentials_test")
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		if err := migrator.Apply(db, os.DirFS("../../../migrations-pg"), true); err != nil {
			t.Fatal(err)
		}

		checkCredentialTransactions(t, db, postgres.NewStore(db))
	})
}

func checkCredentialTransactions(t *testing.T, db *sql.DB, store repository.Store) {
	t.Helper()
	ctx := t.Context()
	users := store.Users()
	makeUser := func(username string) repository.User {
		t.Helper()
		u, err := users.Create(ctx, repository.User{Username: username, Role: repository.RoleClient, PasswordHash: "old", Status: "active"})
		if err != nil {
			t.Fatal(err)
		}
		return u
	}
	owner, other := makeUser("owner"), makeUser("other")
	sessions := store.Sessions()
	makeSession := func(u repository.User, token string) {
		t.Helper()
		_, err := sessions.Create(ctx, repository.Session{UserID: u.ID, ExpectedPasswordHash: u.PasswordHash,
			TokenID: token, ExpiresAt: time.Now().Add(time.Hour), LastSeenAt: time.Now()})
		if err != nil {
			t.Fatal(err)
		}
	}
	makeSession(owner, "mfa.keep")
	makeSession(owner, "stolen")
	makeSession(other, "unrelated")
	if err := store.ChangePassword(ctx, owner.ID, "old", "changed", "mfa.keep", ""); err != nil {
		t.Fatal(err)
	}
	for _, token := range []string{"mfa.keep", "unrelated"} {
		if _, err := sessions.ByTokenID(ctx, token); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := sessions.ByTokenID(ctx, "stolen"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("prior session survived: %v", err)
	}
	if _, err := sessions.Create(ctx, repository.Session{UserID: owner.ID, ExpectedPasswordHash: "old", TokenID: "stale-login"}); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("stale login can issue a session: %v", err)
	}
	makeReset := func(token string, expiry time.Time) {
		t.Helper()
		if _, err := store.PasswordResetTokens().Create(ctx, repository.PasswordResetToken{UserID: owner.ID, Token: token, ExpiresAt: expiry}); err != nil {
			t.Fatal(err)
		}
	}
	makeReset("redeem-me", time.Now().Add(time.Hour))
	makeReset("expired", time.Now().Add(-time.Minute))
	for _, attempt := range []struct {
		userID     int64
		old, token string
	}{{other.ID, "old", "redeem-me"}, {owner.ID, "changed", "expired"}} {
		if err := store.ChangePassword(ctx, attempt.userID, attempt.old, "wrong", "", attempt.token); !errors.Is(err, sql.ErrNoRows) {
			t.Fatalf("invalid reset = %v", err)
		}
	}
	for _, item := range []struct {
		query, raw string
	}{
		{`SELECT token_id FROM sessions WHERE user_id=$1`, "mfa.keep"},
		{`SELECT token FROM password_reset_tokens WHERE user_id=$1 AND expires_at>$2`, "redeem-me"},
	} {
		args := []any{owner.ID}
		if item.raw == "redeem-me" {
			args = append(args, time.Now().UTC())
		}
		var got string
		if err := db.QueryRowContext(ctx, item.query, args...).Scan(&got); err != nil || got != repository.TokenDigest(item.raw) {
			t.Fatalf("token digest mismatch: %v", err)
		}
	}
	if _, err := sessions.ByTokenID(ctx, repository.TokenDigest("mfa.keep")); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("stored session digest accepted as a credential: %v", err)
	}
	if _, err := store.PasswordResetTokens().ByToken(ctx, repository.TokenDigest("redeem-me")); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("stored reset digest accepted as a credential: %v", err)
	}

	start := make(chan struct{})
	results := make(chan error, 2)
	var racers sync.WaitGroup
	for _, newHash := range []string{"first-reset", "second-reset"} {
		racers.Add(1)
		go func() {
			defer racers.Done()
			<-start
			results <- store.ChangePassword(ctx, owner.ID, "changed", newHash, "", "redeem-me")
		}()
	}
	close(start)
	racers.Wait()
	close(results)
	var succeeded int
	for err := range results {
		switch {
		case err == nil:
			succeeded++
		case !errors.Is(err, sql.ErrNoRows):
			t.Fatal(err)
		}
	}
	if succeeded != 1 {
		t.Fatalf("%d reset transactions succeeded", succeeded)
	}
	token, err := store.PasswordResetTokens().ByToken(ctx, "redeem-me")
	if err != nil || !token.Used {
		t.Fatalf("reset token consumption = %t, %v", token.Used, err)
	}
	if _, err := sessions.ByTokenID(ctx, "mfa.keep"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("reset left a prior session usable: %v", err)
	}
	if _, err := sessions.ByTokenID(ctx, "unrelated"); err != nil {
		t.Fatalf("reset revoked a different user's session: %v", err)
	}
}
