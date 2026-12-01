package actions

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestMySQLIdentifiers(t *testing.T) {
	for _, name := range []string{"", "a`b", "a;b", "a--b", "a/*b", "a\x00b", "a\nb", "a@b", "é", "A", strings.Repeat("a", 65)} {
		if err := validateDBName(name); err == nil {
			t.Errorf("accepted database %q", name)
		}
		if _, err := mysqlAccount(name); err == nil {
			t.Errorf("accepted account %q", name)
		}
	}
	if err := validateDBName(strings.Repeat("a", 64)); err != nil {
		t.Fatal(err)
	}
	if _, err := mysqlAccount(strings.Repeat("a", 33)); err == nil {
		t.Fatal("accepted 33-byte username")
	}
	if got, err := mysqlAccount("tenant_123"); err != nil || got != "`tenant_123`@`%`" {
		t.Fatalf("account = %q, err = %v", got, err)
	}
}

func TestMySQLCreateUserSQL(t *testing.T) {
	for _, tc := range []struct {
		name, password, escaped string
	}{
		{"quote and backslash", "pass\\'word", `pass\\''word`},
		{"punctuation", "pass';--#/*word", `pass'';--#/*word`},
		{"controls", "pass\x00\n\r\x1aword", `pass\0\n\r\Zword`},
		{"unicode", "päss🔒word", "päss🔒word"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := mysqlCreateUserSQL("tenant_user", tc.password)
			want := "SET SESSION sql_mode = '';\nCREATE USER IF NOT EXISTS `tenant_user`@`%` IDENTIFIED BY '" + tc.escaped + "';\n"
			if err != nil || got != want {
				t.Fatalf("SQL = %q, want %q, err = %v", got, want, err)
			}
		})
	}
	for _, password := range []string{"short", "password\x07", "password\x7f", "password\xff"} {
		if _, err := mysqlCreateUserSQL("tenant_user", password); err == nil {
			t.Errorf("accepted invalid password %q", password)
		}
	}
}

func TestMySQLActionsUseStdinAndEnvironment(t *testing.T) {
	dir := t.TempDir()
	script := `#!/bin/sh
[ "$MYSQL_PWD" = "root-secret" ] || exit 1
for arg do
  case "$arg" in
    *root-secret*|*user-password*) exit 1 ;;
  esac
done
/bin/cat > "$HOSTKIT_TEST_SQL"
`
	if err := os.WriteFile(filepath.Join(dir, "mysql"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	capture := filepath.Join(dir, "stdin")
	t.Setenv("PATH", dir)
	t.Setenv("HOSTKIT_TEST_SQL", capture)
	t.Setenv("MYSQL_ROOT_PASSWORD", "root-secret")
	t.Setenv("MYSQL_PWD", "old-secret")

	executor := NewExecutor(NewRegistry(), dir, nil)
	for _, tc := range []struct{ action, payload, want string }{
		{ActionMysqlCreateDatabase, `{"db_name":"tenant_db"}`, "CREATE DATABASE IF NOT EXISTS `tenant_db` CHARACTER SET utf8mb4 COLLATE utf8mb4_unicode_ci;"},
		{ActionMysqlDropDatabase, `{"db_name":"tenant_db"}`, "DROP DATABASE IF EXISTS `tenant_db`;"},
		{ActionMysqlCreateUser, `{"username":"tenant_user","password":"user-password"}`, "SET SESSION sql_mode = '';\nCREATE USER IF NOT EXISTS `tenant_user`@`%` IDENTIFIED BY 'user-password';\n"},
		{ActionMysqlDropUser, `{"username":"tenant_user"}`, "DROP USER IF EXISTS `tenant_user`@`%`;"},
		{ActionMysqlGrant, `{"db_name":"tenant_db","username":"tenant_user","privilege":"select"}`, "GRANT SELECT ON `tenant\\_db`.* TO `tenant_user`@`%`; FLUSH PRIVILEGES;"},
		{ActionMysqlRevoke, `{"db_name":"tenant_db","username":"tenant_user"}`, "REVOKE ALL ON `tenant\\_db`.* FROM `tenant_user`@`%`; FLUSH PRIVILEGES;"},
	} {
		t.Run(tc.action, func(t *testing.T) {
			if _, err := executor.Execute(tc.action, "tenant", json.RawMessage(tc.payload)); err != nil {
				t.Fatal(err)
			}
			got, err := os.ReadFile(capture)
			if err != nil || string(got) != tc.want {
				t.Fatalf("stdin = %q, want %q, err = %v", got, tc.want, err)
			}
		})
	}
}

func TestMySQLActionsRejectInvalidInputs(t *testing.T) {
	executor := NewExecutor(NewRegistry(), t.TempDir(), nil)
	t.Setenv("MYSQL_ROOT_PASSWORD", "")
	for _, tc := range []struct{ action, payload, errorText string }{
		{ActionMysqlCreateDatabase, `{"db_name":"tenant_bad` + "`" + `name"}`, "database name"},
		{ActionMysqlDropDatabase, `{"db_name":"tenant_bad;name"}`, "database name"},
		{ActionMysqlCreateUser, `{"username":"tenant_bad@host","password":"valid-password"}`, "username"},
		{ActionMysqlDropUser, `{"username":"tenant_bad\nuser"}`, "username"},
		{ActionMysqlGrant, `{"db_name":"tenant_db","username":"tenant_user","privilege":"SELECT;--"}`, "privilege"},
		{ActionMysqlRevoke, `{"db_name":"tenant_db","username":"tenant_user","privilege":"SELECT/*"}`, "privilege"},
	} {
		t.Run(tc.action, func(t *testing.T) {
			if _, err := executor.Execute(tc.action, "tenant", json.RawMessage(tc.payload)); err == nil || !strings.Contains(err.Error(), tc.errorText) {
				t.Fatalf("expected %s validation error, got %v", tc.errorText, err)
			}
		})
	}
}
