package migrator

import (
	"database/sql"
	"fmt"
	"io/fs"
	"sort"
	"strings"
)

func Apply(db *sql.DB, migrationFS fs.FS, postgres bool) error {
	table := `CREATE TABLE IF NOT EXISTS schema_migrations (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  name TEXT NOT NULL UNIQUE,
  applied_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
 );`
	parameter := "?"
	if postgres {
		table = `CREATE TABLE IF NOT EXISTS schema_migrations (
   id BIGSERIAL PRIMARY KEY,
   name TEXT NOT NULL UNIQUE,
   applied_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP
  );`
		parameter = "$1"
	}
	if _, err := db.Exec(table); err != nil {
		return err
	}

	files, err := listMigrationFiles(migrationFS)
	if err != nil {
		return err
	}

	for _, name := range files {
		applied, err := isApplied(db, name, parameter)
		if err != nil {
			return err
		}
		if applied {
			continue
		}

		content, err := fs.ReadFile(migrationFS, name)
		if err != nil {
			return fmt.Errorf("read %s: %w", name, err)
		}

		if err := runMigration(db, name, string(content), parameter); err != nil {
			return err
		}
	}

	return nil
}

func listMigrationFiles(migrationFS fs.FS) ([]string, error) {
	entries, err := fs.ReadDir(migrationFS, ".")
	if err != nil {
		return nil, fmt.Errorf("read migrations dir: %w", err)
	}

	var out []string
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name := entry.Name()
		if strings.HasSuffix(name, ".sql") {
			out = append(out, name)
		}
	}
	sort.Strings(out)
	return out, nil
}

func isApplied(db *sql.DB, name, parameter string) (bool, error) {
	var count int
	if err := db.QueryRow(`SELECT COUNT(1) FROM schema_migrations WHERE name = `+parameter, name).Scan(&count); err != nil {
		return false, err
	}
	return count > 0, nil
}

func runMigration(db *sql.DB, name, sqlSource, parameter string) error {
	tx, err := db.Begin()
	if err != nil {
		return err
	}

	if _, err := tx.Exec(sqlSource); err != nil {
		_ = tx.Rollback()
		return fmt.Errorf("execute migration %s: %w", name, err)
	}

	if _, err := tx.Exec(`INSERT INTO schema_migrations (name) VALUES (`+parameter+`)`, name); err != nil {
		_ = tx.Rollback()
		return fmt.Errorf("mark migration %s: %w", name, err)
	}

	return tx.Commit()
}
