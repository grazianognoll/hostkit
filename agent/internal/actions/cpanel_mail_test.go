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
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/emanuele/hostkit/agent/internal/mailcow"
)

func TestCPanelDovecotHashes(t *testing.T) {
	for _, tc := range []struct{ hash, prefix string }{
		{"$6$salt$" + strings.Repeat("X", 86), "{SHA512-CRYPT}"},
		{"$1$salt$" + strings.Repeat("X", 22), "{MD5-CRYPT}"},
		{"$2y$12$" + strings.Repeat("X", 53), "{BLF-CRYPT}"},
		{"$2a$12$" + strings.Repeat("X", 53), "{BLF-CRYPT}"},
	} {
		if dovecotArchivedHash(tc.hash) != tc.prefix+tc.hash {
			t.Fatal("compatible archived hash was modified")
		}
	}
	for _, unsafe := range []string{"{PLAIN}plaintext", "!", "$2y$31$" + strings.Repeat("X", 53),
		"$6$rounds=999999999$salt$" + strings.Repeat("X", 86), "$1$salt$" + strings.Repeat("X", 21) + "|"} {
		if dovecotArchivedHash(unsafe) != "" {
			t.Fatal("unsupported or unsafe mail hash accepted")
		}
	}
}

func TestCPanelMailboxUsesOwnedDomainAndPrehashedPassword(t *testing.T) {
	const tenant = "t0123456789abcdef"
	const id = "import-ABCDEFGHIJKLMNOPQRSTUVWXYZ"
	const domain = "example.org"
	const local = tenant + "_info"
	const target = local + "@" + domain
	rawHash := "$6$salt$" + strings.Repeat("X", 86)
	t.Setenv("HOSTKIT_HOST_MODE", "systemd")
	spool, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(spool, 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOSTKIT_CPANEL_DELIVERY_ROOT", spool)
	t.Setenv("HOSTKIT_CPANEL_DELIVERY_UID", strconv.Itoa(os.Geteuid()))
	if err := os.MkdirAll(filepath.Join(spool, tenant, id, "mail"), 0700); err != nil {
		t.Fatal(err)
	}
	clients := t.TempDir()
	if err := os.Mkdir(filepath.Join(clients, tenant), 0755); err != nil {
		t.Fatal(err)
	}
	var adds atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/get/domain/" + domain:
			_ = json.NewEncoder(w).Encode(map[string]string{"domain_name": domain, "description": inventoryDomainMarker(tenant, 7)})
		case "/get/mailbox/" + target:
			fmt.Fprint(w, `{}`)
		case "/add/mailbox":
			var input mailcow.AddMailboxRequest
			if json.NewDecoder(r.Body).Decode(&input) != nil || input.Password != "{SHA512-CRYPT}"+rawHash ||
				input.Password2 != input.Password || input.LocalPart != local || input.Domain != domain {
				t.Error("mail provider did not receive the scoped address and original compatible hash")
			}
			adds.Add(1)
			fmt.Fprint(w, `[{"type":"success"}]`)
		default:
			t.Error("unexpected mail provider operation")
			w.WriteHeader(http.StatusBadRequest)
		}
	}))
	defer srv.Close()
	e := NewExecutor(NewRegistry(), clients, mailcow.NewClient(srv.URL, "key"))
	run := func(source, mapped string, domainID int) (string, error) {
		t.Helper()
		payload, err := json.Marshal(map[string]any{
			"tenant_linux_user": tenant, "import_id": id, "unix_uid": 36000,
			"domain": domain, "domain_id": domainID, "local_part": mapped, "mailbox_id": 4,
			"source": source, "hash": rawHash, "quota_mb": 32,
		})
		if err != nil {
			t.Fatal(err)
		}
		return e.ExecuteContext(t.Context(), ActionCPanelImportMailbox, tenant, payload)
	}
	for _, source := range []string{"@example.org", "../info@example.org", "info@foreign.example"} {
		if _, err := run(source, local, 7); err == nil {
			t.Fatal("unsafe source accepted")
		}
	}
	if _, err := run("info@"+domain, "foreign_info", 7); err == nil {
		t.Fatal("unscoped local part accepted")
	}
	if _, err := run("info@"+domain, local, 8); err == nil {
		t.Fatal("foreign domain reservation accepted")
	}
	for range 2 {
		if result, err := run("info@"+domain, local, 7); err != nil || result != "complete" {
			t.Fatalf("mailbox step failed: %v", err)
		}
	}
	if adds.Load() != 1 {
		t.Fatal("mailbox was provisioned more than once")
	}
}

func TestCPanelDMSWritesArchiveHashWithoutPassingItToCommands(t *testing.T) {
	d, ctx := testDMS(t)
	const domain = "tenant.example"
	const local = "t0000000000000001_sample"
	hash := dovecotArchivedHash("$1$salt$" + strings.Repeat("X", 22))
	provisionDMSDomain(t, d, ctx, domain)
	d.host = dmsTestHost{runCommand: func(_ context.Context, in io.Reader, name string, args ...string) ([]byte, error) {
		if name != "docker" || in != nil || strings.Contains(strings.Join(args, " "), hash) {
			t.Fatal("unexpected invocation or archived hash in argv")
		}
		if args[0] == "inspect" {
			return dmsTestMounts(d)
		}
		if strings.Contains(strings.Join(args, " "), "setup quota set") {
			return nil, os.WriteFile(filepath.Join(d.config, dmsQuotas), []byte(args[6]+":"+args[7]+"\n"), 0600)
		}
		t.Fatal("unexpected DMS operation")
		return nil, nil
	}}
	request := mailcow.AddMailboxRequest{Domain: domain, LocalPart: local, Quota: 32, Active: 1}
	for range 2 {
		if err := d.addMailbox(ctx, request, domain, hash); err != nil {
			t.Fatal(err)
		}
	}
	data, err := os.ReadFile(filepath.Join(d.config, dmsAccounts))
	if err != nil || string(data) != local+"@"+domain+"|"+hash+"\n" {
		t.Fatal("DMS did not retain the exact compatible hash")
	}
}
