package actions

import (
	"context"
	"encoding/json"
	"io"
	"strings"
	"testing"
)

func TestMySQLRemoteHosts(t *testing.T) {
	t.Setenv("HOSTKIT_MYSQL_REMOTE_ENABLED", "0")
	if _, err := mysqlRemoteHosts([]string{"198.51.100.8"}); err == nil {
		t.Fatal("remote enabled without operator opt-in")
	}
	t.Setenv("HOSTKIT_MYSQL_REMOTE_ENABLED", "1")
	valid, err := mysqlRemoteHosts([]string{"198.51.100.8/32", "203.0.113.0/24"})
	if err != nil || strings.Join(valid, ",") != "198.51.100.8,203.0.113.0/24" {
		t.Fatalf("hosts %v: %v", valid, err)
	}
	for _, entries := range [][]string{
		{"localhost"}, {"%"}, {"192.0.2.0/0"}, {"203.0.113.8/24"}, {"172.30.0.1"},
		{"172.0.0.0/8"}, {"127.0.0.1"}, {"169.254.0.2"}, {"2001:db8::1/64"},
		{"198.51.100.8", "198.51.100.8/32"}, {"198.51.100.8`@'%'"},
		make([]string, 17),
	} {
		if _, err := mysqlRemoteHosts(entries); err == nil {
			t.Errorf("accepted %#v", entries)
		}
	}
}

func TestMySQLRemoteAndQuotaFakeHost(t *testing.T) {
	t.Setenv("HOSTKIT_MYSQL_REMOTE_ENABLED", "1")
	t.Setenv("HOSTKIT_DB_ALLOW_UNVERIFIED_TLS", "1")
	t.Setenv("HOSTKIT_MYSQL_ADMIN_PASSWORD", "admin-fake")
	e := NewExecutor(NewRegistry(), t.TempDir(), nil)
	const tenant = "t0000000000000001"
	const user = tenant + "_app"
	var sql []string
	e.host = fakeHost(func(_ context.Context, _ string, stdin io.Reader, _ []string, _ string, _ ...string) ([]byte, error) {
		raw, err := io.ReadAll(stdin)
		if err != nil {
			return nil, err
		}
		query := string(raw)
		sql = append(sql, query)
		switch {
		case strings.Contains(query, "FROM mysql.db"):
			return []byte(user + "\t198.51.100.7\n"), nil
		case strings.Contains(query, "FROM mysql.user"):
			return []byte("localhost\n172.30.%\n198.51.100.7\n"), nil
		}
		return nil, nil
	})
	if _, err := e.Execute("mysql_set_remote", tenant, json.RawMessage(`{"username":"`+user+`","remote_cidrs":["198.51.100.8"],"password":"good-password","grants":[{"db_name":"t0000000000000002_db","privilege":"ALL"}]}`)); err == nil {
		t.Fatal("accepted cross-tenant remote grant")
	}
	if len(sql) != 0 {
		t.Fatal("invalid remote grant reached host")
	}
	run := func(action, input string) {
		t.Helper()
		if _, err := e.Execute(action, tenant, json.RawMessage(input)); err != nil {
			t.Fatal(err)
		}
	}
	run("mysql_create_user", `{"username":"`+user+`","password":"safe-password","remote_cidrs":["198.51.100.7"]}`)
	if !strings.Contains(sql[0], "`@`198.51.100.7` IDENTIFIED BY 'safe-password' REQUIRE SSL") {
		t.Fatal("remote account missing TLS restriction")
	}
	run("mysql_apply_quota", `{"db_name":"`+tenant+`_db","over_quota":true}`)
	if !strings.Contains(strings.Join(sql, "\n"), "REVOKE IF EXISTS INSERT, UPDATE, CREATE, ALTER") {
		t.Fatal("live remote account was not restricted")
	}
	run("mysql_grant", `{"db_name":"`+tenant+`_db","username":"`+user+`","privilege":"ALL","over_quota":true}`)
	if !strings.HasPrefix(sql[len(sql)-1], "GRANT SELECT, DELETE") {
		t.Fatal("new grant would bypass quota restriction")
	}
	run("mysql_set_remote", `{"username":"`+user+`","remote_cidrs":[]}`)
	if !strings.Contains(sql[len(sql)-1], "DROP USER IF EXISTS `"+user+"`@`198.51.100.7`") {
		t.Fatal("remote access remained after allowlist removal")
	}
}
