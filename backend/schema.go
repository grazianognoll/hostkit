// Package backend contains the migration manifest shipped with the API.
package backend

import (
	"context"
	"database/sql"
	"embed"
	"errors"
	"strings"
)

//go:embed migrations/*.sql migrations-pg/*.sql
var migrations embed.FS

func CheckSchema(ctx context.Context, db *sql.DB, driver string) error {
	dir := "migrations"
	if driver == "postgres" {
		dir = "migrations-pg"
	}
	files, err := migrations.ReadDir(dir)
	if err != nil {
		return err
	}
	expected := make(map[string]bool, len(files))
	for _, file := range files {
		if strings.HasSuffix(file.Name(), ".sql") {
			expected[file.Name()] = true
		}
	}
	rows, err := db.QueryContext(ctx, "SELECT name FROM schema_migrations")
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return err
		}
		if !expected[name] {
			return errors.New("unknown migration")
		}
		delete(expected, name)
	}
	if len(expected) != 0 {
		return errors.New("pending migrations")
	}
	return rows.Err()
}
