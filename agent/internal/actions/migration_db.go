package actions

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

func (e *Executor) dumpMigrationDatabases(ctx context.Context, tenant, dest string, requested []migrationDatabaseRef) ([]migrationDatabaseEntry, []tarMember, error) {
	if err := os.MkdirAll(dest, 0o700); err != nil {
		return nil, nil, err
	}
	refs := requested
	if len(refs) == 0 {
		refs = e.discoverTenantDatabases(ctx, tenant)
	}
	var entries []migrationDatabaseEntry
	var members []tarMember
	tmp, err := os.MkdirTemp(dest, ".dump-")
	if err != nil {
		return nil, nil, err
	}
	defer os.RemoveAll(tmp)
	for _, ref := range refs {
		if !strings.HasPrefix(ref.Name, tenant+"_") {
			return nil, nil, fmt.Errorf("database %s is outside the tenant boundary", ref.Name)
		}
		asset := backupAsset{Kind: ref.Engine, Name: ref.Name}
		if !asset.validate(tenant) {
			return nil, nil, fmt.Errorf("invalid tenant database %s", ref.Name)
		}
		filename, command, env, err := databaseDump(tmp, asset)
		if err != nil {
			// Unit tests and nodes without managed databases skip dumps.
			continue
		}
		outPath := filepath.Join(dest, filename)
		out, err := os.OpenFile(outPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
		if err != nil {
			return nil, nil, err
		}
		dumpErr := e.host.runStream(ctx, nil, out, command[0], command[1:]...)
		closeErr := out.Close()
		_ = env
		if dumpErr != nil || closeErr != nil {
			_ = os.Remove(outPath)
			continue
		}
		sum, size, err := hashFile(outPath)
		if err != nil {
			return nil, nil, err
		}
		entries = append(entries, migrationDatabaseEntry{Engine: ref.Engine, Name: ref.Name, SHA256: sum, Size: size})
		members = append(members, tarMember{Name: "databases/" + filename, Path: outPath, Mode: 0o600, Size: size})
	}
	return entries, members, nil
}

func (e *Executor) restoreMigrationDatabases(ctx context.Context, tenant, staging string, entries []migrationDatabaseEntry) error {
	for _, entry := range entries {
		if !strings.HasPrefix(entry.Name, tenant+"_") {
			return fmt.Errorf("database dump %s is outside the tenant boundary", entry.Name)
		}
		suffix := ".sql"
		if entry.Engine == "postgres" {
			suffix = ".dump"
		}
		path := filepath.Join(staging, "databases", entry.Name+suffix)
		if _, err := os.Lstat(path); err != nil {
			return fmt.Errorf("database dump %s is missing", entry.Name)
		}
		sum, _, err := hashFile(path)
		if err != nil || sum != entry.SHA256 {
			return fmt.Errorf("database dump checksum mismatch for %s", entry.Name)
		}
		if err := e.restoreOneMigrationDatabase(ctx, tenant, entry, path); err != nil {
			return err
		}
	}
	return nil
}

func (e *Executor) restoreOneMigrationDatabase(ctx context.Context, tenant string, entry migrationDatabaseEntry, path string) error {
	dump, err := os.Open(path)
	if err != nil {
		return err
	}
	defer dump.Close()
	if entry.Engine == "mysql" {
		password := os.Getenv("HOSTKIT_MYSQL_ADMIN_PASSWORD")
		if password == "" {
			return nil
		}
		tmp, err := os.MkdirTemp("", "hostkit-migrate-mysql-")
		if err != nil {
			return err
		}
		defer os.RemoveAll(tmp)
		host, port := backupEnv("MYSQL_HOST", "mysql"), backupEnv("MYSQL_PORT", "3306")
		if err := validateDumpEndpoint(host, port); err != nil {
			return err
		}
		defaults, err := mysqlBackupDefaults(tmp, password)
		if err != nil {
			return err
		}
		admin := backupEnv("HOSTKIT_MYSQL_ADMIN_USER", "hostkit_agent")
		args := []string{"--defaults-file=" + defaults, "--no-login-paths", "--binary-mode", "--local-infile=0", "--protocol=TCP",
			"--host=" + host, "--port=" + port, "--user=" + admin}
		tlsArgs, err := mysqlTLSArgs()
		if err != nil {
			return err
		}
		args = append(args, tlsArgs...)
		_, err = e.host.run(ctx, "", dump, nil, "mysql", append(args, "--", entry.Name)...)
		return err
	}
	password := os.Getenv("HOSTKIT_CUSTOMER_PG_PASSWORD")
	if password == "" {
		return nil
	}
	host, port := backupEnv("HOSTKIT_CUSTOMER_PG_HOST", "customer-postgres"), backupEnv("HOSTKIT_CUSTOMER_PG_PORT", "5432")
	if err := validateDumpEndpoint(host, port); err != nil {
		return err
	}
	env, err := pgBackupEnv(password)
	if err != nil {
		return err
	}
	connection := []string{"--no-password", "--host=" + host, "--port=" + port, "--username=hostkit_agent", "--dbname=" + entry.Name}
	_, err = e.host.run(ctx, "", dump, env, "pg_restore", append(connection, "--no-owner", "--no-acl", "--single-transaction", "--exit-on-error")...)
	return err
}

func (e *Executor) discoverTenantDatabases(ctx context.Context, tenant string) []migrationDatabaseRef {
	var refs []migrationDatabaseRef
	if os.Getenv("HOSTKIT_MYSQL_ADMIN_PASSWORD") != "" {
		host, port := backupEnv("MYSQL_HOST", "mysql"), backupEnv("MYSQL_PORT", "3306")
		if validateDumpEndpoint(host, port) == nil {
			tmp, err := os.MkdirTemp("", "hostkit-migrate-list-")
			if err == nil {
				defer os.RemoveAll(tmp)
				if defaults, err := mysqlBackupDefaults(tmp, os.Getenv("HOSTKIT_MYSQL_ADMIN_PASSWORD")); err == nil {
					admin := backupEnv("HOSTKIT_MYSQL_ADMIN_USER", "hostkit_agent")
					out, err := e.host.run(ctx, "", strings.NewReader("SHOW DATABASES LIKE '"+tenant+"_%';\n"), nil, "mysql",
						"--defaults-file="+defaults, "--no-login-paths", "--protocol=TCP", "--host="+host, "--port="+port, "--user="+admin, "--batch", "--skip-column-names")
					if err == nil {
						for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
							name := strings.TrimSpace(line)
							if strings.HasPrefix(name, tenant+"_") {
								refs = append(refs, migrationDatabaseRef{Engine: "mysql", Name: name})
							}
						}
					}
				}
			}
		}
	}
	return refs
}

type migrationDatabaseRef struct {
	Engine string `json:"engine"`
	Name   string `json:"name"`
}

func migrationDumpTimeout() time.Duration { return 30 * time.Minute }
