package actions

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const backupTestTenant = "t0000000000000001"
const backupOtherTenant = "t0000000000000002"

func TestBackupRestoreValidation(t *testing.T) {
	base := backupInput{UID: 20000, Snapshot: strings.Repeat("a", 64), Mode: "export", Asset: backupAsset{Kind: "web", Name: "12"}}
	if err := validateBackupRestore(backupTestTenant, base); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"../12", "/12", "-12", "0012", "12/public", "1\n2"} {
		in := base
		in.Asset.Name = name
		if validateBackupRestore(backupTestTenant, in) == nil {
			t.Errorf("accepted unsafe site %q", name)
		}
	}
	for _, id := range []string{"latest", "a", strings.Repeat("a", 64) + ":/../", strings.Repeat("b", 63) + "/"} {
		in := base
		in.Snapshot = id
		if validateBackupRestore(backupTestTenant, in) == nil {
			t.Errorf("accepted unsafe snapshot %q", id)
		}
	}
	in := base
	in.Mode, in.Asset, in.Destination = "import", backupAsset{Kind: "mysql", Name: backupTestTenant + "_db"}, backupAsset{Kind: "mysql", Name: backupOtherTenant + "_db"}
	if validateBackupRestore(backupTestTenant, in) == nil {
		t.Fatal("accepted foreign database destination")
	}
	in.Asset = backupAsset{Kind: "mail", Name: "example.com"}
	in.Mailboxes = []string{"../somewhere"}
	if validateBackupRestore(backupTestTenant, in) == nil {
		t.Fatal("accepted unsafe mailbox")
	}
}

func TestDatabaseDumpArguments(t *testing.T) {
	t.Setenv("HOSTKIT_MYSQL_ADMIN_USER", "hostkit_agent")
	t.Setenv("HOSTKIT_DB_ALLOW_UNVERIFIED_TLS", "1")
	t.Setenv("HOSTKIT_MYSQL_ADMIN_PASSWORD", "secret\"quote\nline")
	t.Setenv("HOSTKIT_CUSTOMER_PG_PASSWORD", "pgsecret")
	tmp := t.TempDir()
	name := backupTestTenant + "_db"
	for _, kind := range []string{"mysql", "postgres"} {
		filename, args, env, err := databaseDump(tmp, backupAsset{Kind: kind, Name: name})
		if err != nil {
			t.Fatal(err)
		}
		if !strings.HasPrefix(filename, name+".") || !slices.Equal(args[len(args)-2:], []string{"--", name}) || strings.Contains(strings.Join(args, " "), "secret") {
			t.Fatalf("unsafe dump arguments for %s", kind)
		}
		if kind == "mysql" {
			for _, flag := range []string{"--single-transaction", "--routines", "--triggers"} {
				if !slices.Contains(args, flag) {
					t.Errorf("missing %s", flag)
				}
			}
			path := strings.TrimPrefix(args[1], "--defaults-file=")
			info, err := os.Stat(path)
			if err != nil || info.Mode().Perm() != 0600 {
				t.Fatal("unsafe defaults file")
			}
			data, err := os.ReadFile(path)
			if err != nil || !strings.Contains(string(data), `password="secret\"quote\nline"`) {
				t.Fatal("defaults file did not escape password")
			}
		} else if !slices.Contains(args, "-Fc") || !slices.Contains(env, "PGPASSWORD=pgsecret") || !slices.Contains(env, "PGSERVICE") || !slices.Contains(env, "PGHOSTADDR") {
			t.Fatal("expected binary PostgreSQL dump and environment password")
		}
	}
}

func TestRetentionByAsset(t *testing.T) {
	want := []string{"forget", "--prune", "--host", backupTestTenant, "--group-by", "host,tags", "--keep-daily", "7", "--keep-weekly", "4", "--keep-monthly", "6"}
	if got := retentionArgs(backupTestTenant, backupInput{KeepDaily: 7, KeepWeekly: 4, KeepMonthly: 6}); !slices.Equal(got, want) {
		t.Fatalf("retention args = %v", got)
	}
}

func TestBackupRejectsForeignSnapshot(t *testing.T) {
	t.Setenv("BACKUP_ROOT", "")
	t.Setenv("BACKUP_S3_ENDPOINT", "https://s3.example.test:9000")
	t.Setenv("BACKUP_S3_BUCKET", "backups")
	t.Setenv("BACKUP_S3_PREFIX", "production/eu")
	t.Setenv("BACKUP_S3_ACCESS_KEY", "access")
	t.Setenv("BACKUP_S3_SECRET_KEY", "object-secret")
	t.Setenv("BACKUP_S3_REGION", "local")
	e := NewExecutor(NewRegistry(), t.TempDir(), nil)
	var passwordFile string
	id := strings.Repeat("a", 64)
	e.host = fakeHost(func(_ context.Context, _ string, _ io.Reader, env []string, name string, args ...string) ([]byte, error) {
		if name != "restic" {
			t.Fatalf("unexpected tool %s", name)
		}
		if slices.Contains(args, "version") {
			return []byte("restic " + resticVersion + " test"), nil
		}
		if !slices.Contains(args, "snapshots") {
			t.Fatalf("foreign snapshot reached command %v", args)
		}
		if !slices.Contains(env, "RESTIC_REPOSITORY=s3:https://s3.example.test:9000/backups/production/eu/"+backupTestTenant) ||
			strings.Contains(strings.Join(args, " "), "object-secret") {
			t.Fatal("repository credentials or namespace incorrect")
		}
		for _, value := range env {
			if path, ok := strings.CutPrefix(value, "RESTIC_PASSWORD_FILE="); ok {
				passwordFile = path
			}
		}
		info, err := os.Stat(passwordFile)
		if err != nil || info.Mode().Perm() != 0600 {
			t.Fatal("password file is not private")
		}
		return fmt.Appendf(nil, `[{"id":%q,"hostname":%q,"tags":["web:12"]}]`, id, backupOtherTenant), nil
	})
	in, _ := json.Marshal(backupInput{RepositoryPassword: strings.Repeat("c", 64), UID: 20000, Mode: "export", Target: "s3", Snapshot: id, Asset: backupAsset{Kind: "web", Name: "12"}})
	if _, err := e.ExecuteContext(t.Context(), ActionBackupRestore, backupTestTenant, in); err == nil || !strings.Contains(err.Error(), "snapshot does not match") {
		t.Fatalf("foreign snapshot result: %v", err)
	}
	if _, err := os.Stat(passwordFile); !os.IsNotExist(err) {
		t.Fatal("password file was not cleaned up")
	}
}

func TestResticRoundTrip(t *testing.T) {
	if os.Getenv("HOSTKIT_TEST_RESTIC") != "1" {
		t.Skip("set HOSTKIT_TEST_RESTIC=1 to run real restic")
	}
	binary, err := exec.LookPath("restic")
	if err != nil {
		t.Fatal(err)
	}
	tmp := t.TempDir()
	repoPath := filepath.Join(tmp, "repo")
	site := filepath.Join(tmp, "site")
	if err := os.MkdirAll(filepath.Join(site, "public"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(site, "public", "index.html"), []byte("hello backup"), 0600); err != nil {
		t.Fatal(err)
	}
	e := NewExecutor(NewRegistry(), tmp, nil)
	e.host = fakeHost(func(ctx context.Context, dir string, in io.Reader, env []string, name string, args ...string) ([]byte, error) {
		if name != "restic" {
			return nil, fmt.Errorf("unexpected command")
		}
		cmd := exec.CommandContext(ctx, binary, args...)
		cmd.Dir, cmd.Stdin, cmd.Env = dir, in, append(os.Environ(), env...)
		out, err := cmd.Output()
		var failure *exec.ExitError
		if errors.As(err, &failure) && exitCode(err) != 10 && !slices.Contains(args, "false") {
			t.Logf("restic %v: %v %s", args, err, failure.Stderr)
		}
		if err != nil {
			return nil, commandError{name, exitCode(err)}
		}
		return out, nil
	})
	if err := e.checkRestic(t.Context()); err != nil {
		t.Fatal(err)
	}
	repo := resticRepository{target: "local", env: []string{"RESTIC_REPOSITORY=" + repoPath, "RESTIC_PASSWORD=" + strings.Repeat("a", 64)}}
	if _, err := e.restic(t.Context(), repo, "", nil, "init"); err != nil {
		t.Fatal(err)
	}
	// Exercise pinned CLI arguments and repository JSON through the production wrapper.
	out, err := e.restic(t.Context(), repo, site, nil, "backup", "--host", backupTestTenant, "--tag", "web:12", "--", "public")
	if err != nil {
		t.Fatal(err)
	}
	id, size, err := backupSummary(out)
	if err != nil || size != 12 {
		t.Fatalf("summary %q: %v (%s)", id, err, out)
	}
	snapshots, err := e.backupSnapshots(t.Context(), repo, backupTestTenant)
	if err != nil || len(snapshots) != 1 || snapshots[0].ID != id {
		t.Fatalf("snapshots %+v: %v", snapshots, err)
	}
	target := filepath.Join(tmp, "restored")
	if _, err := e.restic(t.Context(), repo, "", nil, "restore", "--target", target, "--exclude-xattr", "*", "--verify", "--", id); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(target, "public", "index.html"))
	if err != nil || string(data) != "hello backup" {
		t.Fatalf("restored %q: %v", data, err)
	}
	if _, err := e.restic(t.Context(), repo, "", nil, retentionArgs(backupTestTenant, backupInput{KeepDaily: 1})...); err != nil {
		t.Fatal(err)
	}
	if _, err := e.restic(t.Context(), repo, "", nil, "check", "--read-data-subset=5%"); err != nil {
		t.Fatal(err)
	}
	if _, err := e.restic(t.Context(), repo, "", nil, "backup", "--host", backupTestTenant, "--tag", "failed", "--stdin-filename", "broken.sql", "--stdin-from-command", "--", "false"); err == nil {
		t.Fatal("restic accepted a failed dump process")
	}
	snapshots, err = e.backupSnapshots(t.Context(), repo, backupTestTenant)
	if err != nil || len(snapshots) != 1 {
		t.Fatalf("failed producer left a snapshot: %+v %v", snapshots, err)
	}
	out, err = e.restic(t.Context(), repo, "", nil, "stats", "--mode", "raw-data")
	if err != nil || !json.Valid(out) {
		t.Fatalf("storage usage JSON: %s %v", out, err)
	}

}

func TestBackupUsageReadsScopedRepository(t *testing.T) {
	t.Setenv("BACKUP_ROOT", "")
	t.Setenv("BACKUP_S3_ENDPOINT", "https://s3.example.test")
	t.Setenv("BACKUP_S3_BUCKET", "backups")
	t.Setenv("BACKUP_S3_PREFIX", "")
	t.Setenv("BACKUP_S3_ACCESS_KEY", "access")
	t.Setenv("BACKUP_S3_SECRET_KEY", "secret")
	t.Setenv("BACKUP_S3_REGION", "local")
	password := strings.Repeat("c", 64)
	payload, _ := json.Marshal(backupInput{RepositoryPassword: password, Target: "../../foreign"})
	executor := NewExecutor(NewRegistry(), t.TempDir(), nil)
	var passwordFile string
	statsResult := `{"total_size":149}`
	executor.host = fakeHost(func(_ context.Context, _ string, _ io.Reader, env []string, name string, args ...string) ([]byte, error) {
		if name != "restic" {
			t.Fatalf("unexpected command %s", name)
		}
		if slices.Equal(args, []string{"version"}) {
			return []byte("restic " + resticVersion + " test"), nil
		}
		if !slices.Contains(args, "stats") || !slices.Contains(env, "RESTIC_REPOSITORY=s3:https://s3.example.test/backups/"+backupTestTenant) ||
			strings.Contains(strings.Join(args, " "), password) {
			t.Fatalf("invalid restic scope %v", args)
		}
		for _, entry := range env {
			if path, ok := strings.CutPrefix(entry, "RESTIC_PASSWORD_FILE="); ok {
				passwordFile = path
			}
		}
		info, err := os.Stat(passwordFile)
		if err != nil || info.Mode().Perm() != 0600 {
			t.Fatal("invalid restic password file")
		}
		return []byte(statsResult), nil
	})
	out, err := executor.ExecuteContext(t.Context(), ActionBackupUsage, backupTestTenant, payload)
	if err != nil || out != `{"backup_bytes":149}` {
		t.Fatalf("usage %s %v", out, err)
	}
	if _, err := os.Stat(passwordFile); !os.IsNotExist(err) {
		t.Fatal("password file remained")
	}
	statsResult = `{"total_size":null}`
	if _, err := executor.ExecuteContext(t.Context(), ActionBackupUsage, backupTestTenant, payload); err == nil {
		t.Fatal("accepted missing usage")
	}
}

func TestBackupImportRequiresDistinctStageAndManagedMailboxes(t *testing.T) {
	in := backupInput{
		UID: 20000, Snapshot: strings.Repeat("a", 64), Mode: "import",
		Asset: backupAsset{Kind: "postgres", Name: backupTestTenant + "_live"},
	}
	in.Destination = in.Asset
	if err := validateBackupRestore(backupTestTenant, in); err == nil {
		t.Fatal("accepted an in-place database import")
	}
	in.Destination.Name = backupTestTenant + "_stage"
	if err := validateBackupRestore(backupTestTenant, in); err != nil {
		t.Fatal(err)
	}
	in.Asset = backupAsset{Kind: "mail", Name: "example.test", ID: 42}
	in.Mailboxes = []string{"first", "second"}
	in.MailboxIDs = map[string]int64{"first": 1, "second": 1}
	if err := validateBackupRestore(backupTestTenant, in); err == nil {
		t.Fatal("accepted duplicate mailbox identity")
	}
	in.MailboxIDs["second"] = 2
	if err := validateBackupRestore(backupTestTenant, in); err != nil {
		t.Fatal(err)
	}
}
