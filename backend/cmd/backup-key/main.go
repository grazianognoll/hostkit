// backup-key exports one tenant repository password into a new private file.
package main

import (
	"context"
	"database/sql"
	"flag"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/emanuele/hostkit/backend/internal/jobs"
	"github.com/emanuele/hostkit/backend/internal/secretbox"
	"github.com/emanuele/hostkit/backend/internal/storage"
	"github.com/emanuele/hostkit/backend/internal/storage/postgres"
	"github.com/emanuele/hostkit/backend/internal/storage/repository"
	"github.com/emanuele/hostkit/backend/internal/storage/sqlite"
	_ "github.com/lib/pq"
	_ "modernc.org/sqlite"
)

func main() {
	tenantID := flag.Int64("tenant", 0, "HostKit tenant ID")
	output := flag.String("out", "", "new password file (0600)")
	flag.Parse()
	if err := export(*tenantID, *output); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func export(tenantID int64, output string) error {
	if tenantID <= 0 || output == "" {
		return fmt.Errorf("specify a positive -tenant ID and a new -out path")
	}
	box, err := secretbox.ParseKey(os.Getenv("HOSTKIT_SECRET_KEY"))
	if err != nil {
		return err
	}
	dsn := storage.DSN()
	driver := storage.Driver(dsn)
	db, err := sql.Open(driver, dsn)
	if err != nil {
		return fmt.Errorf("could not open panel database")
	}
	defer db.Close()
	var store repository.Store = sqlite.NewStore(db)
	if driver == "postgres" {
		store = postgres.NewStore(db)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	tenant, err := store.Tenants().ByID(ctx, tenantID)
	if err != nil {
		return fmt.Errorf("could not load tenant")
	}
	password, err := jobs.ExportBackupPassword(ctx, store, box, tenant)
	if err != nil {
		return fmt.Errorf("could not export tenant repository password: %w", err)
	}
	file, err := os.OpenFile(output, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	_, writeErr := io.WriteString(file, password+"\n")
	closeErr := file.Close()
	if writeErr != nil || closeErr != nil {
		_ = os.Remove(output)
		return fmt.Errorf("could not write repository password file")
	}
	return nil
}
