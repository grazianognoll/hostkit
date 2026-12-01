package actions

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/emanuele/hostkit/agent/internal/mailcow"
)

const testDMSTenant = "t0000000000000001"

func trustedTestBackupDir(t *testing.T) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if trustedBackupDir(dir) != nil {
		// Linux normally puts t.TempDir under sticky /tmp. Keep production
		// ownership checks enabled by creating the fixture under a trusted path.
		parent, err := filepath.Abs(".")
		if err != nil {
			t.Fatal(err)
		}
		if trustedBackupDir(parent) != nil {
			parent, err = os.UserHomeDir()
			if err != nil || trustedBackupDir(parent) != nil {
				t.Fatal("no trusted writable parent for backup test fixture")
			}
		}
		dir, err = os.MkdirTemp(parent, ".hostkit-backup-test-")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.RemoveAll(dir) })
	}
	return dir
}

func testDMS(t *testing.T) (*dmsBackend, context.Context) {
	t.Helper()
	dir := trustedTestBackupDir(t)
	data := filepath.Join(dir, "mail")
	if err := os.Mkdir(data, 0700); err != nil {
		t.Fatal(err)
	}
	d := &dmsBackend{container: "fixture", config: dir, data: data}
	d.host = dmsTestHost{runCommand: func(_ context.Context, _ io.Reader, name string, args ...string) ([]byte, error) {
		if name == "docker" && args[0] == "inspect" {
			return dmsTestMounts(d)
		}
		t.Fatalf("unexpected command %s %v", name, args)
		return nil, nil
	}}
	ctx := context.WithValue(context.Background(), dmsTenantKey{}, testDMSTenant)
	return d, ctx
}

func provisionDMSDomain(t *testing.T, d *dmsBackend, ctx context.Context, domain string) {
	t.Helper()
	if err := d.AddDomain(ctx, mailcow.AddDomainRequest{Domain: domain, Description: inventoryDomainMarker(testDMSTenant, 1),
		Active: 1, Quota: 50, MaxMailboxes: 10, MaxAliases: 10}); err != nil {
		t.Fatal(err)
	}
}

func TestDMSMailboxOwnershipQuotaAndSuspension(t *testing.T) {
	d, ctx := testDMS(t)
	const domain = "tenant.example"
	const address = "box+tag@tenant.example"
	const password = "secret with spaces and $(backticks)"
	provisionDMSDomain(t, d, ctx, domain)
	var calls []string
	var failQuota bool
	d.host = dmsTestHost{runCommand: func(_ context.Context, in io.Reader, name string, args ...string) ([]byte, error) {
		if name == "docker" && args[0] == "inspect" {
			return dmsTestMounts(d)
		}
		command := strings.Join(args, " ")
		if name != "docker" || in != nil || strings.Contains(command, password) || !strings.HasPrefix(command, "exec -- fixture ") {
			t.Fatalf("unexpected invocation %s %s", name, command)
		}
		calls = append(calls, command)
		switch {
		case strings.Contains(command, "setup quota set"):
			if failQuota {
				return nil, errors.New("temporary outage")
			}
			return nil, os.WriteFile(filepath.Join(d.config, dmsQuotas), []byte(args[6]+":"+args[7]+"\n"), 0600)
		case strings.HasPrefix(command, "exec -- fixture awk "):
			return []byte("ready\n"), nil
		case strings.Contains(command, "doveadm auth cache flush "+address),
			strings.Contains(command, "doveadm kick -- "+address):
			return nil, nil
		case strings.Contains(command, "setup quota del"):
			return nil, os.WriteFile(filepath.Join(d.config, dmsQuotas), nil, 0600)
		case strings.Contains(command, "doveadm -f tab quota get"):
			return []byte("Quota name\tType\tValue\tLimit\t%\nUser quota\tSTORAGE\t12\t20480\t0\nUser quota\tMESSAGE\t1\t-\t0\n"), nil
		default:
			t.Fatalf("unexpected command %s", command)
			return nil, nil
		}
	}}
	box := mailcow.AddMailboxRequest{Domain: domain, LocalPart: "box+tag", Password: password, Quota: 20, Active: 1}
	failQuota = true
	if err := d.AddMailbox(ctx, box); err == nil {
		t.Fatal("expected quota failure")
	}
	disabled, err := os.ReadFile(filepath.Join(d.config, dmsAccounts))
	if err != nil || !strings.Contains(string(disabled), "|"+dmsLockedPassword+"|userdb_quota_storage_size=20M") {
		t.Fatalf("failed provisioning enabled authentication or omitted the provisional quota: %v", err)
	}
	failQuota = false
	other := context.WithValue(ctx, dmsTenantKey{}, "t0000000000000002")
	if err := d.DeleteMailbox(other, address); !errors.Is(err, ErrScope) || len(calls) != 1 {
		t.Fatalf("foreign tenant touched pending operation: %v, %v", err, calls)
	}
	if err := d.AddMailbox(ctx, box); err != nil {
		t.Fatal(err)
	}
	accountPath := filepath.Join(d.config, dmsAccounts)
	initial, err := os.ReadFile(accountPath)
	if err != nil || !strings.HasPrefix(string(initial), address+"|{BLF-CRYPT}") || strings.Contains(string(initial), password) {
		t.Fatal("invalid password file")
	}
	to := "recipient@example.org"
	if _, err := d.AddAlias(ctx, mailcow.AddAliasRequest{Address: "forward@" + domain, GoTo: to, Active: 1}); err != nil {
		t.Fatal(err)
	}
	for _, active := range []int{0, 1} {
		if err := d.EditDomain(ctx, mailcow.EditDomainRequest{Items: []string{domain}, Attr: map[string]any{"active": active}}); err != nil {
			t.Fatal(err)
		}
		state, err := d.MailboxState(ctx, address)
		if err != nil || state.Active != (active == 1) || state.Quota != 20*1024*1024 {
			t.Fatalf("unexpected mailbox state %+v, %v", state, err)
		}
		alias, _ := os.ReadFile(filepath.Join(d.config, dmsAliases))
		account, _ := os.ReadFile(accountPath)
		if active == 0 && (len(alias) != 0 || string(account) != address+"|"+dmsLockedPassword+"\n") {
			t.Fatal("domain suspension left credentials or forwarding enabled")
		}
		if active == 1 && (string(account) != string(initial) || !strings.Contains(string(alias), to)) {
			t.Fatal("domain resume failed to restore saved configuration")
		}
	}
	usage, err := d.MailboxUsage(ctx, address)
	if err != nil || usage.Bytes != 12*1024 {
		t.Fatalf("unexpected usage %+v, %v", usage, err)
	}
	if err := os.WriteFile(accountPath, append(initial, []byte("outside@"+domain+"|{PLAIN}outside\n")...), 0600); err != nil {
		t.Fatal(err)
	}
	if err := d.DeleteMailbox(ctx, "outside@"+domain); !errors.Is(err, ErrScope) {
		t.Fatalf("unmanaged account deletion: %v", err)
	}
	if err := d.DeleteMailbox(ctx, address); err != nil {
		t.Fatal(err)
	}
	if commands := strings.Join(calls, "\n"); !strings.Contains(commands, "setup quota set "+address+" 20M") || !strings.Contains(commands, "setup quota del "+address) {
		t.Fatalf("missing quota operations: %s", commands)
	}
}

func TestDMSRejectsUnmanagedAliasesAndMalformedTargets(t *testing.T) {
	d, ctx := testDMS(t)
	provisionDMSDomain(t, d, ctx, "tenant.example")
	file := filepath.Join(d.config, dmsAliases)
	const unmanaged = "outside@tenant.example someone@remote.example\n"
	if err := os.WriteFile(file, []byte(unmanaged), 0600); err != nil {
		t.Fatal(err)
	}
	for _, request := range []mailcow.AddAliasRequest{
		{Address: "outside@tenant.example", GoTo: "another@remote.example", Active: 1},
		{Address: "outside@tenant.example", GoTo: "another@remote.example", Active: 0},
		{Address: "box@tenant.example", GoTo: "|/bin/true@remote.example", Active: 1},
		{Address: "box@tenant.example", GoTo: "ok@remote.example, bad@remote.example", Active: 1},
		{Address: "box\n@tenant.example", GoTo: "ok@remote.example", Active: 1},
		{Address: "-flag@tenant.example", GoTo: "ok@remote.example", Active: 1},
		{Address: "box@unowned.example", GoTo: "ok@remote.example", Active: 1},
	} {
		if _, err := d.AddAlias(ctx, request); err == nil {
			t.Fatalf("accepted invalid or unmanaged alias %+v", request)
		}
	}
	if err := d.DeleteDomain(ctx, "tenant.example"); err == nil {
		t.Fatal("deleted a domain containing an unmanaged alias")
	}
	if current, _ := os.ReadFile(file); string(current) != unmanaged {
		t.Fatal("unmanaged alias changed")
	}
}

type dmsTestHost struct {
	linuxHost
	runCommand func(context.Context, io.Reader, string, ...string) ([]byte, error)
}

func (h dmsTestHost) run(ctx context.Context, _ string, input io.Reader, _ []string, name string, args ...string) ([]byte, error) {
	return h.runCommand(ctx, input, name, args...)
}

func dmsTestMounts(d *dmsBackend) ([]byte, error) {
	raw, err := json.Marshal([]map[string]any{
		{"Type": "bind", "Source": d.config, "Destination": "/tmp/docker-mailserver", "RW": true},
		{"Type": "bind", "Source": d.data, "Destination": "/var/mail", "RW": true},
	})
	return append([]byte("v1 "), raw...), err
}

func TestDMSBackupOnlyIncludesManagedMailboxes(t *testing.T) {
	d, ctx := testDMS(t)
	const domain = "tenant.example"
	provisionDMSDomain(t, d, ctx, domain)
	for _, local := range []string{"managed", "unmanaged"} {
		if err := os.MkdirAll(filepath.Join(d.data, domain, local), 0700); err != nil {
			t.Fatal(err)
		}
	}
	if err := d.withDomain(ctx, domain, func(f dmsFiles, state *dmsDomain) error {
		box := dmsMailbox{Hash: "{BLF-CRYPT}test", Active: true}
		state.Boxes["managed@"+domain] = box
		stateLine := dmsAccountLine("managed@"+domain, box, true)
		if err := os.WriteFile(filepath.Join(d.config, dmsAccounts), []byte(stateLine+"\nunmanaged@"+domain+"|{BLF-CRYPT}foreign\n"), 0600); err != nil {
			return err
		}
		return f.save(domain, state)
	}); err != nil {
		t.Fatal(err)
	}
	asset := backupAsset{Kind: "mail", Name: domain, ID: 1}
	paths, err := d.backupPaths(ctx, testDMSTenant, asset)
	if err != nil || len(paths) != 1 || paths[0] != filepath.Join(domain, "managed") {
		t.Fatalf("unexpected backup paths %v: %v", paths, err)
	}
	if err := d.verifyImport(ctx, asset, []string{"unmanaged"}); !errors.Is(err, ErrScope) {
		t.Fatalf("unmanaged import: %v", err)
	}
	if err := d.verifyImport(ctx, asset, []string{"managed"}); err != nil {
		t.Fatal(err)
	}
	asset.ID++
	if _, err := d.backupPaths(ctx, testDMSTenant, asset); !errors.Is(err, ErrScope) {
		t.Fatalf("backup under a different domain reservation: %v", err)
	}
	other := context.WithValue(ctx, dmsTenantKey{}, "t0000000000000002")
	if _, err := d.backupPaths(other, "t0000000000000002", asset); !errors.Is(err, ErrScope) {
		t.Fatalf("backup under another tenant: %v", err)
	}
}

func TestDMSRejectsContainerWithDifferentConfigMount(t *testing.T) {
	d, ctx := testDMS(t)
	provisionDMSDomain(t, d, ctx, "tenant.example")
	d.host = dmsTestHost{runCommand: func(_ context.Context, _ io.Reader, _ string, _ ...string) ([]byte, error) {
		return []byte(`v1 [{"Type":"bind","Source":"/unexpected","Destination":"/tmp/docker-mailserver","RW":true}]`), nil
	}}
	if _, err := d.AddAlias(ctx, mailcow.AddAliasRequest{Address: "forward@tenant.example", GoTo: "inbox@remote.example", Active: 1}); err == nil {
		t.Fatal("mutation succeeded with a mismatched bind mount")
	}
	if _, err := os.Stat(filepath.Join(d.config, dmsAliases)); !os.IsNotExist(err) {
		t.Fatalf("unexpected alias file: %v", err)
	}
}

func TestDMSAliasSyncUsesOnlyLocalOwnershipMarkers(t *testing.T) {
	d, ctx := testDMS(t)
	provisionDMSDomain(t, d, ctx, "tenant.example")
	e := NewExecutor(NewRegistry(), t.TempDir(), d)
	const external = "external@tenant.example recipient@example.org\n"
	if err := os.WriteFile(filepath.Join(d.config, dmsAliases), []byte(external), 0600); err != nil {
		t.Fatal(err)
	}
	intent := []byte(`{"domain":"tenant.example","domain_id":1,
		"aliases":[{"source":"managed@tenant.example","destination":"recipient@example.org","active":true}]}`)
	for range 2 {
		out, err := e.Execute(ActionMailcowSyncAliases, testDMSTenant, intent)
		if err != nil || !strings.Contains(out, `"managed@tenant.example":1`) {
			t.Fatalf("create or retry alias: %s, %v", out, err)
		}
	}
	const empty = `{"domain":"tenant.example","domain_id":1,"managed_aliases":{"external@tenant.example":1},"aliases":[]}`
	for _, tenant := range []string{"t0000000000000002", testDMSTenant} {
		_, err := e.Execute(ActionMailcowSyncAliases, tenant, []byte(empty))
		if tenant != testDMSTenant && !errors.Is(err, ErrScope) || tenant == testDMSTenant && err != nil {
			t.Fatalf("unexpected alias sync authorization: %s, %v", tenant, err)
		}
	}
	raw, err := os.ReadFile(filepath.Join(d.config, dmsAliases))
	if err != nil || string(raw) != external {
		t.Fatalf("unmanaged alias was touched or managed alias survived: %q, %v", raw, err)
	}
}
