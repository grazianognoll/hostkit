package main

import (
	"context"
	"database/sql"
	"flag"
	"fmt"
	"log"
	"os"
	"time"

	"github.com/emanuele/hostkit/backend/internal/auth"
	"github.com/emanuele/hostkit/backend/internal/storage"
	_ "github.com/lib/pq"
	_ "modernc.org/sqlite"
)

func main() {
	dsn := flag.String("dsn", storage.DSN(), "database datasource name")
	username := flag.String("username", "admin", "admin username")
	passwordHash := flag.String("password-hash", "", "precomputed password hash")
	passwordEnv := flag.String("password-env", "", "name of environment variable containing the admin password")
	ifMissing := flag.Bool("if-missing", false, "leave an existing administrator unchanged")
	flag.Parse()

	hash, err := resolvePasswordHash(*passwordHash, *passwordEnv)
	if err != nil {
		log.Fatal(err)
	}

	driver := storage.Driver(*dsn)
	db, err := sql.Open(driver, *dsn)
	if err != nil {
		log.Fatalf("open %s: %v", driver, err)
	}
	defer db.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	if err := seedAdminWithOptions(ctx, db, driver, *username, hash, *ifMissing); err != nil {
		log.Fatalf("seed admin: %v", err)
	}
	log.Printf("seeded admin user %q", *username)
}

func resolvePasswordHash(hash, envName string) (string, error) {
	if (hash == "") == (envName == "") {
		return "", fmt.Errorf("provide exactly one of --password-env and --password-hash")
	}
	if envName == "" {
		return hash, nil
	}
	password := os.Getenv(envName)
	if password == "" {
		return "", fmt.Errorf("%s must be set and nonempty", envName)
	}
	return auth.HashPassword(password)
}

func seedAdmin(ctx context.Context, db *sql.DB, driver, username, hash string) error {
	return seedAdminWithOptions(ctx, db, driver, username, hash, false)
}

func seedAdminWithOptions(ctx context.Context, db *sql.DB, driver, username, hash string, ifMissing bool) error {
	values := "?, ?"
	if driver == "postgres" {
		values = "$1, $2"
	}
	conflict := `DO UPDATE SET
  password_hash = excluded.password_hash,
  status = excluded.status,
  updated_at = CURRENT_TIMESTAMP
 WHERE users.role = 'admin' AND users.tenant_id IS NULL`
	if ifMissing {
		conflict = "DO NOTHING"
	}
	result, err := db.ExecContext(ctx, `
 INSERT INTO users (tenant_id, role, username, password_hash, status, created_at, updated_at)
 VALUES (NULL, 'admin', `+values+`, 'active', CURRENT_TIMESTAMP, CURRENT_TIMESTAMP)
 ON CONFLICT(username) `+conflict+`;`, username, hash)
	if err != nil {
		return err
	}
	updated, err := result.RowsAffected()
	if err == nil && updated == 0 && ifMissing {
		query := "SELECT role = 'admin' AND tenant_id IS NULL FROM users WHERE username = ?"
		if driver == "postgres" {
			query = "SELECT role = 'admin' AND tenant_id IS NULL FROM users WHERE username = $1"
		}
		var admin bool
		if err := db.QueryRowContext(ctx, query, username).Scan(&admin); err != nil {
			return err
		}
		if admin {
			return nil
		}
	}
	if err == nil && updated != 1 {
		return fmt.Errorf("username belongs to a non-admin account")
	}
	return err
}
