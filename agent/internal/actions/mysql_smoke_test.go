package actions

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
)

func TestMySQL84Smoke(t *testing.T) {
	if os.Getenv("HOSTKIT_TEST_MYSQL_84") != "1" {
		t.Skip("requires disposable MySQL 8.4 and the Linux client")
	}
	t.Setenv("HOSTKIT_MYSQL_REMOTE_ENABLED", "1")
	e := NewExecutor(NewRegistry(), t.TempDir(), nil)
	const tenant = "t0000000098765432"
	const db = tenant + "_smoke"
	const user = tenant + "_app"
	run := func(action string, input map[string]any) string {
		t.Helper()
		raw, _ := json.Marshal(input)
		out, err := e.Execute(action, tenant, raw)
		if err != nil {
			t.Fatalf("%s: %v", action, err)
		}
		return out
	}
	dbInput := map[string]any{"db_name": db}
	userInput := map[string]any{"username": user, "password": "local-smoke-password", "remote_cidrs": []string{"198.51.100.8"}}
	run("mysql_create_database", dbInput)
	t.Cleanup(func() { run("mysql_drop_database", dbInput) })
	run("mysql_create_user", userInput)
	t.Cleanup(func() { run("mysql_drop_user", userInput) })
	run("mysql_set_remote", map[string]any{"username": user, "password": "remote-smoke-password", "remote_cidrs": []string{"198.51.100.0/24"}})
	run("mysql_grant", map[string]any{"db_name": db, "username": user, "privilege": "ALL"})
	run("mysql_database_usage", dbInput)
	run("mysql_apply_quota", map[string]any{"db_name": db, "over_quota": true})
	query := "SELECT Insert_priv, Update_priv, Create_priv, Alter_priv FROM mysql.db WHERE User='" + user + "' AND Host='198.51.100.0/24';"
	out, err := e.mysqlExec(query)
	if err != nil || strings.TrimSpace(out) != "N\tN\tN\tN" {
		t.Fatalf("unexpected locked MySQL grants (%v): %s", err, out)
	}
	run("mysql_apply_quota", map[string]any{"db_name": db, "over_quota": false,
		"grants": []map[string]string{{"username": user, "privilege": "ALL"}}})
	out, err = e.mysqlExec(query)
	if err != nil || strings.TrimSpace(out) != "Y\tY\tY\tY" {
		t.Fatalf("unexpected restored MySQL grants (%v): %s", err, out)
	}
}
