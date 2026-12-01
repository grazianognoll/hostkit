package actions

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

func (e *Executor) importBackupDatabase(ctx context.Context, tmp string, root *os.Root, source, target backupAsset) error {
	dir := os.Getenv("BACKUP_DB_IMPORT_CREDENTIALS")
	if err := trustedBackupDir(dir); err != nil {
		return fmt.Errorf("database import credentials directory unavailable")
	}
	file := filepath.Join(dir, target.Kind+"-"+target.Name+".json")
	info, err := os.Lstat(file)
	if err != nil || !info.Mode().IsRegular() || !trustedOwner(info) || info.Mode().Perm() != 0600 || info.Size() > 16384 {
		return fmt.Errorf("database import requires a private credential file for the destination")
	}
	raw, err := os.ReadFile(file)
	if err != nil {
		return fmt.Errorf("cannot read database import credentials")
	}
	var credentials struct {
		User     string `json:"user"`
		Password string `json:"password"`
	}
	if json.Unmarshal(raw, &credentials) != nil || !mysqlUserPattern.MatchString(credentials.User) ||
		!strings.HasPrefix(credentials.User, strings.SplitN(target.Name, "_", 2)[0]+"_") || credentials.Password == "" ||
		strings.ContainsRune(credentials.Password, 0) {
		return fmt.Errorf("invalid scoped database import credentials")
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
		_, err = e.host.run(ctx, "", dump, nil, "mysql", append(args, "--", target.Name)...)
		return err
	}
	host, port := backupEnv("HOSTKIT_CUSTOMER_PG_HOST", "customer-postgres"), backupEnv("HOSTKIT_CUSTOMER_PG_PORT", "5432")
	if err := validateDumpEndpoint(host, port); err != nil {
		return err
	}
	env, err := pgBackupEnv(credentials.Password)
	if err != nil {
		return err
	}
	_, err = e.host.run(ctx, "", dump, env, "pg_restore", "--no-password", "--no-owner", "--no-acl",
		"--clean", "--if-exists", "--single-transaction", "--exit-on-error", "--host="+host, "--port="+port, "--username="+credentials.User, "--dbname="+target.Name)
	return err
}

const mailImportMount = "/run/hostkit-mail-import"

func (e *Executor) importBackupMail(ctx context.Context, stage string, root *os.Root, in backupInput) (string, error) {
	container := os.Getenv("BACKUP_MAIL_DOVECOT_CONTAINER")
	subdir := os.Getenv("BACKUP_MAILDIR_SUB")
	dms, isDMS := e.mailcow.(*dmsBackend)
	if isDMS {
		container, subdir = dms.container, ""
		if err := dms.verifyImport(ctx, in.Asset, in.Mailboxes); err != nil {
			return "", err
		}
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
	type mailbox struct{ address, source string }
	var imports []mailbox
	for _, local := range in.Mailboxes {
		path := filepath.Join("data", in.Asset.Name, local, subdir)
		for _, component := range []string{filepath.Join("data", in.Asset.Name), filepath.Join("data", in.Asset.Name, local), path} {
			info, err := root.Lstat(component)
			if err != nil || !info.IsDir() {
				return "", fmt.Errorf("requested Maildir is absent from the snapshot")
			}
		}
		imports = append(imports, mailbox{local + "@" + in.Asset.Name, filepath.ToSlash(filepath.Join(mailImportMount, filepath.Base(stage), path))})
	}
	for _, item := range imports {
		args := []string{"doveadm", "import", "-u", item.address, "maildir:" + item.source, "", "ALL"}
		var err error
		if isDMS {
			_, err = dms.exec(ctx, args...)
		} else {
			_, err = e.host.run(ctx, "", nil, nil, "docker", append([]string{"exec", "--", container}, args...)...)
		}
		if err != nil {
			return "", fmt.Errorf("Maildir import stopped at %s: %w", item.address, err)
		}
	}
	return fmt.Sprintf("Imported %d mailboxes", len(imports)), nil
}
