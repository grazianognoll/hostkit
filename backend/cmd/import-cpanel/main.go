package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"

	"github.com/emanuele/hostkit/backend/internal/cpanel"
	"github.com/emanuele/hostkit/backend/internal/storage"
	"github.com/emanuele/hostkit/backend/internal/storage/postgres"
	"github.com/emanuele/hostkit/backend/internal/storage/repository"
	"github.com/emanuele/hostkit/backend/internal/storage/sqlite"
	_ "github.com/lib/pq"
	_ "modernc.org/sqlite"
)

type paths []string

func (p *paths) String() string { return fmt.Sprint([]string(*p)) }
func (p *paths) Set(value string) error {
	*p = append(*p, value)
	return nil
}

func main() {
	var archives paths
	flag.Var(&archives, "archive", "archive path or split part path, repeat in order for split backups")
	source := flag.String("ssh-source", "", "configured OpenSSH host alias")
	account := flag.String("cpanel-user", "", "source account for SSH pkgacct")
	execute := flag.Bool("execute", false, "queue the confirmed import of website files into draft sites")
	restoreMySQL := flag.Bool("restore-mysql", false, "restore managed MySQL databases and users after the website copy")
	restoreMail := flag.Bool("restore-mail", false, "restore archived mail into the configured mail backend")
	restoreTLS := flag.Bool("restore-tls", false, "import supported archived TLS pairs for verified deployment")
	importID := flag.String("import-id", "", "saved import ID to execute")
	planID := flag.Int64("plan-id", 0, "optional HostKit service plan for the new tenant")
	admin := flag.String("admin", "", "active HostKit admin username used for attribution")
	dryRun := flag.Bool("dry-run", false, "stage and inspect the archive without changing tenant resources")
	flag.Parse()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	var err error
	switch {
	case flag.NArg() != 0, *planID < 0, len(archives) > 512, (*restoreMySQL || *restoreMail || *restoreTLS) && !*execute:
		err = errors.New("invalid cPanel import arguments")
	case *execute && !*dryRun && len(archives) == 0 && *source == "" && *account == "" && *admin != "" && cpanel.ValidID(*importID):
		err = withStore(func(store repository.Store) error {
			actor, err := store.Users().ByUsername(ctx, *admin)
			if err != nil || actor.Role != repository.RoleAdmin || actor.Status != "active" {
				return errors.New("active HostKit admin required")
			}
			item, err := cpanel.Confirm(ctx, store, actor.ID, *importID, *planID, cpanel.ConfirmOptions{MySQL: *restoreMySQL, Mail: *restoreMail, TLS: *restoreTLS})
			if err != nil {
				return err
			}
			return printRecord(item)
		})
	case *dryRun && !*execute && *importID == "" && *planID == 0 && *admin == "" && (len(archives) > 0) != (*source != "") &&
		(*source != "") == (*account != ""):
		err = withStore(func(store repository.Store) error { return plan(ctx, store, archives, *source, *account) })
	default:
		err = errors.New("use --dry-run with --archive or SSH, or --execute with --import-id and --admin")
	}
	if err != nil {
		if !errors.Is(err, cpanel.ErrConflict) && !errors.Is(err, cpanel.ErrWebsites) && *execute && *importID != "" && *admin != "" {
			fmt.Fprintln(os.Stderr, "could not queue the cPanel website import")
		} else {
			fmt.Fprintln(os.Stderr, err)
		}
		os.Exit(1)
	}
}

func withStore(run func(repository.Store) error) error {
	dsn := storage.DSN()
	driver := storage.Driver(dsn)
	db, err := sql.Open(driver, dsn)
	if err != nil {
		return cpanel.ErrStore
	}
	defer db.Close()
	var store repository.Store = sqlite.NewStore(db)
	if driver == "postgres" {
		store = postgres.NewStore(db)
	}
	return run(store)
}

func plan(ctx context.Context, store repository.Store, archives []string, source, account string) error {
	var item repository.CPanelImport
	var err error
	consume := func(input io.Reader) error {
		var err error
		item, err = cpanel.Ingest(ctx, store.CPanelImports(), nil, input)
		return err
	}
	if source != "" {
		err = cpanel.PullSSH(ctx, cpanel.OpenSSH{}, source, account, consume)
	} else {
		err = readFiles(archives, consume)
	}
	if err != nil {
		return err
	}
	return printRecord(item)
}

func printRecord(item repository.CPanelImport) error {
	encoder := json.NewEncoder(os.Stdout)
	encoder.SetIndent("", "  ")
	return encoder.Encode(item)
}

func readFiles(paths []string, consume func(io.Reader) error) error {
	readers := make([]io.Reader, 0, len(paths))
	for _, path := range paths {
		info, err := os.Stat(path)
		if err != nil || !info.Mode().IsRegular() {
			return errors.New("cannot open cPanel archive part")
		}
		file, err := os.Open(path)
		if err != nil {
			return errors.New("cannot open cPanel archive part")
		}
		defer file.Close()
		readers = append(readers, file)
	}
	return consume(io.MultiReader(readers...))
}
