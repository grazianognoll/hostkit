package actions

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

func HostMode() string {
	if mode := os.Getenv("HOSTKIT_HOST_MODE"); mode != "" {
		return mode
	}
	return "systemd"
}

func containerMode() bool { return HostMode() == "container" }

var sftpGeneration = regexp.MustCompile(`^generation-[0-9a-f]{32}$`)

type sftpAccount struct {
	UID          int64
	Hash         string
	PasswordAuth bool
	Suspended    bool
	Keys         []string
}

func sftpRoot() (*os.Root, error) {
	dir := os.Getenv("HOSTKIT_SFTP_STATE")
	if dir == "" {
		dir = "/etc/hostkit-sftp"
	}
	info, err := os.Lstat(dir)
	if err != nil || !filepath.IsAbs(dir) || !info.IsDir() || !trustedOwner(info) {
		return nil, fmt.Errorf("SFTP state directory must be agent-controlled")
	}
	return os.OpenRoot(dir)
}

func currentSFTPGeneration(root *os.Root) (string, error) {
	version, err := root.Readlink("current")
	if os.IsNotExist(err) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	if !sftpGeneration.MatchString(version) {
		return "", fmt.Errorf("invalid SFTP generation pointer")
	}
	return version, nil
}

func sftpAccounts(root *os.Root) (map[string]sftpAccount, error) {
	accounts := map[string]sftpAccount{}
	version, err := currentSFTPGeneration(root)
	if err != nil || version == "" {
		return accounts, err
	}
	body, err := root.ReadFile(filepath.Join(version, "accounts.json"))
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(body, &accounts); err != nil {
		return nil, err
	}
	if accounts == nil {
		return nil, fmt.Errorf("invalid SFTP account journal")
	}
	return accounts, nil
}

func validateContainerUID(a AccountInput) error {
	if _, err := a.uid(); err != nil {
		return err
	}
	if a.UID < 20000 || a.UID == 65534 {
		return fmt.Errorf("container SFTP UID is reserved")
	}
	return nil
}

func matchContainerAccount(accounts map[string]sftpAccount, a AccountInput) error {
	for name, account := range accounts {
		if name == a.Tenant && account.UID != a.UID {
			return fmt.Errorf("SFTP account UID mismatch")
		}
		if name != a.Tenant && account.UID == a.UID {
			return fmt.Errorf("SFTP UID is already assigned")
		}
	}
	return nil
}

func (e *Executor) containerAccount(a AccountInput) (bool, error) {
	if err := validateContainerUID(a); err != nil {
		return false, err
	}
	sshPolicyMu.Lock()
	defer sshPolicyMu.Unlock()
	root, err := sftpRoot()
	if err != nil {
		return false, err
	}
	defer root.Close()
	accounts, err := sftpAccounts(root)
	if err != nil {
		return false, err
	}
	_, found := accounts[a.Tenant]
	return found, matchContainerAccount(accounts, a)
}

// Publish complete NSS tables, keys and policy under one atomic generation pointer.
func (e *Executor) updateContainerAccount(ctx context.Context, a AccountInput, create, remove bool, update func(*sftpAccount)) error {
	if !containerMode() {
		return fmt.Errorf("container SFTP account management requires container host mode")
	}
	if err := validateContainerUID(a); err != nil {
		return err
	}
	sshPolicyMu.Lock()
	defer sshPolicyMu.Unlock()
	root, err := sftpRoot()
	if err != nil {
		return err
	}
	defer root.Close()
	accounts, err := sftpAccounts(root)
	if err != nil {
		return err
	}
	account, found := accounts[a.Tenant]
	if err := matchContainerAccount(accounts, a); err != nil {
		return err
	}
	if !found && !create {
		if remove {
			if err := e.reloadSSH(ctx); err != nil {
				return err
			}
			return pruneSFTPGenerations(root)
		}
		return fmt.Errorf("SFTP account is not managed")
	}
	account.UID = a.UID
	if update != nil {
		update(&account)
	}
	accounts[a.Tenant] = account
	var removedUID int64
	if remove {
		delete(accounts, a.Tenant)
		removedUID = a.UID
	}
	if err := e.publishSFTP(root, accounts, removedUID); err != nil {
		return err
	}
	if err := e.verifyTenantSSH(ctx, a.Tenant, strconv.FormatBool(account.PasswordAuth)); err != nil {
		return err
	}
	return pruneSFTPGenerations(root)
}

func pruneSFTPGenerations(root *os.Root) error {
	current, err := currentSFTPGeneration(root)
	if err != nil {
		return err
	}
	entries, err := fs.ReadDir(root.FS(), ".")
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if entry.IsDir() && sftpGeneration.MatchString(entry.Name()) && entry.Name() != current {
			if err := root.RemoveAll(entry.Name()); err != nil {
				return err
			}
		}
	}
	return nil
}

func (e *Executor) publishSFTP(root *os.Root, accounts map[string]sftpAccount, removedUID int64) error {
	var nonce [16]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return err
	}
	version := "generation-" + hex.EncodeToString(nonce[:])
	if err := root.Mkdir(version, 0755); err != nil {
		return err
	}
	next := version + ".link"
	published := false
	defer func() {
		_ = root.Remove(next)
		if !published {
			_ = root.RemoveAll(version)
		}
	}()
	for _, dir := range []string{"keys", "sshd"} {
		if err := root.Mkdir(filepath.Join(version, dir), 0755); err != nil {
			return err
		}
	}
	names := make([]string, 0, len(accounts))
	for name := range accounts {
		names = append(names, name)
	}
	sort.Strings(names)
	if !quotaPath.MatchString(e.clientsRoot) || filepath.Clean(e.clientsRoot) != e.clientsRoot {
		return fmt.Errorf("invalid SFTP clients root")
	}
	var passwd, group, shadow, revoked strings.Builder
	if removedUID != 0 {
		fmt.Fprintln(&revoked, removedUID)
	}
	for _, name := range names {
		account := accounts[name]
		if err := validateLinuxUser(name); err != nil {
			return err
		}
		fmt.Fprintf(&passwd, "%s:x:%d:%d::%s:%s\n", name, account.UID, account.UID, filepath.Join(e.clientsRoot, name), tenantShell)
		fmt.Fprintf(&group, "%s:x:%d:\n", name, account.UID)
		hash := account.Hash
		if hash == "" {
			hash = "*"
		}
		if account.Suspended {
			hash = "!" + hash
			fmt.Fprintln(&revoked, account.UID)
		}
		fmt.Fprintf(&shadow, "%s:%s:1:0:99999:7:::\n", name, hash)
		password, keys := "no", "yes"
		if account.PasswordAuth && !account.Suspended {
			password = "yes"
		}
		if account.Suspended {
			keys = "no"
			account.Keys = nil
		}
		policy := fmt.Sprintf("Match User %s\n    PasswordAuthentication %s\n    PubkeyAuthentication %s\nMatch all\n", name, password, keys)
		if err := atomicWrite(root, filepath.Join(version, "sshd", name+".conf"), []byte(policy), 0644); err != nil {
			return err
		}
		if err := atomicWrite(root, filepath.Join(version, "keys", name), []byte(strings.Join(account.Keys, "\n")+"\n"), 0644); err != nil {
			return err
		}
	}
	journal, err := json.Marshal(accounts)
	if err != nil {
		return err
	}
	for _, file := range []struct {
		name    string
		content []byte
		mode    os.FileMode
	}{
		{"passwd", []byte(passwd.String()), 0644}, {"group", []byte(group.String()), 0644},
		{"shadow", []byte(shadow.String()), 0600}, {"revoked", []byte(revoked.String()), 0600}, {"accounts.json", journal, 0600},
	} {
		if err := atomicWrite(root, filepath.Join(version, file.name), file.content, file.mode); err != nil {
			return err
		}
	}
	if err := root.Symlink(version, next); err != nil {
		return err
	}
	if err := root.Rename(next, "current"); err != nil {
		return err
	}
	published = true
	dir, err := root.Open(".")
	if err != nil {
		return err
	}
	defer dir.Close()
	return dir.Sync()
}

func sftpStatusFile() string {
	if path := os.Getenv("HOSTKIT_SFTP_STATUS"); path != "" {
		return path
	}
	return "/run/hostkit-sftp/loaded"
}

func sftpHealthy(version string) bool {
	path := sftpStatusFile()
	stat, err := os.Stat(path)
	if err != nil || time.Since(stat.ModTime()) > 10*time.Second {
		return false
	}
	data, err := os.ReadFile(path)
	return err == nil && strings.TrimSpace(string(data)) == version
}

func waitForSFTP(ctx context.Context) error {
	root, err := sftpRoot()
	if err != nil {
		return err
	}
	defer root.Close()
	version, err := currentSFTPGeneration(root)
	if err != nil {
		return err
	}
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	for {
		if sftpHealthy(version) {
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("SFTP service did not acknowledge sshd configuration: %w", ctx.Err())
		case <-ticker.C:
		}
	}
}
