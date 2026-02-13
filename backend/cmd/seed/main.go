package main

import (
	"context"
	"database/sql"
	"flag"
	"log"
	"time"

	_ "modernc.org/sqlite"
)

func main() {
	dsn := flag.String("dsn", "./hostkit.db", "SQLite datasource name")
	username := flag.String("username", "admin", "admin username")
	passwordHash := flag.String("password-hash", "", "precomputed password hash")
	flag.Parse()

	if *passwordHash == "" {
		log.Fatal("--password-hash is required")
	}

	db, err := sql.Open("sqlite", *dsn)
	if err != nil {
		log.Fatalf("open sqlite: %v", err)
	}
	defer db.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	_, err = db.ExecContext(ctx, `
	INSERT INTO users (tenant_id, role, username, password_hash, status, created_at, updated_at)
	VALUES (NULL, 'admin', ?, ?, 'active', CURRENT_TIMESTAMP, CURRENT_TIMESTAMP)
	ON CONFLICT(username) DO UPDATE SET
		password_hash = excluded.password_hash,
		status = excluded.status,
		updated_at = CURRENT_TIMESTAMP;
	`, *username, *passwordHash)
	if err != nil {
		log.Fatalf("seed admin: %v", err)
	}

	log.Printf("seeded admin user %q", *username)
}
