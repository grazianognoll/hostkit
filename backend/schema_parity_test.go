package backend

import (
	"database/sql"
	"io/fs"
	"os"
	"strings"
	"testing"

	"github.com/emanuele/hostkit/backend/internal/storage/sqlite/migrator"
)

func TestMigrationParity(t *testing.T) {
	dsn := os.Getenv("HOSTKIT_TEST_PARITY_POSTGRES_DSN")
	if dsn == "" {
		t.Skip("disposable PostgreSQL DSN is required")
	}
	schemas := make(map[string]map[string]logicalColumn)
	for _, db := range []struct{ driver, dsn, dir, query string }{
		{"sqlite", ":memory:", "migrations", `
			SELECT m.name,p.name,p.type,p.pk
			FROM sqlite_schema m JOIN pragma_table_info(m.name) p
			WHERE m.type='table' AND m.name NOT GLOB 'sqlite_*' AND m.name<>'schema_migrations'`},
		{"postgres", dsn, "migrations-pg", `
		    SELECT c.table_name,c.column_name,c.data_type,COALESCE(pk.ordinal_position,0)
			FROM information_schema.columns c
			LEFT JOIN (
				SELECT k.table_name,k.column_name,k.ordinal_position
				FROM information_schema.key_column_usage k
				JOIN information_schema.table_constraints t
				  USING(constraint_catalog,constraint_schema,constraint_name,table_catalog,table_schema,table_name)
				WHERE t.constraint_type='PRIMARY KEY' AND k.table_schema='public'
			) pk USING(table_name,column_name)
			WHERE c.table_schema='public' AND c.table_name<>'schema_migrations'`},
	} {
		schemas[db.driver] = migrationColumns(t, db.driver, db.dsn, db.dir, db.query)
	}
	for _, side := range []string{"sqlite", "postgres"} {
		other := "sqlite"
		if side == "sqlite" {
			other = "postgres"
		}
		for name, typ := range schemas[side] {
			if actual, exists := schemas[other][name]; !exists {
				t.Errorf("%s: %s missing in %s", side, name, other)
			} else if side == "sqlite" && actual != typ {
				t.Errorf("%s: SQLite %+v, PostgreSQL %+v", name, typ, actual)
			}
		}
	}
}

type logicalColumn struct {
	Type               string
	PrimaryKeyPosition int
}

func migrationColumns(t *testing.T, driver, dsn, dir, query string) map[string]logicalColumn {
	t.Helper()
	db, err := sql.Open(driver, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	sub, err := fs.Sub(migrations, dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := migrator.Apply(db, sub, driver == "postgres"); err != nil {
		t.Fatal(err)
	}
	if err := CheckSchema(t.Context(), db, driver); err != nil {
		t.Fatal(err)
	}
	rows, err := db.QueryContext(t.Context(), query)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	columns := make(map[string]logicalColumn)
	for rows.Next() {
		var table, column, typ string
		var pk int
		if err := rows.Scan(&table, &column, &typ, &pk); err != nil {
			t.Fatal(err)
		}
		name := table + "." + column
		normalized := logicalColumnType(typ)
		if driver == "sqlite" && normalized == "text" {
			switch name {
			case "sites.metadata", "audit_logs.metadata", "jobs.payload":
				// These SQLite fields store the application JSON as text.
				normalized = "jsonb"
			}
		}
		columns[name] = logicalColumn{normalized, pk}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return columns
}

func logicalColumnType(typ string) string {
	typ = strings.ToLower(typ)
	switch typ {
	case "integer", "bigint", "smallint", "boolean":
		return "integer"
	case "text", "character varying", "datetime", "timestamp with time zone", "timestamp without time zone":
		return "text"
	case "blob", "bytea":
		return "binary"
	case "real", "double precision", "numeric":
		return "number"
	default:
		return typ
	}
}
