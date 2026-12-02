package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"time"

	"github.com/emanuele/hostkit/backend/internal/agentclient"
	"github.com/emanuele/hostkit/backend/internal/api"
	"github.com/emanuele/hostkit/backend/internal/secretbox"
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
	restoreCron := flag.Bool("restore-cron", false, "import compatible crontab entries as disabled jobs")
	importID := flag.String("import-id", "", "saved import ID to execute")
	planID := flag.Int64("plan-id", 0, "optional HostKit service plan for the new tenant")
	admin := flag.String("admin", "", "active HostKit admin username used for attribution")
	dryRun := flag.Bool("dry-run", false, "stage and inspect the archive without changing tenant resources")
	whmSource := flag.String("whm-source", "", "named WHM or cPanel API source")
	listAccounts := flag.Bool("list-accounts", false, "list accounts on the named source")
	pullAccounts := flag.String("pull-accounts", "", "queue a comma-separated list of source accounts")
	dnsDiff := flag.String("dns-diff", "", "preview DNS cutover for this zone and --import-id")
	flag.Parse()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	var err error
	switch {
	case flag.NArg() != 0, *planID < 0, len(archives) > 512, (*restoreMySQL || *restoreMail || *restoreTLS || *restoreCron) && !*execute:
		err = errors.New("invalid cPanel import arguments")
	case *whmSource != "" || *listAccounts || *pullAccounts != "":
		if *whmSource == "" || *listAccounts == (*pullAccounts != "") || *execute || *dryRun || len(archives) != 0 ||
			*source != "" || *account != "" || *importID != "" || *planID != 0 || *dnsDiff != "" || (*pullAccounts != "" && *admin == "") {
			err = errors.New("use --whm-source with --list-accounts or --pull-accounts and --admin")
			break
		}
		err = withStore(func(store repository.Store) error {
			return operateSource(ctx, store, *whmSource, *pullAccounts, *admin)
		})
	case *dnsDiff != "":
		if !cpanel.ValidID(*importID) || *execute || len(archives) != 0 || *source != "" || *account != "" || *planID != 0 {
			err = errors.New("use --dns-diff zone with --import-id")
			break
		}
		err = withStore(func(store repository.Store) error { return previewDNS(ctx, store, *importID, *dnsDiff) })

	case *execute && !*dryRun && len(archives) == 0 && *source == "" && *account == "" && *admin != "" && cpanel.ValidID(*importID):
		err = withStore(func(store repository.Store) error {
			actor, err := store.Users().ByUsername(ctx, *admin)
			if err != nil || actor.Role != repository.RoleAdmin || actor.Status != "active" {
				return errors.New("active HostKit admin required")
			}
			item, err := cpanel.Confirm(ctx, store, actor.ID, *importID, *planID, cpanel.ConfirmOptions{MySQL: *restoreMySQL, Mail: *restoreMail, TLS: *restoreTLS, Cron: *restoreCron})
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

func printRecord(item any) error {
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

func operateSource(ctx context.Context, store repository.Store, id, accounts, admin string) error {
	source, err := store.CPanelSources().ByID(ctx, id)
	if err != nil {
		return errors.New("cPanel source unavailable")
	}
	if accounts == "" {
		box, err := secretbox.FromEnv(slog.Default())
		if err != nil {
			return err
		}
		remote, err := cpanel.OpenSource(source, box)
		if err != nil {
			return err
		}
		defer remote.Close()
		if source.Kind == "cpanel" {
			backups, err := remote.Backups(ctx)
			if err != nil {
				return err
			}
			return printRecord(backups)
		}
		list, err := remote.Accounts(ctx)
		if err != nil {
			return err
		}
		return printRecord(list)
	}
	actor, err := store.Users().ByUsername(ctx, admin)
	if err != nil || actor.Role != repository.RoleAdmin || actor.Status != "active" {
		return errors.New("active HostKit admin required")
	}
	pulls, err := cpanel.QueuePulls(ctx, store, actor.ID, source, strings.Split(accounts, ","), false)
	if err != nil {
		return errors.New("could not queue cPanel pulls")
	}
	return printRecord(pulls)
}

func previewDNS(ctx context.Context, store repository.Store, id, zone string) error {
	box, err := secretbox.FromEnv(slog.Default())
	if err != nil {
		return err
	}
	agentURL := os.Getenv("AGENT_URL")
	if agentURL == "" {
		agentURL = "https://localhost:8081"
	}
	server := api.NewServer(store, api.Config{JobSecrets: box, AgentClient: agentclient.New(agentURL, os.Getenv("AGENT_SHARED_TOKEN"))})
	if err := server.ConfigureDomainDNS("1.1.1.1,8.8.8.8", os.Getenv("HOSTKIT_PUBLIC_IPS")); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	preview, err := server.PreviewCPanelDNS(ctx, id, zone)
	if err != nil {
		return err
	}
	return printRecord(preview)
}
