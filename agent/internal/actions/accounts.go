package actions

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

var publicKeyLine = regexp.MustCompile(`^(ssh-(rsa|ed25519)|ecdsa-sha2-nistp(256|384|521))[ \t]+[A-Za-z0-9+/=]+([ \t].*)?$`)

var sshPolicyMu sync.Mutex

const tenantShell = "/usr/sbin/nologin"

type AccountInput struct {
	Tenant      string `json:"tenant_linux_user"`
	UID         int64  `json:"unix_uid"`
	DiskLimitMB int64  `json:"disk_limit_mb"`
	Archive     bool   `json:"archive_home"`
}

func (a AccountInput) uid() (string, error) {
	if err := validateLinuxUser(a.Tenant); err != nil {
		return "", err
	}
	if a.UID < 1000 || a.UID > 2147483647 {
		return "", fmt.Errorf("invalid tenant Unix UID")
	}
	return strconv.FormatInt(a.UID, 10), nil
}

func (e *Executor) account(ctx context.Context, a AccountInput, home string) (bool, error) {
	uid, err := a.uid()
	if err != nil {
		return false, err
	}
	if containerMode() {
		return e.containerAccount(a)
	}
	output, err := e.host.run(ctx, "", nil, nil, "getent", "--", "passwd", a.Tenant)
	if exited(err, 2) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	fields := strings.Split(strings.TrimSuffix(string(output), "\n"), ":")
	if len(fields) != 7 || fields[0] != a.Tenant || fields[2] != uid || fields[3] != uid || fields[5] != home || fields[6] != tenantShell {
		return false, fmt.Errorf("existing Unix account does not match tenant identity")
	}
	return true, nil
}

func (e *Executor) group(ctx context.Context, a AccountInput) (bool, error) {
	uid, err := a.uid()
	if err != nil {
		return false, err
	}
	if containerMode() {
		return e.containerAccount(a)
	}
	output, err := e.host.run(ctx, "", nil, nil, "getent", "--", "group", a.Tenant)
	if exited(err, 2) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	fields := strings.Split(strings.TrimSuffix(string(output), "\n"), ":")
	if len(fields) != 4 || fields[0] != a.Tenant || fields[2] != uid || fields[3] != "" {
		return false, fmt.Errorf("existing Unix group does not match tenant identity")
	}
	return true, nil
}

func (e *Executor) createLinuxUser(payload json.RawMessage) (string, error) {
	var a AccountInput
	if err := json.Unmarshal(payload, &a); err != nil {
		return "", err
	}
	uid, err := a.uid()
	if err != nil {
		return "", err
	}
	home, err := e.trustedTenantPath(a.Tenant)
	if err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if !containerMode() && !developmentAccounts {
		if err := e.ensureUnixAccount(ctx, a, home, uid); err != nil {
			return "", err
		}
	}
	if containerMode() {
		if _, err := e.containerAccount(a); err != nil {
			return "", err
		}
		if err := e.prepareTenantVolume(ctx, a, initialDiskLimit(a), true); err != nil {
			return "", err
		}
		// Reopen after mounting so os.Root refers to the filesystem on the loop.
		files, err := e.openTenant(a.Tenant, false)
		if err != nil {
			return "", err
		}
		defer files.Close()
		e.files = files
	}
	if err := e.host.chown(e.files, ".", 0, 0); err != nil {
		return "", err
	}
	if err := e.files.Chmod(".", 0755); err != nil {
		return "", err
	}
	// The home is controlled by root. Tenant processes cannot replace these
	// immediate children while the agent applies permissions.
	for _, dir := range []string{"web", "logs", "tmp", ".ssh"} {
		if err := e.files.Mkdir(dir, 0750); err != nil && !os.IsExist(err) {
			return "", err
		}
		info, err := e.files.Lstat(dir)
		if err != nil {
			return "", err
		}
		if !info.IsDir() {
			return "", fmt.Errorf("tenant home entry %s must be a directory", dir)
		}
		owner := int(a.UID)
		if dir == ".ssh" {
			owner = 0
		}
		if err := e.host.chown(e.files, dir, owner, int(a.UID)); err != nil {
			return "", err
		}
		if err := e.files.Chmod(dir, 0750); err != nil {
			return "", err
		}
	}
	if err := ensureClientDir(e.files); err != nil {
		return "", err
	}
	if developmentAccounts && !containerMode() {
		if err := atomicWrite(e.files, ".hostkit/development-uid", []byte(uid), 0600); err != nil {
			return "", err
		}
		return "development tenant directories provisioned (Unix account, quota and SSH skipped)", nil
	}
	if containerMode() {
		err := e.updateContainerAccount(ctx, a, true, false, nil)
		return "container SFTP account provisioned", err
	}
	if err := e.applyDiskQuota(ctx, a, initialDiskLimit(a)); err != nil {
		return "", err
	}
	if err := e.configureSSH(ctx, a.Tenant, nil); err != nil {
		return "", err
	}
	return "Unix account provisioned", nil
}

func (e *Executor) ensureUnixAccount(ctx context.Context, a AccountInput, home, uid string) error {
	if containerMode() {
		return fmt.Errorf("host Unix accounts require systemd host mode")
	}
	if err := e.host.checkChroot(home); err != nil {
		return err
	}
	exists, err := e.account(ctx, a, home)
	if err != nil {
		return err
	}
	group, err := e.group(ctx, a)
	if err != nil {
		return err
	}
	if !group {
		if _, err := e.host.run(ctx, "", nil, nil, "groupadd", "--system", "--gid", uid, "--", a.Tenant); err != nil {
			return err
		}
	}
	if !exists {
		if _, err := e.host.run(ctx, "", nil, nil, "useradd", "--system", "--uid", uid, "--gid", uid, "--home-dir", home, "--no-create-home", "--no-user-group", "--shell", tenantShell, "--groups", "hostkit-sftp", "--", a.Tenant); err != nil {
			return err
		}
	}
	if exists {
		if _, err := e.host.run(ctx, "", nil, nil, "usermod", "--append", "--groups", "hostkit-sftp", "--", a.Tenant); err != nil {
			return err
		}
	}
	return nil
}

func (e *Executor) deleteLinuxUser(payload json.RawMessage) (string, error) {
	var a AccountInput
	if err := json.Unmarshal(payload, &a); err != nil {
		return "", err
	}
	if err := removeTenantCertificates(a.Tenant); err != nil {
		return "", err
	}
	home, err := filepath.Abs(filepath.Join(e.clientsRoot, a.Tenant))
	if err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if containerMode() {
		return "container SFTP account removed", e.updateContainerAccount(ctx, a, false, true, nil)
	}
	exists, err := e.account(ctx, a, home)
	if err != nil {
		return "", err
	}
	group, err := e.group(ctx, a)
	if err != nil {
		return "", err
	}
	if exists || group {
		backend, err := configuredQuota()
		if err != nil {
			return "", err
		}
		uid, err := a.uid()
		if err != nil {
			return "", err
		}
		if err := backend.set(ctx, e.host, home, uid, 0, false); err != nil {
			return "", err
		}
	}
	if exists {
		if _, err := e.host.run(ctx, "", nil, nil, "userdel", "--", a.Tenant); err != nil {
			return "", err
		}
	}
	if group {
		if stillExists, err := e.group(ctx, a); err != nil {
			return "", err
		} else if stillExists {
			if _, err := e.host.run(ctx, "", nil, nil, "groupdel", "--", a.Tenant); err != nil {
				return "", err
			}
		}
	}
	if err := e.removeSSH(ctx, a.Tenant); err != nil {
		return "", err
	}
	root, err := os.OpenRoot(e.clientsRoot)
	if os.IsNotExist(err) {
		return "Unix account removed", nil
	}
	if err != nil {
		return "", err
	}
	defer root.Close()
	info, err := root.Lstat(a.Tenant)
	if os.IsNotExist(err) {
		return "Unix account removed", nil
	}
	if err != nil {
		return "", err
	}
	if !info.IsDir() || !trustedOwner(info) {
		return "", fmt.Errorf("tenant home is not agent-controlled")
	}
	if a.Archive {
		if err := root.Mkdir(".archive", 0700); err != nil && !os.IsExist(err) {
			return "", err
		}
		info, err := root.Lstat(".archive")
		if err != nil || !info.IsDir() || !trustedOwner(info) || info.Mode().Perm() != 0700 {
			return "", fmt.Errorf("invalid archive directory")
		}
		dest := filepath.Join(".archive", a.Tenant)
		if _, err := root.Lstat(dest); !os.IsNotExist(err) {
			return "", fmt.Errorf("archive destination is unavailable")
		}
		err = root.Rename(a.Tenant, dest)
	} else {
		err = root.RemoveAll(a.Tenant)
	}
	return "Unix account removed", err
}

func (e *Executor) rotateSFTPPassword(payload json.RawMessage) (string, error) {
	var req struct {
		AccountInput
		Password string `json:"password"`
	}
	if err := json.Unmarshal(payload, &req); err != nil {
		return "", err
	}
	if len(req.Password) < 12 || containerMode() && len(req.Password) > 1024 || strings.ContainsAny(req.Password, "\r\n\x00") {
		return "", fmt.Errorf("invalid SFTP password")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := e.requireAccount(ctx, req.AccountInput); err != nil {
		return "", err
	}
	if containerMode() {
		hash, err := hashSFTPPassword(req.Password)
		if err != nil {
			return "", err
		}
		return "SFTP password updated", e.updateContainerAccount(ctx, req.AccountInput, false, false, func(account *sftpAccount) {
			account.Hash, account.PasswordAuth = hash, true
		})
	}
	if _, err := e.host.run(ctx, "", strings.NewReader(req.Tenant+":"+req.Password+"\n"), nil, "chpasswd"); err != nil {
		return "", err
	}
	enabled := true
	if err := e.configureSSH(ctx, req.Tenant, &enabled); err != nil {
		return "", err
	}
	return "SFTP password updated", nil
}

func (e *Executor) requireAccount(ctx context.Context, a AccountInput) error {
	if developmentAccounts && !containerMode() {
		uid, err := a.uid()
		if err != nil {
			return err
		}
		if _, err := e.trustedTenantPath(a.Tenant); err != nil {
			return err
		}
		saved, err := e.files.ReadFile(".hostkit/development-uid")
		if err != nil || string(saved) != uid {
			return fmt.Errorf("development tenant identity is missing or mismatched")
		}
		return nil
	}
	home, err := e.trustedTenantPath(a.Tenant)
	if err != nil {
		return err
	}
	exists, err := e.account(ctx, a, home)
	if err != nil {
		return err
	}
	if !exists {
		return fmt.Errorf("tenant Unix account is missing")
	}
	return nil
}

func (e *Executor) setSFTPPasswordAuth(payload json.RawMessage) (string, error) {
	var req struct {
		AccountInput
		Enabled *bool `json:"password_auth_enabled"`
	}
	if err := json.Unmarshal(payload, &req); err != nil {
		return "", err
	}
	if req.Enabled == nil {
		return "", fmt.Errorf("password_auth_enabled is required")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := e.requireAccount(ctx, req.AccountInput); err != nil {
		return "", err
	}
	if containerMode() {
		return "SFTP password authentication updated", e.updateContainerAccount(ctx, req.AccountInput, false, false, func(account *sftpAccount) {
			account.PasswordAuth = *req.Enabled
		})
	}
	return "SFTP password authentication updated", e.configureSSH(ctx, req.Tenant, req.Enabled)
}

func (e *Executor) syncAuthorizedKeys(payload json.RawMessage) (string, error) {
	var req struct {
		AccountInput
		Keys []string `json:"keys"`
	}
	if err := json.Unmarshal(payload, &req); err != nil {
		return "", err
	}
	for _, key := range req.Keys {
		if strings.ContainsAny(key, "\r\n\x00") || !publicKeyLine.MatchString(key) {
			return "", fmt.Errorf("invalid authorized key")
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := e.requireAccount(ctx, req.AccountInput); err != nil {
		return "", err
	}
	if containerMode() {
		return "authorized keys updated", e.updateContainerAccount(ctx, req.AccountInput, false, false, func(account *sftpAccount) {
			account.Keys = req.Keys
		})
	}
	info, err := e.files.Lstat(".ssh")
	if err != nil || !info.IsDir() || !trustedOwner(info) {
		return "", fmt.Errorf("invalid tenant SSH directory")
	}
	body := strings.Join(req.Keys, "\n")
	if body != "" {
		body += "\n"
	}
	// Public keys are readable by sshd when it opens the file as the tenant.
	return "authorized keys updated", atomicWrite(e.files, ".ssh/authorized_keys", []byte(body), 0644)
}

func atomicWrite(root *os.Root, path string, body []byte, mode os.FileMode) error {
	var random [8]byte
	if _, err := rand.Read(random[:]); err != nil {
		return err
	}
	tmp := filepath.Join(filepath.Dir(path), ".hostkit-"+hex.EncodeToString(random[:]))
	file, err := root.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
	if err != nil {
		return err
	}
	defer root.Remove(tmp)
	_, writeErr := file.Write(body)
	returnErr := errors.Join(writeErr, file.Chmod(mode), file.Sync(), file.Close())
	if returnErr != nil {
		return returnErr
	}
	if err := root.Rename(tmp, path); err != nil {
		return err
	}
	directory, err := root.Open(filepath.Dir(path))
	if err != nil {
		return err
	}
	defer directory.Close()
	return directory.Sync()
}

func sshConfigRoot() (*os.Root, error) {
	dir := os.Getenv("HOSTKIT_SSHD_TENANTS_DIR")
	if dir == "" {
		dir = "/etc/ssh/hostkit-tenants"
	}
	if !filepath.IsAbs(dir) {
		return nil, fmt.Errorf("SSH tenant config directory must be absolute")
	}
	info, err := os.Lstat(dir)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() || !trustedOwner(info) {
		return nil, fmt.Errorf("SSH tenant config directory must be agent-controlled")
	}
	return os.OpenRoot(dir)
}

func (e *Executor) reloadSSH(ctx context.Context) error {
	if containerMode() {
		return waitForSFTP(ctx)
	}
	if _, err := e.host.run(ctx, "", nil, nil, "/usr/sbin/sshd", "-t"); err != nil {
		return err
	}
	_, err := e.host.run(ctx, "", nil, nil, "systemctl", "reload", "--", "ssh.service")
	return err
}

func (e *Executor) verifyTenantSSH(ctx context.Context, tenant, password string) error {
	if containerMode() {
		return e.reloadSSH(ctx)
	}
	out, err := e.host.run(ctx, "", nil, nil, "/usr/sbin/sshd", "-T", "-C", "user="+tenant+",host=localhost,addr=127.0.0.1")
	if err != nil {
		return err
	}
	lines := strings.Split(string(out), "\n")
	for _, line := range []string{"chrootdirectory %h", "forcecommand internal-sftp -d /web", "disableforwarding yes", "allowtcpforwarding no", "x11forwarding no", "permittunnel no", "permittty no", "permituserrc no", "kbdinteractiveauthentication no", "pubkeyauthentication yes", "authorizedkeysfile .ssh/authorized_keys", "passwordauthentication " + password, "usepam yes"} {
		if !slices.Contains(lines, line) {
			return fmt.Errorf("sshd has not loaded the expected tenant policy for %s", tenant)
		}
	}
	return nil
}

func (e *Executor) configureSSH(ctx context.Context, tenant string, enabled *bool) error {
	if containerMode() {
		return fmt.Errorf("host sshd policy requires systemd host mode")
	}
	sshPolicyMu.Lock()
	defer sshPolicyMu.Unlock()
	root, err := sshConfigRoot()
	if err != nil {
		return err
	}
	defer root.Close()
	path := tenant + ".conf"
	previous, err := root.ReadFile(path)
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	password := "no"
	if enabled == nil && bytes.Contains(previous, []byte("\n    PasswordAuthentication yes\n")) || enabled != nil && *enabled {
		password = "yes"
	}
	body := fmt.Appendf(nil, "Match User %s\n    ChrootDirectory %%h\n    ForceCommand internal-sftp -d /web\n    AllowTcpForwarding no\n    X11Forwarding no\n    PermitTunnel no\n    DisableForwarding yes\n    PermitTTY no\n    PermitUserRC no\n    KbdInteractiveAuthentication no\n    PubkeyAuthentication yes\n    AuthorizedKeysFile .ssh/authorized_keys\n    PasswordAuthentication %s\nMatch all\n", tenant, password)
	changed := !bytes.Equal(previous, body)
	if changed {
		if err := atomicWrite(root, path, body, 0600); err != nil {
			return err
		}
	}
	err = e.verifyTenantSSH(ctx, tenant, password)
	if err == nil {
		err = e.reloadSSH(ctx)
	}
	if err != nil && changed {
		var rollback error
		if previous == nil {
			rollback = root.Remove(path)
		} else {
			rollback = atomicWrite(root, path, previous, 0600)
		}
		if rollback == nil {
			restoreCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			rollback = e.reloadSSH(restoreCtx)
		}
		return errors.Join(err, rollback)
	}
	return err
}

func (e *Executor) removeSSH(ctx context.Context, tenant string) error {
	if containerMode() {
		return fmt.Errorf("host sshd policy requires systemd host mode")
	}
	sshPolicyMu.Lock()
	defer sshPolicyMu.Unlock()
	root, err := sshConfigRoot()
	if err != nil {
		return err
	}
	defer root.Close()
	path := tenant + ".conf"
	previous, err := root.ReadFile(path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if err := root.Remove(path); err != nil {
		return err
	}
	if err := e.reloadSSH(ctx); err != nil {
		rollback := atomicWrite(root, path, previous, 0600)
		if rollback == nil {
			restoreCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			rollback = e.reloadSSH(restoreCtx)
		}
		return errors.Join(err, rollback)
	}
	return nil
}

func checkChroot(home string) error {
	for dir := home; ; dir = filepath.Dir(dir) {
		info, err := os.Lstat(dir)
		if err != nil {
			return err
		}
		stat, ok := info.Sys().(*syscall.Stat_t)
		if !ok || stat.Uid != 0 || !info.IsDir() || info.Mode().Perm()&0022 != 0 {
			return fmt.Errorf("unsafe SSH chroot directory: %s", dir)
		}
		if dir == filepath.Dir(dir) {
			return nil
		}
	}
}
