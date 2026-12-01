package actions

import (
	"context"
	"encoding/json"
	"io"
	"slices"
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
	t.Setenv("MYSQL_ROOT_PASSWORD", "root-secret")
	executor := NewExecutor(NewRegistry(), t.TempDir(), nil)
	var captured string
	executor.host = fakeHost(func(_ context.Context, _ string, input io.Reader, env []string, name string, args ...string) ([]byte, error) {
		if name != "mysql" || !slices.Contains(env, "MYSQL_PWD=root-secret") || strings.Contains(strings.Join(args, " "), "secret") || strings.Contains(strings.Join(args, " "), "user-password") {
			t.Fatal("MySQL credentials were not passed through the approved channels")
		}
		raw, err := io.ReadAll(input)
		captured = string(raw)
		return nil, err
	})
	for _, tc := range []struct{ action, payload, want string }{
		{ActionMysqlCreateDatabase, `{"db_name":"t0000000000000001_db"}`, "CREATE DATABASE IF NOT EXISTS `t0000000000000001_db` CHARACTER SET utf8mb4 COLLATE utf8mb4_unicode_ci;"},
		{ActionMysqlDropDatabase, `{"db_name":"t0000000000000001_db"}`, "DROP DATABASE IF EXISTS `t0000000000000001_db`;"},
		{ActionMysqlCreateUser, `{"username":"t0000000000000001_user","password":"user-password"}`, "SET SESSION sql_mode = '';\nCREATE USER IF NOT EXISTS `t0000000000000001_user`@`%` IDENTIFIED BY 'user-password';\n"},
		{ActionMysqlDropUser, `{"username":"t0000000000000001_user"}`, "DROP USER IF EXISTS `t0000000000000001_user`@`%`;"},
		{ActionMysqlGrant, `{"db_name":"t0000000000000001_db","username":"t0000000000000001_user","privilege":"select"}`, "GRANT SELECT ON `t0000000000000001\\_db`.* TO `t0000000000000001_user`@`%`; FLUSH PRIVILEGES;"},
		{ActionMysqlRevoke, `{"db_name":"t0000000000000001_db","username":"t0000000000000001_user"}`, "REVOKE ALL ON `t0000000000000001\\_db`.* FROM `t0000000000000001_user`@`%`; FLUSH PRIVILEGES;"},
	} {
		t.Run(tc.action, func(t *testing.T) {
			if _, err := executor.Execute(tc.action, "t0000000000000001", json.RawMessage(tc.payload)); err != nil {
				t.Fatal(err)
			}
			if captured != tc.want {
				t.Fatalf("stdin = %q, want %q", captured, tc.want)
			}
		})
	}
}

func TestMySQLActionsRejectInvalidInputs(t *testing.T) {
	executor := NewExecutor(NewRegistry(), t.TempDir(), nil)
	t.Setenv("MYSQL_ROOT_PASSWORD", "")
	for _, tc := range []struct{ action, payload, errorText string }{
		{ActionMysqlCreateDatabase, `{"db_name":"t0000000000000001_bad` + "`" + `name"}`, "database name"},
		{ActionMysqlDropDatabase, `{"db_name":"t0000000000000001_bad;name"}`, "database name"},
		{ActionMysqlCreateUser, `{"username":"t0000000000000001_bad@host","password":"valid-password"}`, "username"},
		{ActionMysqlDropUser, `{"username":"t0000000000000001_bad\nuser"}`, "username"},
		{ActionMysqlGrant, `{"db_name":"t0000000000000001_db","username":"t0000000000000001_user","privilege":"SELECT;--"}`, "privilege"},
		{ActionMysqlRevoke, `{"db_name":"t0000000000000001_db","username":"t0000000000000001_user","privilege":"SELECT/*"}`, "privilege"},
	} {
		t.Run(tc.action, func(t *testing.T) {
			if _, err := executor.Execute(tc.action, "t0000000000000001", json.RawMessage(tc.payload)); err == nil || !strings.Contains(err.Error(), tc.errorText) {
				t.Fatalf("expected %s validation error, got %v", tc.errorText, err)
			}
		})
	}
}
