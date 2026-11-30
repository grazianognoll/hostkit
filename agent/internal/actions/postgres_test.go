package actions

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

type fakePostgres struct {
	statements []string
}

func (f *fakePostgres) connect(_ context.Context, db string) (postgresSession, error) {
	f.statements = append(f.statements, "CONNECT "+db)
	return f, nil
}
func (f *fakePostgres) close(context.Context) {}
func (f *fakePostgres) boolean(_ context.Context, query string, _ ...any) (bool, error) {
	f.statements = append(f.statements, query)
	return false, nil
}
func (f *fakePostgres) number(context.Context, string, ...any) (int64, error) {
	return 389, nil
}
func (f *fakePostgres) tenantRoles(context.Context, string) (map[string]bool, error) {
	return nil, nil
}
func (f *fakePostgres) exec(_ context.Context, statement string, _ ...any) error {
	f.statements = append(f.statements, statement)
	return nil
}

func TestPostgresScopedSQL(t *testing.T) {
	tenant := "t0000000000000001"
	e := NewExecutor(NewRegistry(), t.TempDir(), nil)
	host := &fakePostgres{}
	e.postgres = host
	for _, payload := range []string{
		`{"db_name":"t0000000000000002_db"}`,
		`{"db_name":"t0000000000000001_db\"; DROP DATABASE x;--"}`,
		`{"db_name":"t0000000000000001_` + strings.Repeat("a", 46) + `"}`,
	} {
		if _, err := e.Execute("postgres_create_database", tenant, json.RawMessage(payload)); err == nil {
			t.Fatalf("accepted unexpected identifier %s", payload)
		}
	}
	if len(host.statements) != 0 {
		t.Fatal("invalid identifiers reached the host")
	}
	password := "quote'; \\-- /* password */"
	raw, _ := json.Marshal(map[string]string{"username": tenant + "_user", "password": password})
	if _, err := e.Execute("postgres_create_user", tenant, raw); err != nil {
		t.Fatal(err)
	}
	sql := strings.Join(host.statements, "\n")
	if strings.Contains(sql, password) || !strings.Contains(sql, "PASSWORD 'SCRAM-SHA-256$4096:") ||
		!strings.Contains(sql, `ALTER ROLE "t0000000000000001_user" LOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION CONNECTION LIMIT 20`) {
		t.Fatal("unexpected password or role configuration")
	}
	if _, err := postgresVerifier("bad\x00password"); err == nil {
		t.Fatal("accepted NUL password")
	}
}

func TestPostgres16Smoke(t *testing.T) {
	if os.Getenv("HOSTKIT_TEST_CUSTOMER_PG") != "1" {
		t.Skip("set HOSTKIT_TEST_CUSTOMER_PG=1 with a disposable PostgreSQL 16 server")
	}
	const tenant = "t0000000098765432"
	const database = tenant + "_smoke"
	const username = tenant + "_app"
	const password = "smoke-'\\-password"
	e := NewExecutor(NewRegistry(), t.TempDir(), nil)
	run := func(action string, input map[string]string) string {
		t.Helper()
		raw, err := json.Marshal(input)
		if err != nil {
			t.Fatal(err)
		}
		out, err := e.Execute("postgres_"+action, tenant, raw)
		if err != nil {
			t.Fatalf("%s: %v", action, err)
		}
		return out
	}
	user := map[string]string{"username": username, "password": password}
	db := map[string]string{"db_name": database}
	grant := map[string]string{"db_name": database, "username": username, "privilege": "ALL"}
	run("create_user", user)
	t.Cleanup(func() { run("drop_user", user) })
	run("create_database", db)
	t.Cleanup(func() { run("drop_database", db) })
	app := func() (*pgx.Conn, error) {
		config, err := pgx.ParseConfig("sslmode=disable")
		if err != nil {
			return nil, err
		}
		admin, err := pgxHost{}.connect(t.Context(), postgresMaintenanceDB)
		if err != nil {
			return nil, err
		}
		adminConn := admin.(pgxSession).conn
		config.Host, config.Port = adminConn.Config().Host, adminConn.Config().Port
		admin.close(t.Context())
		config.User, config.Database, config.Password = username, database, password
		return pgx.ConnectConfig(t.Context(), config)
	}
	if conn, err := app(); err == nil {
		conn.Close(t.Context())
		t.Fatal("PUBLIC could connect to the customer database")
	}
	run("grant", grant)
	conn, err := app()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(t.Context(), "CREATE TABLE public.smoke (value text); INSERT INTO public.smoke VALUES ('example')"); err != nil {
		t.Fatal(err)
	}
	run("database_usage", db)
	run("revoke", grant)
	_ = conn.Close(t.Context())
	if conn, err := app(); err == nil {
		conn.Close(t.Context())
		t.Fatal("revoked role could connect")
	}
}
