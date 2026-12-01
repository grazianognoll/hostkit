package actions

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// DatabaseStageError reports a fixed, non-secret staging failure to the panel.
type DatabaseStageError string

func (e DatabaseStageError) Error() string { return string(e) }

func (e *Executor) importBackupDatabase(ctx context.Context, tmp string, root *os.Root, source, target backupAsset) error {
	dir := os.Getenv("BACKUP_DB_IMPORT_CREDENTIALS")
	if err := trustedBackupDir(dir); err != nil {
		return DatabaseStageError("database import credentials directory unavailable")
	}
	file := filepath.Join(dir, target.Kind+"-"+target.Name+".json")
	info, err := os.Lstat(file)
	if err != nil || !info.Mode().IsRegular() || !trustedOwner(info) || info.Mode().Perm() != 0600 || info.Size() > 16384 {
		return DatabaseStageError("database import requires a private credential file for the destination")
	}
	raw, err := os.ReadFile(file)
	if err != nil {
		return DatabaseStageError("cannot read database import credentials")
	}
	var credentials struct {
		User     string `json:"user"`
		Password string `json:"password"`
	}
	if json.Unmarshal(raw, &credentials) != nil || !mysqlUserPattern.MatchString(credentials.User) ||
		!strings.HasPrefix(credentials.User, strings.SplitN(target.Name, "_", 2)[0]+"_") || credentials.Password == "" ||
		strings.ContainsRune(credentials.Password, 0) {
		return DatabaseStageError("invalid scoped database import credentials")
	}
	suffix := ".dump"
	if source.Kind == "mysql" {
		suffix = ".sql"
	}
	path := filepath.Join("data", source.Name+suffix)
	entry, err := root.Lstat(path)
	if err != nil || !entry.Mode().IsRegular() {
		return fmt.Errorf("database dump is missing")
	}
	dump, err := root.Open(path)
	if err != nil {
		return err
	}
	defer dump.Close()
	if target.Kind == "mysql" {
		host, port := backupEnv("MYSQL_HOST", "mysql"), backupEnv("MYSQL_PORT", "3306")
		if err := validateDumpEndpoint(host, port); err != nil {
			return err
		}
		defaults, err := mysqlBackupDefaults(tmp, credentials.Password)
		if err != nil {
			return err
		}
		args := []string{"--defaults-file=" + defaults, "--no-login-paths", "--binary-mode", "--local-infile=0", "--batch", "--skip-force", "--protocol=TCP",
			"--host=" + host, "--port=" + port, "--user=" + credentials.User}
		tlsArgs, err := mysqlTLSArgs()
		if err != nil {
			return err
		}
		args = append(args, tlsArgs...)
		query := append(append([]string{}, args...), "--skip-column-names", "--", target.Name)
		if err := e.checkImportDatabase(ctx, nil, "mysql", query, mysqlImportInventory, true); err != nil {
			return err
		}
		_, err = e.host.run(ctx, "", dump, nil, "mysql", append(args, "--", target.Name)...)
		if err != nil {
			return DatabaseStageError("MySQL restore failed; discard the staging database and provision a fresh destination")
		}
		return e.checkImportDatabase(ctx, nil, "mysql", query, mysqlImportInventory, false)
	}
	host, port := backupEnv("HOSTKIT_CUSTOMER_PG_HOST", "customer-postgres"), backupEnv("HOSTKIT_CUSTOMER_PG_PORT", "5432")
	if err := validateDumpEndpoint(host, port); err != nil {
		return err
	}
	env, err := pgBackupEnv(credentials.Password)
	if err != nil {
		return err
	}
	connection := []string{"--no-password", "--host=" + host, "--port=" + port, "--username=" + credentials.User, "--dbname=" + target.Name}
	query := append(append([]string{}, connection...), "--no-psqlrc", "--no-align", "--tuples-only", "--set=ON_ERROR_STOP=1")
	if err := e.checkImportDatabase(ctx, env, "psql", query, postgresImportInventory, true); err != nil {
		return err
	}
	if _, err := e.host.run(ctx, "", dump, env, "pg_restore", append(connection, "--no-owner", "--no-acl",
		"--single-transaction", "--exit-on-error")...); err != nil {
		return DatabaseStageError("PostgreSQL staging restore failed")
	}
	return e.checkImportDatabase(ctx, env, "psql", query, postgresImportInventory, false)
}

const mysqlImportInventory = `SELECT
	(SELECT COUNT(*) FROM information_schema.TABLES WHERE TABLE_SCHEMA = DATABASE()) +
	(SELECT COUNT(*) FROM information_schema.ROUTINES WHERE ROUTINE_SCHEMA = DATABASE()) +
	(SELECT COUNT(*) FROM information_schema.EVENTS WHERE EVENT_SCHEMA = DATABASE());`

// pg_dump archives schemas and objects with user dependencies. Count user
// schemas plus objects in public, including types and routines without tables.
const postgresImportInventory = `SELECT
	(SELECT count(*) FROM pg_namespace WHERE nspname !~ '^pg_' AND nspname NOT IN ('public', 'information_schema')) +
	(SELECT count(*) FROM pg_class WHERE relnamespace = 'public'::regnamespace) +
	(SELECT count(*) FROM pg_proc WHERE pronamespace = 'public'::regnamespace) +
	(SELECT count(*) FROM pg_type WHERE typnamespace = 'public'::regnamespace) +
	(SELECT count(*) FROM pg_extension WHERE extname <> 'plpgsql') +
	(SELECT count(*) FROM pg_largeobject_metadata);`

func (e *Executor) checkImportDatabase(ctx context.Context, env []string, command string, args []string, query string, empty bool) error {
	raw, err := e.host.run(ctx, "", strings.NewReader(query+"\n"), env, command, args...)
	if err != nil {
		return DatabaseStageError("could not verify staging database")
	}
	count, err := strconv.ParseUint(strings.TrimSpace(string(raw)), 10, 64)
	if err != nil {
		return DatabaseStageError("invalid staging database inventory")
	}
	if empty && count != 0 {
		return DatabaseStageError("import requires a fresh, empty staging database")
	}
	return nil
}

const mailImportMount = "/run/hostkit-mail-import"

func (e *Executor) importBackupMail(ctx context.Context, tenant, stage string, root, tenantRoot *os.Root, in backupInput) (string, error) {
	container := os.Getenv("BACKUP_MAIL_DOVECOT_CONTAINER")
	subdir := os.Getenv("BACKUP_MAILDIR_SUB")
	dms, isDMS := e.mailcow.(*dmsBackend)
	if isDMS {
		container, subdir = dms.container, ""
		if err := dms.verifyImport(ctx, in.Asset, in.Mailboxes); err != nil {
			return "", err
		}
	} else if _, err := e.ownedMailDomain(ctx, tenant, in.Asset.Name, in.Asset.ID, false); err != nil {
		return "", err
	}
	if !backupSegment.MatchString(container) || (subdir != "" && !backupSegment.MatchString(subdir)) {
		return "", fmt.Errorf("invalid mail import configuration")
	}
	// The staging root is mounted inside Dovecot. Keep the stage inaccessible
	// to host tenants while permitting the configured vmail GID.
	if err := e.host.chown(root, ".", 0, 5000); err != nil {
		return "", err
	}
	if err := root.Chmod(".", 0710); err != nil {
		return "", err
	}
	if err := ensureClientDir(tenantRoot); err != nil {
		return "", err
	}
	result := mailImportResult{}
	for _, local := range in.Mailboxes {
		path := filepath.Join("data", in.Asset.Name, local, subdir)
		address := local + "@" + in.Asset.Name
		found := true
		for _, component := range []string{filepath.Join("data", in.Asset.Name), filepath.Join("data", in.Asset.Name, local), path} {
			info, err := root.Lstat(component)
			if err != nil || !info.IsDir() {
				found = false
				break
			}
		}
		if !found {
			result.Mailboxes = append(result.Mailboxes, mailboxImportResult{address, "absent from snapshot"})
			continue
		}
		source := filepath.ToSlash(filepath.Join(mailImportMount, filepath.Base(stage), path))
		status := resumeMailboxImport(tenantRoot, in, address, in.MailboxIDs[local], func() error {
			args := []string{"doveadm", "import", "-u", address, "maildir:" + source, "", "ALL"}
			if isDMS {
				_, err := dms.exec(ctx, args...)
				return err
			}
			_, err := e.host.run(ctx, "", nil, nil, "docker", append([]string{"exec", "--", container}, args...)...)
			return err
		})
		result.Mailboxes = append(result.Mailboxes, mailboxImportResult{address, status})
	}
	for _, item := range result.Mailboxes {
		if item.Status != "completed" && item.Status != "already completed" {
			result.Error = "Mail import is incomplete. Completed mailboxes will be skipped when you restore this snapshot again. Review mailboxes that need operator review before retrying them."
			break
		}
	}
	out, err := json.Marshal(result)
	return string(out), err
}

type mailboxImportResult struct {
	Address string `json:"address"`
	Status  string `json:"status"`
}

type mailImportResult struct {
	Mailboxes []mailboxImportResult `json:"mailboxes"`
	Error     string                `json:"error,omitempty"`
}

func resumeMailboxImport(root *os.Root, in backupInput, address string, mailboxID int64, run func() error) string {
	key := sha256.Sum256([]byte(fmt.Sprintf("%s\x00%s\x00%s\x00%d\x00%d", in.Target, in.Snapshot, address, in.Asset.ID, mailboxID)))
	path := fmt.Sprintf(".hostkit/mail-import-%x", key)
	previous, err := root.ReadFile(path)
	switch {
	case err == nil && string(previous) == "complete":
		return "already completed"
	case !os.IsNotExist(err):
		return "needs operator review"
	}
	// Persist intent before an append that may partially succeed. An ambiguous
	// result must never automatically append the same mailbox again.
	if err := atomicWrite(root, path, []byte("started"), 0600); err != nil {
		return "state unavailable"
	}
	if err := run(); err != nil {
		return "needs operator review"
	}
	if err := atomicWrite(root, path, []byte("complete"), 0600); err != nil {
		return "needs operator review"
	}
	return "completed"
}
