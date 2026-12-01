package actions

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type ownershipHost struct {
	fakeHost
	owners map[string][2]int
}

func (h ownershipHost) chown(_ *os.Root, path string, uid, gid int) error {
	h.owners[path] = [2]int{uid, gid}
	return nil
}

func TestContainerAccountLifecycle(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	clients, state, volumes := filepath.Join(base, "clients"), filepath.Join(base, "state"), filepath.Join(base, "volumes")
	for _, dir := range []string{clients, state, volumes} {
		if err := os.Mkdir(dir, 0755); err != nil {
			t.Fatal(err)
		}
	}
	status := filepath.Join(base, "loaded")
	t.Setenv("HOSTKIT_HOST_MODE", "container")
	t.Setenv("HOSTKIT_QUOTA_BACKEND", "measure")
	t.Setenv("HOSTKIT_LOOP_ENABLED", "")
	t.Setenv("HOSTKIT_VOLUME_ROOT", volumes)
	t.Setenv("HOSTKIT_SFTP_STATE", state)
	t.Setenv("HOSTKIT_SFTP_STATUS", status)
	host := ownershipHost{owners: map[string][2]int{}, fakeHost: func(_ context.Context, _ string, input io.Reader, _ []string, name string, args ...string) ([]byte, error) {
		if name != "findmnt" || input != nil || !strings.Contains(strings.Join(args, " "), "PROPAGATION") {
			t.Fatalf("unexpected host command for container account path: %s %v", name, args)
		}
		return []byte("private\n"), nil
	}}
	executor := NewExecutor(NewRegistry(), clients, nil)
	executor.host = host
	if err := executor.PrepareHost(t.Context()); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(10 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				version, _ := os.Readlink(filepath.Join(state, "current"))
				tmp := status + ".tmp"
				if os.WriteFile(tmp, []byte(version+"\n"), 0644) == nil {
					_ = os.Rename(tmp, status)
				}
			}
		}
	}()
	defer func() { cancel(); <-done }()

	account := AccountInput{Tenant: isolationTenant, UID: 20000}
	other := AccountInput{Tenant: "t0000000000000002", UID: 20001}
	execute := func(action, tenant string, body any) error {
		t.Helper()
		data, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		_, err = executor.ExecuteContext(t.Context(), action, tenant, data)
		return err
	}
	read := func(name string) string {
		t.Helper()
		body, err := os.ReadFile(filepath.Join(state, "current", name))
		if err != nil {
			t.Fatal(err)
		}
		return string(body)
	}
	for _, a := range []AccountInput{account, other} {
		if err := execute(ActionCreateLinuxUser, a.Tenant, a); err != nil {
			t.Fatal(err)
		}
	}
	home := filepath.Join(clients, isolationTenant)
	info, err := os.Stat(home)
	if err != nil || info.Mode().Perm() != 0755 || host.owners["."] != [2]int{0, 0} {
		t.Fatalf("invalid chroot root: %v %v %v", info, err, host.owners["."])
	}
	for _, dir := range quotaDirs {
		info, err := os.Stat(filepath.Join(clients, other.Tenant, dir))
		if err != nil || info.Mode().Perm() != 0750 || host.owners[dir] != [2]int{20001, 20001} {
			t.Fatalf("invalid chroot child %s: %v %v %v", dir, info, err, host.owners[dir])
		}
	}
	if !strings.Contains(read("passwd"), fmt.Sprintf("%s:x:20000:20000::%s:%s", isolationTenant, home, tenantShell)) {
		t.Fatal("passwd home or UID not set")
	}
	wrong := AccountInput{Tenant: account.Tenant, UID: other.UID}
	if err := execute(ActionDeleteLinuxUser, other.Tenant, account); !errors.Is(err, ErrScope) {
		t.Fatalf("cross-tenant deletion accepted: %v", err)
	}
	if err := execute(ActionDeleteLinuxUser, account.Tenant, wrong); err == nil {
		t.Fatal("mismatched UID accepted")
	}
	if err := execute(ActionCreateLinuxUser, "t0000000000000003", AccountInput{Tenant: "t0000000000000003", UID: other.UID}); err == nil {
		t.Fatal("duplicate UID accepted")
	}
	type passwordInput struct {
		AccountInput
		Password string `json:"password"`
	}
	password := "high-entropy:quoted'pass"
	if err := execute(ActionRotateSFTPPassword, account.Tenant, passwordInput{account, password + "\nroot:"}); err == nil {
		t.Fatal("multiline password accepted")
	}
	if err := execute(ActionRotateSFTPPassword, account.Tenant, passwordInput{account, password}); err != nil {
		t.Fatal(err)
	}
	shadow := read("shadow")
	if !strings.Contains(shadow, isolationTenant+":$6$") || strings.Contains(shadow, password) ||
		strings.Contains(read("accounts.json"), password) || !strings.Contains(read("sshd/"+isolationTenant+".conf"), "PasswordAuthentication yes") {
		t.Fatal("unexpected shadow, journal or effective password policy")
	}
	for _, name := range []string{"shadow", "accounts.json", "revoked"} {
		info, err := os.Stat(filepath.Join(state, "current", name))
		if err != nil || info.Mode().Perm() != 0600 {
			t.Fatalf("unsafe permissions for %s: %v %v", name, info, err)
		}
	}
	type keyInput struct {
		AccountInput
		Keys []string `json:"keys"`
	}
	key := "ssh-ed25519 YWJj test"
	if err := execute(ActionSyncAuthorizedKeys, account.Tenant, keyInput{account, []string{key + "\n" + key}}); err == nil {
		t.Fatal("multiline key accepted")
	}
	if err := execute(ActionSyncAuthorizedKeys, account.Tenant, keyInput{account, []string{key}}); err != nil {
		t.Fatal(err)
	}
	if err := executor.setContainerAccountSuspension(t.Context(), account, true); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(read("shadow"), isolationTenant+":!$6$") ||
		!strings.Contains(read("sshd/"+isolationTenant+".conf"), "PubkeyAuthentication no") ||
		strings.Contains(read("keys/"+isolationTenant), key) || read("revoked") != "20000\n" {
		t.Fatal("suspension did not lock both authentication methods")
	}
	if err := executor.setContainerAccountSuspension(t.Context(), account, false); err != nil {
		t.Fatal(err)
	}
	if shadow != read("shadow") || read("keys/"+isolationTenant) != key+"\n" {
		t.Fatal("unsuspension did not restore credentials")
	}
	if err := executor.ensureUnixAccount(t.Context(), account, home, "20000"); err == nil {
		t.Fatal("systemd account path enabled in container mode")
	}
	if err := executor.configureSSH(t.Context(), isolationTenant, nil); err == nil {
		t.Fatal("systemd sshd path enabled in container mode")
	}
	if err := os.WriteFile(filepath.Join(home, suspensionPath),
		[]byte(`{"JobID":1,"Blocked":true,"Containers":{},"MySQLUsers":{}}`), 0600); err != nil {
		t.Fatal(err)
	}
	if err := execute(ActionDeleteLinuxUser, account.Tenant, account); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(read("passwd"), isolationTenant) || !strings.Contains(read("passwd"), other.Tenant) {
		t.Fatal("managed delete modified the wrong passwd records")
	}
	for _, name := range []string{"sshd/" + isolationTenant + ".conf", "keys/" + isolationTenant} {
		if _, err := os.Stat(filepath.Join(state, "current", name)); !os.IsNotExist(err) {
			t.Fatalf("stale account data in %s: %v", name, err)
		}
	}
	if _, err := os.Stat(home); err != nil {
		t.Fatal("SFTP account deletion removed tenant storage", err)
	}
	t.Setenv("HOSTKIT_HOST_MODE", "systemd")
	if err := executor.updateContainerAccount(t.Context(), other, false, true, nil); err == nil {
		t.Fatal("container account path enabled in systemd mode")
	}
}

func TestSHA512CryptVector(t *testing.T) {
	want := "$6$saltstring$svn8UoSVapNtMuq1ukKS4tPQd8iKwSMHWjl/O817G3uBnIFNjnQJuesI68u4OTLiBFdcbYEdFCoEOfaS35inz1"
	if got := sha512Crypt("Hello world!", "saltstring"); got != want {
		t.Errorf("unexpected SHA-512-CRYPT output %q", got)
	}
}
