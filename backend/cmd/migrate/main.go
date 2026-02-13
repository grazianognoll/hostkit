package main

import (
	"database/sql"
	"flag"
	"log"
	"os"

	"github.com/emanuele/hostkit/backend/internal/storage/sqlite/migrator"
	_ "modernc.org/sqlite"
)

func main() {
	dsn := flag.String("dsn", "./hostkit.db", "SQLite datasource name")
	migrationPath := flag.String("migrations", "migrations", "migrations directory")
	flag.Parse()

	db, err := sql.Open("sqlite", *dsn)
	if err != nil {
		log.Fatalf("open sqlite: %v", err)
	}
	defer db.Close()

	if err := migrator.Apply(db, os.DirFS(*migrationPath)); err != nil {
		log.Fatalf("apply migrations: %v", err)
	}

	log.Printf("migrations applied to %s", *dsn)
}
