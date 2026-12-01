package main

import (
	"context"
	"database/sql"
	"testing"

	"github.com/emanuele/hostkit/backend/internal/auth"
)

func TestSeedAdminFromEnvironment(t *testing.T) {
	const password = "s3cret with ' quotes"
	t.Setenv("HOSTKIT_TEST_ADMIN_PASSWORD", password)
	hash, err := resolvePasswordHash("", "HOSTKIT_TEST_ADMIN_PASSWORD")
	if ok, needsRehash := auth.VerifyPassword(hash, password); err != nil || !ok || needsRehash {
		t.Fatal("password hash does not verify", err)
	}
	for _, tc := range [][2]string{{"", ""}, {"", "HOSTKIT_TEST_UNSET"}, {"hash", "HOSTKIT_TEST_ADMIN_PASSWORD"}} {
		if _, err := resolvePasswordHash(tc[0], tc[1]); err == nil {
			t.Fatalf("invalid password options accepted: %v", tc)
		}
	}
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`CREATE TABLE users (tenant_id INTEGER, role TEXT, username TEXT UNIQUE, password_hash TEXT,
  status TEXT, created_at DATETIME, updated_at DATETIME);
  INSERT INTO users (tenant_id, role, username, password_hash) VALUES (1, 'client', 'client', 'original');`); err != nil {
		t.Fatal(err)
	}
	if err := seedAdmin(context.Background(), db, "sqlite", "client", hash); err == nil {
		t.Fatal("overwrote client")
	}
	if err := seedAdmin(context.Background(), db, "sqlite", "admin", hash); err != nil {
		t.Fatal(err)
	}
	if err := seedAdmin(context.Background(), db, "sqlite", "admin", hash); err != nil {
		t.Fatal(err)
	}
	if err := seedAdminWithOptions(t.Context(), db, "sqlite", "client", hash, true); err == nil {
		t.Fatal("idempotent seed accepted a non-admin username")
	}
	if err := seedAdminWithOptions(t.Context(), db, "sqlite", "admin", "different", true); err != nil {
		t.Fatal(err)
	}
	var stored string
	if err := db.QueryRow(`SELECT password_hash FROM users WHERE username='admin' AND tenant_id IS NULL`).Scan(&stored); err != nil || stored != hash {
		t.Fatalf("unexpected stored hash or error: %v", err)
	}
}
