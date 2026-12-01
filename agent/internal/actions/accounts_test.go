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

const isolationTenant = "t0000000000000001"

func TestUnixAccountLifecycle(t *testing.T) {
	root, sshDir := t.TempDir(), t.TempDir()
	t.Setenv("HOSTKIT_SSHD_TENANTS_DIR", sshDir)
	t.Setenv("HOSTKIT_QUOTA_BACKEND", "ext4")
	t.Setenv("HOSTKIT_QUOTA_MOUNT", root)
	executor := NewExecutor(NewRegistry(), root, nil)
	home := filepath.Join(root, isolationTenant)
	var user, group bool
	var adds, rotations int
	var quotaChanges []string
	executor.host = fakeHost(func(_ context.Context, _ string, input io.Reader, _ []string, name string, args ...string) ([]byte, error) {
		switch name {
		case "getent":
			if args[0] != "--" {
				t.Fatalf("invalid getent invocation: %v", args)
			}
			args = args[1:]
			if args[1] != isolationTenant {
				t.Fatalf("looked up foreign account: %v", args)
			}
			switch args[0] {
			case "passwd":
				if user {
					return fmt.Appendf(nil, "%s:x:20000:20000::%s:%s\n", isolationTenant, home, tenantShell), nil
				}
			case "group":
				if group {
					return fmt.Appendf(nil, "%s:x:20000:\n", isolationTenant), nil
				}
			}
			return nil, commandError{"getent", 2}
		case "groupadd":
			if !slices.Equal(args, []string{"--system", "--gid", "20000", "--", isolationTenant}) || group {
				t.Fatalf("unexpected groupadd: %v", args)
			}
			group = true
		case "useradd":
			if !group || user || !slices.Equal(args, []string{"--system", "--uid", "20000", "--gid", "20000", "--home-dir", home, "--no-create-home", "--no-user-group", "--shell", tenantShell, "--groups", "hostkit-sftp", "--", isolationTenant}) {
				t.Fatalf("unexpected useradd: %v", args)
			}
			user = true
			adds++
		case "usermod":
			if !slices.Equal(args, []string{"--append", "--groups", "hostkit-sftp", "--", isolationTenant}) {
				t.Fatalf("unexpected usermod: %v", args)
			}
		case "findmnt":
			return fmt.Appendf(nil, "%s ext4 rw,usrquota\n", root), nil
		case "setquota":
			if len(args) != 8 || !slices.Equal(args[:4], []string{"-u", "--", "20000", "0"}) ||
				!slices.Equal(args[5:], []string{"0", "0", root}) {
				t.Fatalf("invalid quota operation %v", args)
			}
			quotaChanges = append(quotaChanges, args[4])
		case "chpasswd":
			raw, err := io.ReadAll(input)
			if err != nil || len(args) != 0 || string(raw) != isolationTenant+":an:SFTP-password\n" {
				t.Fatal("password did not reach chpasswd exclusively through stdin")
			}
			rotations++
		case "/usr/sbin/sshd":
			if args[0] == "-T" {
				config, err := os.ReadFile(filepath.Join(sshDir, isolationTenant+".conf"))
				if err != nil {
					t.Fatal(err)
				}
				lines := strings.Split(strings.ToLower(string(config)), "\n")
				for i := range lines {
					lines[i] = strings.TrimSpace(lines[i])
				}
				return []byte(strings.Join(lines, "\n") + "usepam yes\n"), nil
			}
		case "systemctl":
			if !slices.Equal(args, []string{"reload", "--", "ssh.service"}) {
				t.Fatalf("unexpected systemctl: %v", args)
			}
		case "userdel":
			if !slices.Equal(args, []string{"--", isolationTenant}) || !user {
				t.Fatalf("unexpected userdel: %v", args)
			}
			user = false
		case "groupdel":
			if !slices.Equal(args, []string{"--", isolationTenant}) || user || !group {
				t.Fatalf("unexpected groupdel: %v", args)
			}
			group = false
		default:
			t.Fatalf("unexpected command %s", name)
		}
		return nil, nil
	})
	apply := func(action, fields string) error {
		t.Helper()
		payload := fmt.Sprintf(`{"tenant_linux_user":"%s","unix_uid":20000%s}`, isolationTenant, fields)
		_, err := executor.Execute(action, isolationTenant, json.RawMessage(payload))
		return err
	}
	for i := 0; i < 2; i++ {
		if err := apply(ActionCreateLinuxUser, ""); err != nil {
			t.Fatal(err)
		}
	}
	if err := apply(ActionSetDiskQuota, `,"disk_limit_mb":8`); err != nil {
		t.Fatal(err)
	}
	if _, err := executor.Execute(ActionSetDiskQuota, isolationTenant,
		fmt.Appendf(nil, `{"tenant_linux_user":"%s","unix_uid":20001,"disk_limit_mb":8}`, isolationTenant)); err == nil {
		t.Fatal("another account UID was accepted for a quota change")
	}
	if adds != 1 {
		t.Fatalf("expected one account creation, got %d", adds)
	}
	for path, perm := range map[string]os.FileMode{".": 0755, "web": 0750, "logs": 0750, "tmp": 0750, ".ssh": 0750, ".hostkit": 0700} {
		info, err := os.Stat(filepath.Join(home, path))
		if err != nil || info.Mode().Perm() != perm {
			t.Fatalf("incorrect permissions on %s: %v (%v)", path, info, err)
		}
	}
	if err := apply(ActionRotateSFTPPassword, `,"password":"abcdefghijkl\nother:injected"`); err == nil {
		t.Fatal("chpasswd line injection accepted")
	}
	if err := apply(ActionRotateSFTPPassword, `,"password":"an:SFTP-password"`); err != nil {
		t.Fatal(err)
	}
	if rotations != 1 {
		t.Fatalf("expected one rotation, got %d", rotations)
	}
	if err := apply(ActionSyncAuthorizedKeys, `,"keys":["ssh-ed25519 AAAA\ncommand=\"bad\" ssh-ed25519 BBBB"]`); err == nil {
		t.Fatal("multi-line key accepted")
	}
	if err := apply(ActionSyncAuthorizedKeys, `,"keys":["ssh-ed25519 AAAA test"]`); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(home, ".ssh", "authorized_keys")
	before, err := os.Stat(target)
	if err != nil || before.Mode().Perm() != 0644 {
		t.Fatalf("incorrect authorized_keys permissions: %v %v", before, err)
	}
	if err := apply(ActionSyncAuthorizedKeys, `,"keys":[]`); err != nil {
		t.Fatal(err)
	}
	after, err := os.Stat(target)
	if err != nil || after.Size() != 0 || os.SameFile(before, after) {
		t.Fatalf("key replacement was not atomic: %v %v", after, err)
	}
	if err := apply(ActionSetSFTPPasswordAuth, `,"password_auth_enabled":false`); err != nil {
		t.Fatal(err)
	}
	config, err := os.ReadFile(filepath.Join(sshDir, isolationTenant+".conf"))
	if err != nil || !strings.Contains(string(config), "PasswordAuthentication no") {
		t.Fatalf("missing SSH auth policy: %s %v", config, err)
	}
	for i := 0; i < 2; i++ {
		if err := apply(ActionDeleteLinuxUser, `,"archive_home":true`); err != nil {
			t.Fatal(err)
		}
	}
	if !slices.Equal(quotaChanges, []string{"10485760", "10485760", "8192", "0"}) {
		t.Fatalf("incorrect sequence of create, update and delete quota changes: %v", quotaChanges)
	}
	if user || group {
		t.Fatal("Unix identity survived deletion")
	}
	if _, err := os.Stat(filepath.Join(root, ".archive", isolationTenant, "web")); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(home); !os.IsNotExist(err) {
		t.Fatalf("home survived archive: %v", err)
	}
}
