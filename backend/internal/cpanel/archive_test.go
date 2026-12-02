package cpanel

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/emanuele/hostkit/backend/internal/cpanel/cpanelfixture"
)

var testLimits = Limits{2 << 20, 4 << 20, 1000}

func TestInspectCPanelVariants(t *testing.T) {
	for _, wrapper := range []string{"cpmove-example/", "backup-12.01.2026_01-02-03_example/", "example/", ""} {
		t.Run(wrapper, func(t *testing.T) {
			for _, compressed := range []bool{true, false} {
				raw := cpanelfixture.Build(t, wrapper, compressed, cpanelfixture.Example(t))
				reader := io.MultiReader(bytes.NewReader(raw[:11]), bytes.NewReader(raw[11:]))
				plan, err := Inspect(t.Context(), reader, testLimits)
				if err != nil {
					t.Fatal(err)
				}
				if plan.Account != "example" || plan.Version != "999" || plan.QuotaBytes != 10485760 || plan.SourcePlan != "basic" || !plan.Cron {
					t.Fatalf("invalid account inventory: %+v", plan)
				}
				if len(plan.Domains) != 3 || plan.Domains[0].Docroot != "addon" || plan.Domains[0].Version != "8.3" ||
					plan.Domains[1].Kind != "primary" || plan.Domains[1].Version != "8.2" || plan.Domains[2].Docroot != "public_html" {
					t.Fatalf("invalid domain inventory: %+v", plan.Domains)
				}
				if !slices.Equal(plan.Databases, []string{"example_wp"}) || !slices.Equal(plan.DatabaseUsers, []string{"example_reset", "example_wp"}) || plan.DatabaseUserSchemes["example_wp"] != "mysql_native_password" ||
					!slices.Equal(plan.Mailboxes, []Mailbox{{"info@example.org", "SHA512-CRYPT", true}}) ||
					!slices.Equal(plan.Forwarders, []Forwarder{{"sales@example.org", "info@example.org"}}) {
					t.Fatalf("invalid DB or mail inventory: %+v", plan)
				}
				if len(plan.Certificates) != 2 || len(plan.Zones) != 1 || len(plan.Zones[0].Records) != 2 ||
					!slices.Contains(plan.Unsupported, "PostgreSQL dump: example_pg.dump") {
					t.Fatalf("invalid artifact inventory: %+v", plan)
				}
				encoded, err := json.Marshal(plan)
				if err != nil {
					t.Fatal(err)
				}
				for _, secret := range []string{"BEGIN", "$6$", "*ABAB", "/usr/bin/php", "CONTACTEMAIL"} {
					if bytes.Contains(encoded, []byte(secret)) {
						t.Fatalf("secret or artifact text entered plan: %q", secret)
					}
				}
			}
		})
	}
}

func TestUnsafeCPanelArchives(t *testing.T) {
	settings := cpanelfixture.Entry{Name: "example/cp/example", Body: "USER=example\n"}
	for _, entry := range []cpanelfixture.Entry{
		{Name: "../../escape", Body: "bad"},
		{Name: "/absolute", Body: "bad"},
		{Name: "example/link", Kind: tar.TypeSymlink, Link: "/etc/passwd"},
		{Name: "example/link", Kind: tar.TypeLink, Link: "../../other"},
		{Name: "example/pipe", Kind: tar.TypeFifo},
		{Name: "example/suid", Body: "bad", Mode: 04755},
		{Name: "example/sparse", Size: 32 << 30},
		{Name: "example/cp/example", Body: "USER=other"},
	} {
		t.Run(entry.Name, func(t *testing.T) {
			raw := cpanelfixture.Build(t, "", false, []cpanelfixture.Entry{settings, entry})
			_, err := Inspect(t.Context(), bytes.NewReader(raw), testLimits)
			if !errors.Is(err, ErrArchive) && !errors.Is(err, ErrLimit) {
				t.Fatalf("unsafe archive accepted: %v", err)
			}
		})
	}
	raw := cpanelfixture.Build(t, "", true, []cpanelfixture.Entry{settings, {Name: "example/version", Body: "102"}})
	for _, limits := range []Limits{{9, 1 << 20, 10}, {1 << 20, 400, 10}, {1 << 20, 1 << 20, 1}} {
		if _, err := Inspect(t.Context(), bytes.NewReader(raw), limits); err == nil {
			t.Fatal("archive limit was ignored")
		}
	}
	raw[len(raw)-8] ^= 1
	if _, err := Inspect(t.Context(), bytes.NewReader(raw), testLimits); err == nil {
		t.Fatal("invalid gzip checksum accepted")
	}
}

func TestPrepareWebStagesOnlySelectedDocumentRoots(t *testing.T) {
	root := testSpool(t)
	bundle := cpanelfixture.Example(t)
	bundle = append(bundle, cpanelfixture.Entry{Name: "homedir/public_html/other", Kind: tar.TypeSymlink, Link: "index.php"})
	raw := cpanelfixture.Build(t, "cpmove-example/", true, bundle)
	id, _, err := Stage(t.Context(), root, testLimits, bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	tenant := "t0123456789abcdef"
	websites := map[int64]string{12: "public_html", 22: "addon"}
	if err := PrepareWeb(t.Context(), tenant, id, "example", websites, 1); !errors.Is(err, ErrLimit) {
		t.Fatalf("tenant disk cap ignored: %v", err)
	}
	if err := PrepareWeb(t.Context(), tenant, id, "example", websites, 1024); err != nil {
		t.Fatal(err)
	}
	if err := PrepareWeb(t.Context(), tenant, id, "example", websites, 1024); err != nil {
		t.Fatal(err)
	}
	stage := filepath.Join(root, "deliveries", tenant, id)
	index, err := os.ReadFile(filepath.Join(stage, "12", "index.php"))
	if err != nil || string(index) != "<?php echo 'fixture';" {
		t.Fatalf("wrong docroot content: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(stage, "12", "other")); !os.IsNotExist(err) {
		t.Fatal("archive symlink was staged")
	}
	if _, err := os.Lstat(filepath.Join(stage, "12", "sslkeys")); !os.IsNotExist(err) {
		t.Fatal("account metadata was staged")
	}
	cron, err := os.ReadFile(filepath.Join(root, id, "crontab"))
	if err != nil || !strings.HasPrefix(string(cron), "5 *") {
		t.Fatalf("missing cron artifact: %v", err)
	}
	if err := PrepareWeb(t.Context(), "../other", id, "example", websites, 1024); err == nil {
		t.Fatal("invalid tenant staging path accepted")
	}
}

func testSpool(t *testing.T) string {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(root, 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOSTKIT_CPANEL_IMPORT_ROOT", root)
	return root
}

func TestRemapAndMailboxSchemes(t *testing.T) {
	for _, pair := range []struct{ hash, scheme string }{
		{"$6$salt$" + strings.Repeat("A", 86), "SHA512-CRYPT"},
		{"$5$salt$" + strings.Repeat("A", 43), "SHA256-CRYPT"},
		{"$1$salt$" + strings.Repeat("A", 22), "MD5-CRYPT"},
		{"$2y$10$" + strings.Repeat("A", 53), "BLF-CRYPT"}, {"!", ""},
	} {
		if actual := passwordScheme(pair.hash); actual != pair.scheme {
			t.Errorf("wrong scheme: %q", actual)
		}
	}
	if got := remapDatabaseNames("t0123456789abcdef", "Example", []string{"Example_WP", "Unprefixed"}, 14); got["Example_WP"] != "t0123456789abcdef_wp" || got["Unprefixed"] != "t0123456789abcdef_unprefixed" {
		t.Fatalf("incorrect mapping: %v", got)
	}
	if got := DatabaseSuffix("example", "example_abcdefghijklmnopqrstuvwxyz", 14); got != "abcdefghijklmn" {
		t.Fatalf("incorrect truncation: %q", got)
	}
}

type testSSH func(io.Writer, []string) error

func (f testSSH) Run(_ context.Context, output io.Writer, args ...string) error {
	return f(output, args)
}

func TestPullUsesFixedSSHCommands(t *testing.T) {
	calls := 0
	runner := testSSH(func(out io.Writer, args []string) error {
		calls++
		if !slices.Contains(args, "-oStrictHostKeyChecking=yes") || !slices.Contains(args, "-oBatchMode=yes") {
			t.Errorf("unsafe ssh options: %v", args)
		}
		args = args[slices.Index(args, "--")+1:]
		if args[0] != "source-cpanel" {
			t.Errorf("unexpected target: %v", args)
		}
		switch args[1] {
		case "mktemp":
			_, _ = io.WriteString(out, "/var/tmp/hostkit-cpanel.aBcDe1234567\n")
		case "/usr/local/cpanel/scripts/pkgacct":
			if !slices.Equal(args[2:], []string{"example", "/var/tmp/hostkit-cpanel.aBcDe1234567"}) {
				t.Errorf("incorrect pkgacct arguments: %v", args)
			}
		case "cat":
			if args[2] != "--" || !strings.HasSuffix(args[3], "/cpmove-example.tar.gz") {
				t.Errorf("incorrect download arguments: %v", args)
			}
			_, _ = io.WriteString(out, "archive")
		case "rm":
			if !slices.Equal(args[2:], []string{"-rf", "--", "/var/tmp/hostkit-cpanel.aBcDe1234567"}) {
				t.Errorf("incorrect cleanup arguments: %v", args)
			}
		default:
			t.Errorf("unexpected remote command: %v", args)
		}
		return nil
	})
	consume := func(data io.Reader) error {
		raw, err := io.ReadAll(data)
		if err != nil || string(raw) != "archive" {
			t.Errorf("invalid download: %v", err)
		}
		return err
	}
	if err := PullSSH(t.Context(), runner, "source-cpanel", "example", consume); err != nil || calls != 4 {
		t.Fatalf("incorrect SSH pull: %v (%d calls)", err, calls)
	}
	if err := PullSSH(t.Context(), runner, "source-cpanel", "example;false", consume); !errors.Is(err, ErrSSH) || calls != 4 {
		t.Fatal("unsafe account reached SSH")
	}
	if err := PullSSH(t.Context(), runner, "-oProxyCommand=command", "example", consume); !errors.Is(err, ErrSSH) || calls != 4 {
		t.Fatal("unsafe source reached SSH")
	}
}

func TestMySQLCredentialScheme(t *testing.T) {
	for _, item := range []struct{ statement, scheme string }{
		{"IDENTIFIED BY PASSWORD '*" + strings.Repeat("AB", 20) + "';", "mysql_native_password"},
		{"IDENTIFIED WITH 'caching_sha2_password' AS '$A$005$" + strings.Repeat("A", 63) + "';", "caching_sha2_password"},
		{"IDENTIFIED BY 'plaintext';", ""},
		{"IDENTIFIED BY PASSWORD '*broken';", ""},
	} {
		if got := mysqlCredentialScheme(item.statement); got != item.scheme {
			t.Errorf("expected %q, got %q", item.scheme, got)
		}
	}
}
