package actions

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"
)

func TestPostgresCleanupValidation(t *testing.T) {
	const tenant = "t0000000000000001"
	for _, tc := range []struct {
		req postgresCleanupRequest
		ok  bool
	}{
		{postgresCleanupRequest{Operation: "drop", Schema: "public", Table: `mixed"; DROP TABLE x;--`}, true},
		{postgresCleanupRequest{Operation: "drop", Schema: "pg_catalog", Table: "pg_class"}, false},
		{postgresCleanupRequest{Operation: "drop", Schema: "Information_Schema", Table: "tables"}, false},
		{postgresCleanupRequest{Operation: "drop", Schema: "pg_toast", Table: "table"}, false},
		{postgresCleanupRequest{Operation: "drop", Schema: "public", Table: "bad\x00name"}, false},
		{postgresCleanupRequest{Operation: "truncate", Schema: "public", Table: strings.Repeat("é", 32)}, false},
		{postgresCleanupRequest{Operation: "drop", Schema: "public", Table: "data", Cascade: true}, false},
		{postgresCleanupRequest{Operation: "vacuum", Schema: "public"}, false},
		{postgresCleanupRequest{Operation: "vacuum", Full: true}, true},
		{postgresCleanupRequest{Operation: "list", Roles: []string{"t0000000000000002_app"}}, false},
		{postgresCleanupRequest{Operation: "list", Database: "t0000000000000002_db"}, false},
		{postgresCleanupRequest{Operation: "SELECT 1"}, false},
	} {
		if tc.req.Database == "" {
			tc.req.Database = tenant + "_db"
		}
		if _, err := tc.req.validate(tenant); (err == nil) != tc.ok {
			t.Errorf("%+v validated with %v", tc.req, err)
		}
	}
	if got := (cleanupTable{Schema: "public", Name: `a";--`}).identifier(); got != `"public"."a"";--"` {
		t.Fatalf("unsafe table quoting: %q", got)
	}
}

func TestPostgresCleanupRejectsInvalidDeadlineBeforeConnecting(t *testing.T) {
	const tenant = "t0000000000000001"
	e := NewExecutor(NewRegistry(), t.TempDir(), nil)
	host := &fakePostgres{}
	e.postgres = host
	for _, expiresAt := range []time.Time{time.Now().Add(-time.Second), time.Now().Add(5 * time.Hour)} {
		raw, err := json.Marshal(postgresCleanupRequest{Database: tenant + "_db", Operation: "list", ExpiresAt: expiresAt})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := e.ExecuteContext(t.Context(), ActionPostgresCleanup, tenant, raw); err == nil {
			t.Fatal("accepted an expired or oversized cleanup window")
		}
	}
	if len(host.statements) != 0 {
		t.Fatal("invalid windows reached the customer database")
	}
}

type fakeCleanupPostgres struct {
	fakePostgres
	isolated bool
	verified bool
	tables   []cleanupTable
}

func (f *fakeCleanupPostgres) boolean(ctx context.Context, query string, args ...any) (bool, error) {
	switch {
	case strings.Contains(query, "pg_stat_activity"):
		return f.isolated, nil
	case strings.Contains(query, "pg_trigger"):
		return f.verified, nil
	default:
		return f.fakePostgres.boolean(ctx, query, args...)
	}
}

func (f *fakeCleanupPostgres) cleanupTables(_ context.Context, query string, args ...any) ([]cleanupTable, error) {
	return f.tables, nil
}

func TestPostgresCleanupRequiresBlockAndVerifiedOwnership(t *testing.T) {
	req := postgresCleanupRequest{Database: "tenant_db", Operation: "truncate", Schema: "public", Table: "data"}
	roles := []string{postgresOwnerName(req.Database), "tenant_app"}
	for _, tc := range []struct {
		blocked, isolated, owned, lockedOwner, want bool
	}{
		{false, true, true, true, false},
		{true, false, true, true, false},
		{true, true, false, false, false},
		{true, true, true, false, false},
		{true, true, true, true, true},
	} {
		f := &fakeCleanupPostgres{fakePostgres: fakePostgres{blocked: tc.blocked}, isolated: tc.isolated, verified: tc.lockedOwner}
		if tc.owned {
			f.tables = []cleanupTable{{OID: 10, Schema: "public", Name: "data", Owner: "tenant_app"}}
		}
		_, err := runPostgresCleanup(t.Context(), f, req, roles)
		if (err == nil) != tc.want || strings.Contains(strings.Join(f.statements, "\n"), `TRUNCATE TABLE ONLY "public"."data" RESTRICT`) != tc.want {
			t.Fatalf("%+v: %v, SQL %v", tc, err, f.statements)
		}
	}
}

func TestPostgres16Cleanup(t *testing.T) {
	if os.Getenv("HOSTKIT_TEST_CUSTOMER_PG") != "1" {
		t.Skip("set HOSTKIT_TEST_CUSTOMER_PG=1 with a disposable PostgreSQL 16 server")
	}
	const tenant = "t0000000000000800"
	const foreign = "t0000000000000801"
	const database = tenant + "_cleanup"
	const app = tenant + "_app"
	const foreignApp = foreign + "_app"
	e := NewExecutor(NewRegistry(), t.TempDir(), nil)
	call := func(identity, action string, payload any) (string, error) {
		t.Helper()
		raw, err := json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
		return e.ExecuteContext(context.WithoutCancel(t.Context()), action, identity, raw)
	}
	run := func(identity, action string, payload any) {
		t.Helper()
		if _, err := call(identity, action, payload); err != nil {
			t.Fatalf("%s: %v", action, err)
		}
	}
	for _, identity := range []string{tenant, foreign} {
		payload := map[string]string{"username": identity + "_app", "password": "cleanup-fixture"}
		run(identity, "postgres_create_user", payload)
		t.Cleanup(func() { run(identity, "postgres_drop_user", payload) })
	}
	db := map[string]string{"db_name": database}
	run(tenant, "postgres_create_database", db)
	t.Cleanup(func() { run(tenant, "postgres_drop_database", db) })
	run(tenant, "postgres_grant", map[string]string{"db_name": database, "username": app, "privilege": "ALL"})
	admin, err := e.postgres.connect(t.Context(), database)
	if err != nil {
		t.Fatal(err)
	}
	fixtures := `
		CREATE TABLE public.parent (id integer PRIMARY KEY);
		CREATE TABLE public.child (id integer REFERENCES public.parent);
		INSERT INTO public.parent VALUES (1);
		INSERT INTO public.child VALUES (1);
		CREATE TABLE public."mixed"";--" (value text);
		CREATE TABLE public.foreign_table (id integer REFERENCES public.parent);
		CREATE TABLE public.protected (id integer) PARTITION BY RANGE (id);
		CREATE TABLE public.protected_partition PARTITION OF public.protected FOR VALUES FROM (0) TO (10);
		CREATE TABLE public.triggered (id integer);
		CREATE FUNCTION public.on_truncate() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RETURN NULL; END $$;
		CREATE TRIGGER on_truncate BEFORE TRUNCATE ON public.triggered EXECUTE FUNCTION public.on_truncate();
		ALTER TABLE public.parent OWNER TO ` + app + `;
		ALTER TABLE public.child OWNER TO ` + app + `;
		ALTER TABLE public."mixed"";--" OWNER TO ` + app + `;
		ALTER TABLE public.foreign_table OWNER TO ` + foreignApp + `;
		ALTER TABLE public.protected OWNER TO ` + app + `;
		ALTER TABLE public.protected_partition OWNER TO ` + foreignApp + `;
		ALTER TABLE public.triggered OWNER TO ` + app
	if err := admin.exec(t.Context(), fixtures); err != nil {
		t.Fatal(err)
	}
	admin.close(t.Context())
	req := postgresCleanupRequest{Database: database, Operation: "list", Roles: []string{app}, ExpiresAt: time.Now().Add(time.Minute)}
	if _, err := call(tenant, ActionPostgresCleanup, req); err == nil {
		t.Fatal("cleanup ran on an unblocked database")
	}
	run(tenant, "postgres_apply_quota", map[string]any{"db_name": database, "over_quota": true})
	out, err := call(tenant, ActionPostgresCleanup, req)
	var result cleanupResult
	if err != nil || json.Unmarshal([]byte(out), &result) != nil || result.Tables == nil || len(*result.Tables) != 5 || result.Bytes == 0 || strings.Contains(out, "foreign_table") {
		t.Fatalf("unexpected list result %s, %v", out, err)
	}
	if _, err := call(foreign, ActionPostgresCleanup, req); err == nil {
		t.Fatal("cross-tenant database request succeeded")
	}
	req.Operation, req.Schema = "drop", "public"
	for _, name := range []string{"foreign_table", "protected", "missing"} {
		req.Table = name
		if _, err := call(tenant, ActionPostgresCleanup, req); err == nil {
			t.Fatalf("dropped forbidden table %s", name)
		}
	}
	req.Table, req.Schema = "pg_class", "pg_catalog"
	if _, err := call(tenant, ActionPostgresCleanup, req); err == nil {
		t.Fatal("system table was accepted")
	}
	req.Operation, req.Schema, req.Table, req.Cascade = "truncate", "public", "parent", true
	if _, err := call(tenant, ActionPostgresCleanup, req); err == nil {
		t.Fatal("cascade crossed ownership")
	}
	req.Table, req.Cascade = "triggered", false
	if _, err := call(tenant, ActionPostgresCleanup, req); err == nil {
		t.Fatal("TRUNCATE trigger was accepted")
	}
	admin, err = e.postgres.connect(t.Context(), database)
	if err != nil {
		t.Fatal(err)
	}
	if err := admin.exec(t.Context(), "SET default_transaction_read_only=off"); err != nil {
		t.Fatal(err)
	}
	if err := admin.exec(t.Context(), "DROP TABLE public.foreign_table"); err != nil {
		t.Fatal(err)
	}
	admin.close(t.Context())
	req.Table, req.Cascade = "parent", true
	run(tenant, ActionPostgresCleanup, req)
	req.Operation, req.Table, req.Cascade = "drop", `mixed";--`, false
	run(tenant, ActionPostgresCleanup, req)
	req.Operation, req.Table, req.Full = "vacuum", "child", true
	run(tenant, ActionPostgresCleanup, req)
	req.Schema, req.Table, req.Full = "", "", false
	run(tenant, ActionPostgresCleanup, req)
	admin, err = e.postgres.connect(t.Context(), database)
	if err != nil {
		t.Fatal(err)
	}
	defer admin.close(t.Context())
	if isolated, err := admin.boolean(t.Context(), `SELECT NOT pg_catalog.has_database_privilege($1, pg_catalog.current_database(), 'CONNECT') AND NOT EXISTS (SELECT FROM public.child)`, app); err != nil || !isolated {
		t.Fatalf("cleanup did not empty child while preserving CONNECT block: %v", err)
	}
}
