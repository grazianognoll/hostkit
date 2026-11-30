package actions

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

type fakePostgres struct {
	statements []string
	roles      map[string]bool
	blocked    bool
}

func (f *fakePostgres) connect(_ context.Context, db string) (postgresSession, error) {
	f.statements = append(f.statements, "CONNECT "+db)
	return f, nil
}
func (f *fakePostgres) close(context.Context) {}
func (f *fakePostgres) boolean(_ context.Context, query string, _ ...any) (bool, error) {
	f.statements = append(f.statements, query)
	if strings.Contains(query, "pg_terminate_backend") {
		return true, nil
	}
	return f.blocked && strings.Contains(query, "pg_db_role_setting"), nil
}
func (f *fakePostgres) number(context.Context, string, ...any) (int64, error) {
	return 389, nil
}
func (f *fakePostgres) tenantRoles(context.Context, string) (map[string]bool, error) {
	return f.roles, nil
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
	const secondUser = tenant + "_second"
	const password = "smoke-'\\-password"
	e := NewExecutor(NewRegistry(), t.TempDir(), nil)
	run := func(action string, input map[string]any) string {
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
	user := map[string]any{"username": username, "password": password}
	db := map[string]any{"db_name": database}
	grant := map[string]any{"db_name": database, "username": username, "privilege": "ALL"}
	run("create_user", user)
	t.Cleanup(func() { run("drop_user", user) })
	t.Cleanup(func() { run("drop_user", map[string]any{"username": secondUser}) })
	run("create_database", db)
	t.Cleanup(func() { run("drop_database", db) })
	app := func(role string) (*pgx.Conn, error) {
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
		config.User, config.Database, config.Password = role, database, password
		return pgx.ConnectConfig(t.Context(), config)
	}
	if conn, err := app(username); err == nil {
		conn.Close(t.Context())
		t.Fatal("PUBLIC could connect to the customer database")
	}
	run("grant", grant)
	conn, err := app(username)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(t.Context(), "CREATE TABLE public.smoke (value text); INSERT INTO public.smoke VALUES ('example')"); err != nil {
		t.Fatal(err)
	}
	run("database_usage", db)
	run("create_user", map[string]any{"username": secondUser, "password": password})

	block := map[string]any{"db_name": database, "over_quota": true}
	run("apply_quota", block)
	run("apply_quota", block)
	if _, err := conn.Exec(t.Context(), "INSERT INTO public.smoke VALUES ('blocked')"); err == nil {
		t.Fatal("existing connection could write after quota block")
	}
	assertDenied := func(role string) {
		t.Helper()
		c, err := app(role)
		if err == nil {
			c.Close(t.Context())
			t.Fatal("role could connect:", role)
		}
		var pgErr *pgconn.PgError
		if !errors.As(err, &pgErr) || pgErr.Code != "42501" {
			t.Fatalf("expected CONNECT privilege denial for %s, got %v", role, err)
		}
	}
	assertDenied(username)
	secondGrant := map[string]any{"db_name": database, "username": secondUser, "privilege": "ALL"}
	run("grant", secondGrant) // The live block also protects against a stale panel hint.
	assertDenied(secondUser)
	admin, err := pgxHost{}.connect(t.Context(), database)
	if err != nil {
		t.Fatal(err)
	}
	defer admin.close(t.Context())
	readOnly, err := admin.boolean(t.Context(), "SELECT current_setting('default_transaction_read_only')='on'")
	if err != nil || !readOnly {
		t.Fatalf("blocked database default read-only = %v, %v", readOnly, err)
	}
	if err := admin.exec(t.Context(), "INSERT INTO public.smoke VALUES ('read-only')"); err == nil {
		t.Fatal("new admin connection did not inherit the read-only default")
	} else {
		var pgErr *pgconn.PgError
		if !errors.As(err, &pgErr) || pgErr.Code != "25006" {
			t.Fatalf("expected a read-only transaction error, got %v", err)
		}
	}
	run("apply_quota", block)
	if err := admin.exec(t.Context(), "SELECT 1"); err != nil {
		t.Fatalf("quota block terminated the administrator session: %v", err)
	}
	run("revoke", grant)
	run("apply_quota", map[string]any{"db_name": database, "over_quota": false, "restore": true, "roles": []string{secondUser}})
	assertDenied(username)
	restored, err := app(secondUser)
	if err != nil {
		t.Fatal(err)
	}
	defer restored.Close(t.Context())
	if _, err := restored.Exec(t.Context(), "INSERT INTO public.smoke VALUES ('restored')"); err != nil {
		t.Fatal(err)
	}
	run("revoke", secondGrant)
	_ = conn.Close(t.Context())
	if conn, err := app(username); err == nil {
		conn.Close(t.Context())
		t.Fatal("revoked role could connect")
	}
}

func TestPostgresQuotaScopeAndSuspensionSQL(t *testing.T) {
	const tenant = "t0000000000000001"
	const database = tenant + "_db"
	const username = tenant + "_user"
	e := NewExecutor(NewRegistry(), t.TempDir(), nil)
	host := &fakePostgres{roles: map[string]bool{username: false}}
	e.postgres = host
	for _, input := range []map[string]any{
		{"db_name": "t0000000000000002_db", "over_quota": true},
		{"db_name": database + `"; --`, "over_quota": true},
		{"db_name": database, "over_quota": false, "roles": []string{"t0000000000000002_user"}},
		{"db_name": database, "over_quota": false, "roles": []string{username + `"; --`}},
		{"db_name": database, "over_quota": false, "roles": []string{tenant + "_"}},
		{"db_name": database},
	} {
		raw, _ := json.Marshal(input)
		if _, err := e.Execute("postgres_apply_quota", tenant, raw); err == nil {
			t.Fatalf("accepted invalid quota input %v", input)
		}
	}
	if len(host.statements) != 0 {
		t.Fatal("invalid input reached PostgreSQL")
	}
	run := func(action string, input map[string]any) string {
		t.Helper()
		host.statements = nil
		raw, _ := json.Marshal(input)
		if _, err := e.Execute(action, tenant, raw); err != nil {
			t.Fatal(err)
		}
		return strings.Join(host.statements, "\n")
	}
	block := map[string]any{"db_name": database, "over_quota": true}
	for range 2 {
		sql := run("postgres_apply_quota", block)
		revoke := strings.Index(sql, `REVOKE CONNECT ON DATABASE "`+database+`" FROM PUBLIC, "`+username+`"; COMMIT`)
		terminate := strings.Index(sql, "pg_terminate_backend")
		if revoke < 0 || terminate < revoke || !strings.Contains(sql, "datname=$1") || !strings.Contains(sql, "pid<>pg_catalog.pg_backend_pid()") {
			t.Fatalf("unexpected block SQL: %s", sql)
		}
	}
	host.blocked = true
	sql := run("postgres_grant", map[string]any{"db_name": database, "username": username, "privilege": "SELECT"})
	if strings.Contains(sql, "GRANT CONNECT") || !strings.Contains(sql, "REVOKE CONNECT") || !strings.Contains(sql, "GRANT SELECT") {
		t.Fatalf("unexpected blocked grant SQL: %s", sql)
	}
	sql = run("postgres_apply_quota", map[string]any{"db_name": database, "over_quota": false, "roles": []string{username}})
	if !strings.Contains(sql, `GRANT CONNECT ON DATABASE "`+database+`" TO "`+username+`"`) ||
		!strings.Contains(sql, "RESET default_transaction_read_only") || strings.Contains(sql, "ALTER ROLE") {
		t.Fatalf("restoration must preserve suspended NOLOGIN roles: %s", sql)
	}
	host.statements = nil
	if err := e.applyPostgresSuspension(t.Context(), tenant, false, &suspensionState{PostgresRoles: map[string]bool{username: true}}); err != nil {
		t.Fatal(err)
	}
	if sql := strings.Join(host.statements, "\n"); !strings.Contains(sql, " LOGIN") || strings.Contains(sql, "CONNECT ON DATABASE") || strings.Contains(sql, "RESET") {
		t.Fatalf("unsuspension must preserve quota ACLs: %s", sql)
	}
}
