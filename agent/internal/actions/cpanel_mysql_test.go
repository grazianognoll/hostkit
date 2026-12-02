package actions

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

func TestCPanelMySQLRestoreUsesRestrictedConnection(t *testing.T) {
	const tenant = "t0123456789abcdef"
	const foreign = "t1123456789abcdef"
	const archive = "import-ABCDEFGHIJKLMNOPQRSTUVWXYZ"
	const database = tenant + "_wp"
	t.Setenv("HOSTKIT_HOST_MODE", "systemd")
	t.Setenv("HOSTKIT_MYSQL_ADMIN_PASSWORD", "admin-secret")
	t.Setenv("HOSTKIT_DB_ALLOW_UNVERIFIED_TLS", "1")
	t.Setenv("HOSTKIT_MYSQL_ADMIN_CA", "")
	spool, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(spool, 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOSTKIT_CPANEL_DELIVERY_ROOT", spool)
	t.Setenv("HOSTKIT_CPANEL_DELIVERY_UID", strconv.Itoa(os.Geteuid()))
	delivery := filepath.Join(spool, tenant, archive, "mysql")
	if err := os.MkdirAll(delivery, 0700); err != nil {
		t.Fatal(err)
	}
	clients := t.TempDir()
	if err := os.Mkdir(filepath.Join(clients, tenant), 0755); err != nil {
		t.Fatal(err)
	}
	ex := NewExecutor(NewRegistry(), clients, nil)
	var dumpRuns, drops int
	ex.host = fakeHost(func(_ context.Context, _ string, stdin io.Reader, env []string, name string, args ...string) ([]byte, error) {
		raw, err := io.ReadAll(stdin)
		if err != nil {
			return nil, err
		}
		sql := string(raw)
		if name != "mysql" || slices.Contains(args, "admin-secret") {
			t.Fatal("unexpected command or secret in argv")
		}
		switch {
		case strings.Contains(sql, "@@mandatory_roles"):
			return []byte("1\n"), nil
		case strings.Contains(sql, "mysql.tables_priv"):
			return []byte("0\n"), nil
		case strings.HasPrefix(sql, "CREATE DATABASE "):
			if !strings.Contains(sql, "`"+database+"`") || strings.Contains(sql, "IF NOT EXISTS") {
				t.Fatal("restore must create a fresh remapped database")
			}
		case strings.HasPrefix(sql, "GRANT SELECT, "):
			if !strings.Contains(sql, "ON `"+mysqlGrantDatabase(database)+"`.*") ||
				strings.Contains(sql, "WITH GRANT OPTION") || strings.Contains(sql, "FILE") ||
				strings.Contains(sql, "TRIGGER") || strings.Contains(sql, "EVENT") || strings.Contains(sql, "ROUTINE") {
				t.Fatal("staging credentials have excessive privileges")
			}
		case strings.HasPrefix(sql, "DROP USER "):
			drops++
		case strings.Contains(sql, "information_schema.TABLES"):
			return []byte("0\n"), nil
		case strings.HasPrefix(sql, "CREATE USER "):
		default:
			dumpRuns++
			if !slices.Equal(env, []string{"MYSQL_PWD"}) || args[len(args)-1] != database ||
				!slices.Contains(args, "--binary-mode") || !slices.Contains(args, "--local-infile=0") ||
				!strings.HasPrefix(args[0], "--defaults-file=") || slices.Contains(args, "--user=hostkit_agent") {
				t.Fatal("dump did not use the isolated restore connection")
			}
			info, err := os.Stat(strings.TrimPrefix(args[0], "--defaults-file="))
			if err != nil || info.Mode().Perm() != 0600 {
				t.Fatal("invalid private defaults file")
			}
			if strings.HasPrefix(sql, "GRANT FILE") {
				return nil, errors.New("access denied")
			}
		}
		return nil, nil
	})
	run := func(source, target string) error {
		t.Helper()
		raw, err := json.Marshal(map[string]any{
			"tenant_linux_user": tenant, "import_id": archive, "unix_uid": 36000,
			"source": source, "db_name": target,
		})
		if err != nil {
			t.Fatal(err)
		}
		_, err = ex.ExecuteContext(t.Context(), ActionCPanelImportMySQL, tenant, raw)
		return err
	}
	if err := run("wp", foreign+"_wp"); !errors.Is(err, ErrScope) {
		t.Fatal("accepted foreign database")
	}
	if err := run("../../wp", database); !errors.Is(err, ErrScope) {
		t.Fatal("accepted traversal in source")
	}
	write := func(sql string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(delivery, "wp.sql"), []byte(sql), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write("GRANT FILE ON *.* TO CURRENT_USER;")
	for range 2 {
		if err := run("wp", database); err == nil {
			t.Fatal("unsafe SQL restore succeeded")
		}
	}
	if dumpRuns != 1 || drops != 1 {
		t.Fatal("ambiguous import replayed or retained temporary credentials")
	}
}
