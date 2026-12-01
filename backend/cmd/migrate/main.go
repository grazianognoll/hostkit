package main

import (
	"database/sql"
	"flag"
	"log"
	"os"

	"github.com/emanuele/hostkit/backend/internal/storage"
	"github.com/emanuele/hostkit/backend/internal/storage/sqlite/migrator"
	_ "github.com/lib/pq"
	_ "modernc.org/sqlite"
)

func main() {
	dsn := flag.String("dsn", storage.DSN(), "database datasource name")
	migrationPath := flag.String("migrations", "migrations", "migrations directory")
	flag.Parse()

	driver := storage.Driver(*dsn)
	db, err := sql.Open(driver, *dsn)
	if err != nil {
		log.Fatalf("open %s: %v", driver, err)
	}
	defer db.Close()

	if err := migrator.Apply(db, os.DirFS(*migrationPath), driver == "postgres"); err != nil {
		log.Fatalf("apply migrations: %v", err)
	}

	log.Printf("migrations applied (%s)", driver)
}
