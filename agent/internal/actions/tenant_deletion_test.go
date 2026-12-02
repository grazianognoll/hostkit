package actions

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestTenantErasePathScope(t *testing.T) {
	root, outside := t.TempDir(), t.TempDir()
	const tenant = "t0000000000000001"
	file := filepath.Join(outside, "retain")
	if err := os.WriteFile(file, []byte("outside"), 0600); err != nil {
		t.Fatal(err)
	}
	e := NewExecutor(NewRegistry(), root, nil)
	e.host = fakeHost(func(context.Context, string, io.Reader, []string, string, ...string) ([]byte, error) {
		t.Fatal("invalid tenant erase input reached a privileged command")
		return nil, nil
	})
	request := func(tenant string) json.RawMessage {
		return json.RawMessage(fmt.Sprintf(`{"tenant_linux_user":%q,"unix_uid":20000,"job_id":7}`, tenant))
	}
	if _, err := e.Execute(ActionTenantErase, "../outside", request("../outside")); err == nil {
		t.Fatal("accepted traversal as the signed tenant")
	}
	if _, err := e.Execute(ActionTenantErase, tenant, request("t0000000000000002")); err == nil {
		t.Fatal("accepted another tenant in the body")
	}
	home := filepath.Join(root, tenant)
	if err := os.Symlink(outside, home); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Execute(ActionTenantErase, tenant, request(tenant)); err == nil {
		t.Fatal("accepted a symlinked tenant home")
	}
	if err := os.Remove(home); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(home, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(home, "documents")); err != nil {
		t.Fatal(err)
	}
	if err := removeTenantHome(root, tenant); err != nil {
		t.Fatal(err)
	}
	if value, err := os.ReadFile(file); err != nil || string(value) != "outside" {
		t.Fatalf("outside file changed: %q, %v", value, err)
	}
}

func TestTenantEraseReplaysAfterHomeRemoval(t *testing.T) {
	t.Setenv("HOSTKIT_HOST_MODE", "systemd")
	t.Setenv("HOSTKIT_IMPORTED_TLS_ROOT", "")
	root := t.TempDir()
	const tenant = "t0000000000000001"
	e := NewExecutor(NewRegistry(), root, nil)
	var containerRemoved bool
	id := strings.Repeat("a", 64)
	e.host = fakeHost(func(_ context.Context, _ string, _ io.Reader, _ []string, name string, args ...string) ([]byte, error) {
		switch name {
		case "docker":
			switch {
			case slices.Contains(args, "-q"):
				return []byte(id + "\n"), nil
			case slices.Contains(args, "--force"):
				if containerRemoved || args[len(args)-1] != id {
					t.Fatal("host replay attempted to remove a container outside its checkpoint")
				}
				containerRemoved = true
			}
		case "findmnt":
			return []byte(`{"filesystems":[{"target":"/"}]}`), nil
		case "getent":
			return nil, commandError{name, 2}
		case "sshd", "systemctl":
		default:
			t.Fatalf("unexpected privileged operation %s %v", name, args)
		}
		return nil, nil
	})
	files, err := e.openTenant(tenant, true)
	if err != nil {
		t.Fatal(err)
	}
	scoped := *e
	scoped.files = files
	if err := ensureClientDir(files); err != nil {
		t.Fatal(err)
	}
	if err := scoped.writeSuspension(suspensionState{JobID: 7, Blocked: true, Complete: true, DesiredSuspended: true,
		Containers: map[string]containerState{}, MySQLUsers: map[string]bool{}}); err != nil {
		t.Fatal(err)
	}
	files.Close()
	t.Setenv("HOSTKIT_SSHD_TENANTS_DIR", t.TempDir())
	input := json.RawMessage(`{"tenant_linux_user":"t0000000000000001","unix_uid":20000,"job_id":7}`)
	for range 2 {
		if _, err := e.Execute(ActionTenantErase, tenant, input); err != nil {
			t.Fatal(err)
		}
	}
	if !containerRemoved {
		t.Fatal("container was not removed")
	}
	if _, err := os.Stat(filepath.Join(root, tenant)); !os.IsNotExist(err) {
		t.Fatalf("tenant home survived: %v", err)
	}
}

func TestBackupPurgeChecksEverySnapshot(t *testing.T) {
	t.Setenv("BACKUP_ROOT", "")
	t.Setenv("BACKUP_S3_ENDPOINT", "https://backup.example.test")
	t.Setenv("BACKUP_S3_BUCKET", "hostkit")
	t.Setenv("BACKUP_S3_REGION", "test-region")
	t.Setenv("BACKUP_S3_ACCESS_KEY", "fake-access-key")
	t.Setenv("BACKUP_S3_SECRET_KEY", "fake-secret-key")
	const tenant = "t0000000000000001"
	snapshot := strings.Repeat("a", 64)
	e := NewExecutor(NewRegistry(), t.TempDir(), nil)
	var foreign, madeAttempt, forgot bool
	foreign = true
	e.host = fakeHost(func(_ context.Context, _ string, _ io.Reader, env []string, name string, args ...string) ([]byte, error) {
		if name != "restic" {
			t.Fatalf("unexpected executable %s", name)
		}
		switch {
		case slices.Contains(args, "version"):
			return []byte("restic " + resticVersion + " test"), nil
		case slices.Contains(args, "snapshots"):
			if forgot {
				return []byte("[]"), nil
			}
			owner := tenant
			if foreign {
				owner = "t0000000000000002"
			}
			return fmt.Appendf(nil, `[{"id":%q,"hostname":%q}]`, snapshot, owner), nil
		case slices.Contains(args, "forget"):
			if foreign || args[len(args)-1] != snapshot {
				t.Fatal("attempted to forget a foreign snapshot")
			}
			forgot = true
		case slices.Contains(args, "prune"):
			madeAttempt = true
		default:
			t.Fatalf("unexpected restic args %v", args)
		}
		return nil, nil
	})
	input := json.RawMessage(fmt.Sprintf(`{"repository_password":%q}`, strings.Repeat("b", 64)))
	if _, err := e.Execute(ActionBackupPurge, tenant, input); err == nil || forgot || madeAttempt {
		t.Fatalf("foreign snapshot accepted: %v", err)
	}
	foreign = false
	for range 2 {
		if _, err := e.Execute(ActionBackupPurge, tenant, input); err != nil {
			t.Fatal(err)
		}
	}
	if !forgot || !madeAttempt {
		t.Fatal("snapshot was not forgotten and pruned")
	}
}
