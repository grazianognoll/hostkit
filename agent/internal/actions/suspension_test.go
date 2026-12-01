package actions

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/emanuele/hostkit/agent/internal/mailcow"
)

func TestSuspendTenantServicesAndRestore(t *testing.T) {
	root := t.TempDir()
	home := filepath.Join(root, isolationTenant)
	if err := os.Mkdir(home, 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOSTKIT_DB_ALLOW_UNVERIFIED_TLS", "1")
	t.Setenv("HOSTKIT_MYSQL_ADMIN_PASSWORD", "test-db-secret")
	var mailMu sync.Mutex
	mailCalls := map[string][]int{}
	mail := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/get/domain/example.test" {
			_ = json.NewEncoder(w).Encode(map[string]any{"domain_name": "example.test", "description": inventoryDomainMarker(isolationTenant, 1)})
			return
		}

		var body struct {
			Items []string
			Attr  map[string]int
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil || len(body.Items) != 1 {
			t.Errorf("invalid edit: %v", err)
			w.WriteHeader(400)
			return
		}
		mailMu.Lock()
		mailCalls[body.Items[0]] = append(mailCalls[body.Items[0]], body.Attr["active"])
		mailMu.Unlock()
		_, _ = io.WriteString(w, `[{"type":"success"}]`)
	}))
	defer mail.Close()
	client := mailcow.NewClient(mail.URL, "token")
	id := strings.Repeat("a", 64)
	user := isolationTenant + "_db"
	priorLocked := isolationTenant + "_locked"
	var stopped, started, locked, unlocked, killed bool
	var quitOnce = true
	var policy = "unless-stopped"
	host := fakeHost(func(_ context.Context, _ string, input io.Reader, _ []string, name string, args ...string) ([]byte, error) {
		switch name {
		case "getent":
			if args[0] != "--" {
				t.Fatalf("invalid getent invocation: %v", args)
			}
			args = args[1:]
			if args[1] != isolationTenant {
				t.Fatalf("looked up foreign account: %v", args)
			}
			if args[0] == "shadow" {
				return fmt.Appendf(nil, "%s:some-hash:20000:0:99999:7:::\n", isolationTenant), nil
			}
			return fmt.Appendf(nil, "%s:x:20000:20000::%s:%s\n", isolationTenant, home, tenantShell), nil
		case "usermod":
			joined := strings.Join(args, " ")
			if !strings.HasSuffix(joined, "-- "+isolationTenant) {
				t.Fatalf("cross-tenant usermod: %v", args)
			}
			locked = locked || strings.Contains(joined, "--lock --expiredate 1970-01-02")
			unlocked = unlocked || strings.Contains(joined, "--expiredate -1 --unlock")
		case "pkill":
			if strings.Join(args, " ") != "-KILL -u 20000" {
				t.Fatalf("bad SSH termination scope: %v", args)
			}
			return nil, commandError{"pkill", 1}
		case "docker":
			switch args[0] {
			case "ps":
				joined := strings.Join(args, " ")
				if !strings.Contains(joined, "label=com.docker.compose.project="+isolationTenant+" ") {
					t.Fatalf("Docker listing lacks tenant filter: %v", args)
				}
				if args[1] == "-a" {
					return json.Marshal(home)
				}
				if !strings.Contains(joined, "working_dir="+home+" ") {
					t.Fatalf("Docker listing lacks directory filter: %v", args)
				}
				return []byte(id), nil
			case "inspect":
				if args[len(args)-1] != id {
					t.Fatal("foreign Docker inspection")
				}
				return []byte(`true {"Name":"unless-stopped","MaximumRetryCount":0}`), nil
			case "stop", "start", "update":
				if args[len(args)-2] != "--" || args[len(args)-1] != id {
					t.Fatalf("foreign Docker mutation: %v", args)
				}
				switch args[0] {
				case "stop":
					stopped = true
				case "start":
					started = true
				case "update":
					policy = strings.TrimPrefix(args[1], "--restart=")
				}
			default:
				t.Fatalf("unexpected Docker command: %v", args)
			}
		case "mysql":
			raw, err := io.ReadAll(input)
			if err != nil {
				t.Fatal(err)
			}
			sql := string(raw)
			switch {
			case strings.HasPrefix(sql, "SELECT User"):
				if !strings.Contains(sql, "= '"+isolationTenant+"_'") {
					t.Fatalf("unscoped account inventory: %s", sql)
				}
				if quitOnce {
					quitOnce = false
					return nil, fmt.Errorf("temporary DB outage")
				}
				lock := "N"
				if killed {
					lock = "Y"
				}
				return []byte(user + "\t%\t" + lock + "\n" + user + "\t172.30.%\t" + lock + "\n" + user + "\tlocalhost\tY\n" + priorLocked + "\t%\tY\n"), nil
			case sql == "ALTER USER `"+user+"`@`%` ACCOUNT LOCK;",
				sql == "ALTER USER `"+user+"`@`172.30.%` ACCOUNT LOCK;",
				sql == "ALTER USER `"+user+"`@`localhost` ACCOUNT LOCK;",
				sql == "ALTER USER `"+priorLocked+"`@`%` ACCOUNT LOCK;":
			case sql == "ALTER USER `"+user+"`@`%` ACCOUNT UNLOCK;",
				sql == "ALTER USER `"+user+"`@`172.30.%` ACCOUNT UNLOCK;":
			case strings.HasPrefix(sql, "SELECT ID FROM information_schema.PROCESSLIST WHERE LEFT"):
				if !strings.HasSuffix(sql, "= '"+isolationTenant+"_';") {
					t.Fatalf("unscoped session inventory: %s", sql)
				}
				return []byte("123"), nil
			case sql == "KILL CONNECTION 123;":
				killed = true
			default:
				t.Fatalf("unexpected SQL %s", sql)
			}
		default:
			t.Fatalf("unexpected host command %s", name)
		}
		return nil, nil
	})
	newExecutor := func() *Executor { e := NewExecutor(NewRegistry(), root, client); e.host = host; return e }
	execute := func(e *Executor, rev int, suspended bool) error {
		raw := fmt.Appendf(nil, `{"tenant_linux_user":"%s","unix_uid":20000,"job_id":%d,"suspended":%t,"domains":[{"name":"example.test","domain_id":1,"active":true,"mailboxes":[{"address":"a@example.test","active":true},{"address":"disabled@example.test","active":false}]}]}`, isolationTenant, rev, suspended)
		_, err := e.Execute(ActionSetTenantSuspension, isolationTenant, raw)
		return err
	}
	first := newExecutor()
	if err := execute(first, 10, true); err == nil || !stopped || !locked || policy != "no" {
		t.Fatalf("expected partial service failure after the lock and Docker stop: %v", err)
	}
	second := newExecutor()
	if _, err := second.Execute(ActionDeployTenantStack, isolationTenant, fmt.Appendf(nil, `{"tenant_linux_user":"%s"}`, isolationTenant)); err == nil || !strings.Contains(err.Error(), "suspended") {
		t.Fatalf("deployment during suspension accepted: %v", err)
	}
	if err := execute(second, 10, true); err != nil || !killed {
		t.Fatalf("suspension retry did not converge: %v", err)
	}
	if err := execute(second, 11, false); err != nil || !unlocked || !started || policy != "unless-stopped" {
		t.Fatalf("resume did not restore services: %v", err)
	}
	if err := execute(second, 10, true); err == nil || !strings.Contains(err.Error(), "superseded") {
		t.Fatalf("stale suspension accepted: %v", err)
	}
	mailMu.Lock()
	defer mailMu.Unlock()
	for resource, want := range map[string]string{"example.test": "[0 0 1]", "a@example.test": "[0 0 1]", "disabled@example.test": "[0 0 0]"} {
		if fmt.Sprint(mailCalls[resource]) != want {
			t.Errorf("%s activation sequence: %v, want %s", resource, mailCalls[resource], want)
		}
	}
}

func TestSuspensionRejectsForeignAccountAndMailboxBeforeChangingServices(t *testing.T) {
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, isolationTenant), 0700); err != nil {
		t.Fatal(err)
	}
	e := NewExecutor(NewRegistry(), root, nil)
	e.host = fakeHost(func(context.Context, string, io.Reader, []string, string, ...string) ([]byte, error) {
		t.Fatal("invalid request reached host")
		return nil, nil
	})
	for _, input := range []string{
		`{"tenant_linux_user":"t0000000000000002","unix_uid":20000,"job_id":1,"suspended":true}`,
		`{"tenant_linux_user":"t0000000000000001","unix_uid":0,"job_id":1,"suspended":true}`,
		`{"tenant_linux_user":"t0000000000000001","unix_uid":20000,"job_id":1,"suspended":true,"domains":[{"name":"example.test","mailboxes":[{"address":"x@other.test"}]}]}`,
	} {
		if _, err := e.Execute(ActionSetTenantSuspension, isolationTenant, json.RawMessage(input)); err == nil {
			t.Errorf("accepted %s", input)
		}
	}
}

func TestMySQLSuspensionRejectsForeignAccount(t *testing.T) {
	t.Setenv("HOSTKIT_DB_ALLOW_UNVERIFIED_TLS", "1")
	t.Setenv("HOSTKIT_MYSQL_ADMIN_PASSWORD", "test-db-secret")
	executor := NewExecutor(NewRegistry(), t.TempDir(), nil)
	executor.host = fakeHost(func(_ context.Context, _ string, input io.Reader, _ []string, _ string, _ ...string) ([]byte, error) {
		sql, err := io.ReadAll(input)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.HasPrefix(string(sql), "SELECT User, Host, account_locked") {
			t.Fatalf("unexpected SQL after foreign inventory row: %s", sql)
		}
		return []byte("t0000000000000002_database\t172.30.%\tN\n"), nil
	})
	state := suspensionState{MySQLUsers: map[string]bool{}}
	err := executor.applyMySQLSuspension(context.Background(), isolationTenant, true, &state)
	if err == nil || len(state.MySQLUsers) != 0 {
		t.Fatalf("accepted foreign inventory row: %v", err)
	}
}

func TestMailSuspensionRequiresMatchingDomainMarker(t *testing.T) {
	mail := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			t.Errorf("foreign domain reached mutation: %s %s", r.Method, r.URL.Path)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"domain_name": "example.test",
			"description": inventoryDomainMarker("t0000000000000002", 7),
		})
	}))
	defer mail.Close()
	e := NewExecutor(NewRegistry(), t.TempDir(), mailcow.NewClient(mail.URL, "key"))
	var req suspensionInput
	if err := json.Unmarshal([]byte(`{"tenant_linux_user":"t0000000000000001","domains":[{"name":"example.test","domain_id":7,"active":true}]}`), &req); err != nil {
		t.Fatal(err)
	}
	if err := e.applyMailSuspension(t.Context(), req, true); err == nil {
		t.Fatal("suspension accepted a foreign Mailcow domain")
	}
}
