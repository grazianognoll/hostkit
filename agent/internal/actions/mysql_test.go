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
	if got, err := mysqlAccount("tenant_123"); err != nil || got != "`tenant_123`@`172.30.%`, `tenant_123`@`localhost`" {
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
			want := "SET SESSION sql_mode = '';\nCREATE USER IF NOT EXISTS `tenant_user`@`172.30.%` IDENTIFIED BY '" + tc.escaped + "', `tenant_user`@`localhost` IDENTIFIED BY '" + tc.escaped + "';\n"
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
	t.Setenv("HOSTKIT_DB_ALLOW_UNVERIFIED_TLS", "1")
	t.Setenv("HOSTKIT_MYSQL_ADMIN_PASSWORD", "root-secret")
	executor := NewExecutor(NewRegistry(), t.TempDir(), nil)
	var captured string
	executor.host = fakeHost(func(_ context.Context, _ string, input io.Reader, env []string, name string, args ...string) ([]byte, error) {
		if name != "mysql" || !slices.Contains(args, "--user=hostkit_agent") || !slices.Contains(args, "--ssl-mode=REQUIRED") || !slices.Contains(env, "MYSQL_PWD=root-secret") || strings.Contains(strings.Join(args, " "), "secret") || strings.Contains(strings.Join(args, " "), "user-password") {
			t.Fatal("MySQL credentials were not passed through the approved channels")
		}
		raw, err := io.ReadAll(input)
		captured = string(raw)
		return nil, err
	})
	for _, tc := range []struct{ action, payload, want string }{
		{ActionMysqlCreateDatabase, `{"db_name":"t0000000000000001_db"}`, "CREATE DATABASE IF NOT EXISTS `t0000000000000001_db` CHARACTER SET utf8mb4 COLLATE utf8mb4_unicode_ci;"},
		{ActionMysqlDropDatabase, `{"db_name":"t0000000000000001_db"}`, "DROP DATABASE IF EXISTS `t0000000000000001_db`;"},
		{ActionMysqlCreateUser, `{"username":"t0000000000000001_user","password":"user-password"}`, "SET SESSION sql_mode = '';\nCREATE USER IF NOT EXISTS `t0000000000000001_user`@`172.30.%` IDENTIFIED BY 'user-password', `t0000000000000001_user`@`localhost` IDENTIFIED BY 'user-password';\n"},
		{ActionMysqlDropUser, `{"username":"t0000000000000001_user"}`, "DROP USER IF EXISTS `t0000000000000001_user`@`172.30.%`, `t0000000000000001_user`@`localhost`;"},
		{ActionMysqlGrant, `{"db_name":"t0000000000000001_db","username":"t0000000000000001_user","privilege":"select"}`, "GRANT SELECT ON `t0000000000000001\\_db`.* TO `t0000000000000001_user`@`172.30.%`, `t0000000000000001_user`@`localhost`;"},
		{ActionMysqlRevoke, `{"db_name":"t0000000000000001_db","username":"t0000000000000001_user"}`, "REVOKE IF EXISTS ALL ON `t0000000000000001\\_db`.* FROM `t0000000000000001_user`@`172.30.%`, `t0000000000000001_user`@`localhost` IGNORE UNKNOWN USER;"},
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
	t.Setenv("HOSTKIT_DB_ALLOW_UNVERIFIED_TLS", "1")
	t.Setenv("HOSTKIT_MYSQL_ADMIN_PASSWORD", "")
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

func TestMySQLNetworkHost(t *testing.T) {
	for _, host := range []string{"172.30.%", "172.16.12.%", "192.168.5.%", "10.23.%"} {
		if !validMySQLNetworkHost(host) {
			t.Errorf("rejected internal host %q", host)
		}
	}
	for _, host := range []string{"%", "localhost", "172.%", "172.32.%", "8.8.%", "10.001.%", "10.256.%", "10.1._", "10.1.%\n", "10.1.%`", "10.1.2.3.%"} {
		if validMySQLNetworkHost(host) {
			t.Errorf("accepted invalid internal host %q", host)
		}
	}
	t.Setenv("HOSTKIT_MYSQL_INTERNAL_HOST", "%")
	if _, err := mysqlCreateUserSQL("tenant_user", "test-password"); err == nil {
		t.Fatal("created SQL for a wildcard-only account")
	}
}

func TestRecreateMySQLUserCreatesOnlyTheReservedLockedHost(t *testing.T) {
	t.Setenv("HOSTKIT_DB_ALLOW_UNVERIFIED_TLS", "1")
	t.Setenv("HOSTKIT_MYSQL_ADMIN_PASSWORD", "root-secret")
	t.Setenv("HOSTKIT_MYSQL_REMOTE_ENABLED", "1")
	e := NewExecutor(NewRegistry(), t.TempDir(), nil)
	calls := 0
	e.host = fakeHost(func(_ context.Context, _ string, stdin io.Reader, _ []string, name string, args ...string) ([]byte, error) {
		calls++
		sql, err := io.ReadAll(stdin)
		want := "SET SESSION sql_mode = '';\nCREATE USER `" + isolationTenant + "_login`@`203.0.113.5` IDENTIFIED BY 'new-password' REQUIRE SSL ACCOUNT LOCK;"
		if string(sql) != want || name != "mysql" || strings.Contains(strings.Join(args, " "), "new-password") {
			t.Fatalf("unexpected SQL or secret transport: %s", sql)
		}
		return nil, err
	})
	for _, tc := range []struct {
		username, host string
		valid          bool
	}{
		{isolationTenant + "_login", "%", false},
		{isolationTenant + "_login", "203.0.113.6", false},
		{isolationTenant + "_login", "203.0.113.5`;", false},
		{"t0000000000000002_login", "203.0.113.5", false},
		{isolationTenant + "_login", "203.0.113.5", true},
	} {
		input, _ := json.Marshal(map[string]any{"username": tc.username, "recreate_host": tc.host, "recreate_only": true, "password": "new-password", "remote_cidrs": []string{"203.0.113.5/32"}})
		_, err := e.Execute(ActionMysqlCreateUser, isolationTenant, input)
		if (err == nil) != tc.valid {
			t.Errorf("host %q, username %q: %v", tc.host, tc.username, err)
		}
	}
	if calls != 1 {
		t.Fatalf("CLI calls: %d", calls)
	}
}

func TestRecreateMySQLDatabaseRefusesResidualACLs(t *testing.T) {
	t.Setenv("HOSTKIT_DB_ALLOW_UNVERIFIED_TLS", "1")
	t.Setenv("HOSTKIT_MYSQL_ADMIN_PASSWORD", "root-secret")
	e := NewExecutor(NewRegistry(), t.TempDir(), nil)
	name := isolationTenant + "_db"
	creates := 0
	found := "1"
	e.host = fakeHost(func(_ context.Context, _ string, stdin io.Reader, _ []string, _ string, _ ...string) ([]byte, error) {
		sql, err := io.ReadAll(stdin)
		switch string(sql) {
		case "SELECT EXISTS(SELECT 1 FROM mysql.db WHERE BINARY '" + name + "' LIKE BINARY Db);":
			return []byte(found + "\n"), err
		case "CREATE DATABASE `" + name + "` CHARACTER SET utf8mb4 COLLATE utf8mb4_unicode_ci;":
			creates++
			return nil, err
		default:
			t.Fatalf("unexpected SQL: %s", sql)
			return nil, err
		}
	})
	input, _ := json.Marshal(map[string]any{"db_name": name, "recreate_only": true})
	if _, err := e.Execute(ActionMysqlCreateDatabase, isolationTenant, input); err == nil || creates != 0 {
		t.Fatalf("residual grants reactivated: %v", err)
	}
	found = "0"
	if _, err := e.Execute(ActionMysqlCreateDatabase, isolationTenant, input); err != nil || creates != 1 {
		t.Fatalf("clean database was not created: %v", err)
	}
}
