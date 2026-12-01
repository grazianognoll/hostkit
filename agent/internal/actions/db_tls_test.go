package actions

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"encoding/pem"
	"math/big"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

func TestDatabaseTLSFailsClosed(t *testing.T) {
	t.Setenv("HOSTKIT_DB_ALLOW_UNVERIFIED_TLS", "")
	t.Setenv("HOSTKIT_CUSTOMER_PG_CA", "")
	t.Setenv("HOSTKIT_MYSQL_ADMIN_CA", "")
	t.Setenv("HOSTKIT_CUSTOMER_PG_PASSWORD", "test-password")
	if _, err := postgresAdminConfig("postgres"); err == nil {
		t.Fatal("accepted PostgreSQL without CA")
	}
	if _, err := pgBackupEnv("test-password"); err == nil {
		t.Fatal("accepted PostgreSQL backup without CA")
	}
	if _, err := mysqlTLSArgs(); err == nil {
		t.Fatal("accepted MySQL without CA")
	}
	t.Setenv("HOSTKIT_DB_ALLOW_UNVERIFIED_TLS", "1")
	pg, err := postgresAdminConfig("postgres")
	if err != nil || pg.TLSConfig != nil {
		t.Fatalf("development PostgreSQL policy: %v", err)
	}
	args, err := mysqlTLSArgs()
	if err != nil || !slices.Contains(args, "--ssl-mode=REQUIRED") {
		t.Fatalf("development MySQL policy: %v, %v", args, err)
	}
	t.Setenv("HOSTKIT_CUSTOMER_PG_CA", "/nonexistent/ca.crt")
	t.Setenv("HOSTKIT_MYSQL_ADMIN_CA", "/nonexistent/ca.crt")
	if _, err := postgresAdminConfig("postgres"); err == nil {
		t.Fatal("invalid CA silently downgraded")
	}
	args, err = mysqlTLSArgs()
	if err != nil || !slices.Contains(args, "--ssl-mode=VERIFY_IDENTITY") {
		t.Fatalf("verified MySQL policy: %v, %v", args, err)
	}
	env, err := pgBackupEnv("test-password")
	if err != nil || !slices.Contains(env, "PGSSLMODE=verify-full") || slices.Contains(env, "PGSSLMODE=disable") {
		t.Fatalf("verified PostgreSQL backup policy: %v", err)
	}
}

func TestPostgresAdminUsesConfiguredCAAndIdentity(t *testing.T) {
	public, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	root := &x509.Certificate{
		SerialNumber: big.NewInt(1), NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		KeyUsage: x509.KeyUsageCertSign, BasicConstraintsValid: true, IsCA: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, root, root, public, private)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "database ca.pem")
	if err := os.WriteFile(path, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOSTKIT_CUSTOMER_PG_CA", path)
	t.Setenv("HOSTKIT_CUSTOMER_PG_HOST", "172.30.0.3")
	t.Setenv("HOSTKIT_CUSTOMER_PG_PORT", "5432")
	t.Setenv("HOSTKIT_CUSTOMER_PG_PASSWORD", "secret")
	t.Setenv("HOSTKIT_DB_ALLOW_UNVERIFIED_TLS", "1")
	config, err := postgresAdminConfig("postgres")
	if err != nil {
		t.Fatal(err)
	}
	if config.TLSConfig == nil || config.TLSConfig.InsecureSkipVerify || config.TLSConfig.ServerName != "172.30.0.3" || config.TLSConfig.RootCAs == nil || len(config.Fallbacks) != 0 {
		t.Fatal("configured PostgreSQL CA did not enforce TLS identity verification")
	}
}
