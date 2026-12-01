package actions

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sys/unix"
)

const (
	dmsAccounts       = "postfix-accounts.cf"
	dmsAliases        = "postfix-virtual.cf"
	dmsQuotas         = "dovecot-quotas.cf"
	dmsLockedPassword = "{BLF-CRYPT}!"
)

type dmsTenantKey struct{}

type dmsMailbox struct {
	Hash   string
	Quota  int
	Active bool
}

type dmsAlias struct {
	ID     int
	To     string
	Active bool
}

type dmsChange struct {
	File, Address, Before, After string
}

type dmsDomain struct {
	Marker                          string
	Active                          bool
	Quota, MaxMailboxes, MaxAliases int
	NextAlias                       int
	Boxes                           map[string]dmsMailbox
	Aliases                         map[string]dmsAlias
	Pending                         []dmsChange
	Disconnect                      []dmsChange
	Deleting                        bool
}

type dmsBackend struct {
	container, config, data string
	host                    hostCommand
}

func NewDMSBackend(container, config, data string) (MailBackend, error) {
	if !backupSegment.MatchString(container) || !dmsHostPath(config) || !dmsHostPath(data) || config == data ||
		strings.HasPrefix(config, data+"/") || strings.HasPrefix(data, config+"/") {
		return nil, fmt.Errorf("invalid docker-mailserver container or bind mounts")
	}
	return &dmsBackend{container: container, config: config, data: data, host: linuxHost{}}, nil
}

func dmsHostPath(path string) bool {
	return filepath.IsAbs(path) && filepath.Clean(path) == path && path != "/"
}

func (d *dmsBackend) exec(ctx context.Context, args ...string) ([]byte, error) {
	return d.host.run(ctx, "", nil, nil, "docker", append([]string{"exec", "--", d.container}, args...)...)
}

func (d *dmsBackend) verifyMounts(ctx context.Context) error {
	raw, err := d.host.run(ctx, "", nil, nil, "docker", "inspect", "--type=container",
		"--format", `{{index .Config.Labels "org.hostkit.dms.file-provisioner"}} {{json .Mounts}}`, "--", d.container)
	if err != nil {
		return err
	}
	var mounts []struct {
		Type, Source, Destination string
		RW                        bool
	}
	label, body, _ := strings.Cut(string(raw), " ")
	if label != "v1" {
		return fmt.Errorf("DMS container must use the HostKit build of the FILE provisioner")
	}
	if err := json.Unmarshal([]byte(body), &mounts); err != nil {
		return fmt.Errorf("cannot read DMS bind mounts")
	}
	want := map[string]string{"/tmp/docker-mailserver": d.config, "/var/mail": d.data}
	for _, mount := range mounts {
		if mount.Type == "bind" && mount.RW && want[mount.Destination] == mount.Source {
			delete(want, mount.Destination)
		}
	}
	if len(want) != 0 {
		return fmt.Errorf("DMS container bind mounts differ from HOSTKIT_DMS_CONFIG or HOSTKIT_DMS_DATA")
	}
	if err := trustedBackupDir(filepath.Dir(d.data)); err != nil {
		return err
	}
	info, err := os.Lstat(d.data)
	if err != nil || !info.IsDir() {
		return fmt.Errorf("invalid DMS mail data bind mount")
	}
	return nil
}

type dmsFiles struct{ root *os.Root }

func (d *dmsBackend) withFiles(fn func(dmsFiles) error) error {
	if err := trustedBackupDir(d.config); err != nil {
		return err
	}
	root, err := os.OpenRoot(d.config)
	if err != nil {
		return err
	}
	defer root.Close()
	lock, err := root.OpenFile(".hostkit.lock", os.O_CREATE|os.O_RDWR|unix.O_NOFOLLOW, 0600)
	if err != nil {
		return err
	}
	defer lock.Close()
	info, err := lock.Stat()
	if err != nil || !info.Mode().IsRegular() || !trustedOwner(info) {
		return fmt.Errorf("untrusted DMS lock file")
	}
	if err := unix.Flock(int(lock.Fd()), unix.LOCK_EX); err != nil {
		return err
	}
	return fn(dmsFiles{root})
}

func (f dmsFiles) read(name string, mode os.FileMode) (string, error) {
	info, err := f.root.Lstat(name)
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil || !info.Mode().IsRegular() || !trustedOwner(info) || (mode != 0 && info.Mode().Perm() != mode) {
		return "", fmt.Errorf("untrusted DMS file %s", name)
	}
	file, err := f.root.OpenFile(name, os.O_RDONLY|unix.O_NOFOLLOW, 0)
	if err != nil {
		return "", err
	}
	defer file.Close()
	const limit = 32 << 20
	raw, err := io.ReadAll(io.LimitReader(file, limit+1))
	if err != nil || len(raw) > limit {
		return "", fmt.Errorf("cannot read DMS file %s", name)
	}
	return string(raw), nil
}

func dmsStateFile(domain string) string {
	return fmt.Sprintf(".hostkit-domain-%x.json", sha256.Sum256([]byte(domain)))
}

func (f dmsFiles) domain(domain string) (*dmsDomain, error) {
	if err := validateHostname(domain); err != nil {
		return nil, err
	}
	raw, err := f.read(dmsStateFile(domain), 0600)
	if err != nil {
		return nil, err
	}
	if raw == "" {
		if _, err := f.root.Lstat(dmsStateFile(domain)); errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, fmt.Errorf("invalid empty DMS ownership state")
	}
	var state dmsDomain
	if json.Unmarshal([]byte(raw), &state) != nil || state.Boxes == nil || state.Aliases == nil || state.Marker == "" {
		return nil, fmt.Errorf("invalid DMS ownership state")
	}
	return &state, nil
}

func (f dmsFiles) save(domain string, state *dmsDomain) error {
	body, err := json.Marshal(state)
	if err != nil {
		return err
	}
	return atomicWrite(f.root, dmsStateFile(domain), body, 0600)
}

func dmsLineKey(file, line string) string {
	line = strings.TrimSpace(line)
	if line == "" || strings.HasPrefix(line, "#") {
		return ""
	}
	switch file {
	case dmsAccounts:
		key, _, _ := strings.Cut(line, "|")
		return strings.TrimSpace(key)
	case dmsQuotas:
		key, _, _ := strings.Cut(line, ":")
		return strings.TrimSpace(key)
	default:
		return strings.Fields(line)[0]
	}
}

func (f dmsFiles) lines(file string) ([]string, error) {
	raw, err := f.read(file, 0)
	return strings.Split(strings.TrimSuffix(raw, "\n"), "\n"), err
}

func dmsFindLine(file string, lines []string, address string) (int, string, error) {
	index, found := -1, ""
	for i, line := range lines {
		if !strings.EqualFold(dmsLineKey(file, line), address) {
			continue
		}
		if index >= 0 {
			return -1, "", fmt.Errorf("duplicate DMS entry for %s", address)
		}
		index, found = i, line
	}
	return index, found, nil
}

func (f dmsFiles) requireLine(file, address, expected string) error {
	lines, err := f.lines(file)
	if err != nil {
		return err
	}
	_, actual, err := dmsFindLine(file, lines, address)
	if err != nil {
		return err
	}
	if actual != expected {
		return fmt.Errorf("%w: DMS %s entry for %s differs from HostKit ownership state", ErrScope, file, address)
	}
	return nil
}

// Persist progress at each step so provisioning can lock a new account,
// install its quota, and enable authentication in that order across retries.
func (d *dmsBackend) apply(ctx context.Context, f dmsFiles, domain string, state *dmsDomain) error {
	for len(state.Pending) != 0 {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := d.applyChange(ctx, f, domain, state.Pending[0]); err != nil {
			return err
		}
		state.Pending = state.Pending[1:]
		if err := f.save(domain, state); err != nil {
			return err
		}
	}
	if len(state.Disconnect) != 0 {
		for _, change := range state.Disconnect {
			if err := d.disconnect(ctx, change); err != nil {
				return err
			}
		}
		state.Disconnect = nil
		if err := f.save(domain, state); err != nil {
			return err
		}
	}
	if state.Deleting {
		return f.root.Remove(dmsStateFile(domain))
	}
	return nil
}

func (d *dmsBackend) applyChange(ctx context.Context, f dmsFiles, domain string, change dmsChange) error {
	addressDomain, err := dmsAddress(change.Address, change.File == dmsAliases)
	if err != nil || addressDomain != domain {
		return ErrScope
	}
	switch change.File {
	case dmsAccounts, dmsAliases, dmsQuotas:
	default:
		return fmt.Errorf("invalid DMS journal file")
	}
	lines, err := f.lines(change.File)
	if err != nil {
		return err
	}
	index, current, err := dmsFindLine(change.File, lines, change.Address)
	if err != nil || current == change.After {
		return err
	}
	if current != change.Before {
		return fmt.Errorf("%w: DMS entry for %s changed outside HostKit", ErrScope, change.Address)
	}
	if change.File == dmsQuotas {
		args := []string{"setup", "quota", "del", change.Address}
		if change.After != "" {
			_, size, _ := strings.Cut(change.After, ":")
			args = []string{"setup", "quota", "set", change.Address, size}
		}
		if _, err := d.exec(ctx, args...); err != nil {
			return err
		}
		return f.requireLine(change.File, change.Address, change.After)
	}
	switch {
	case index >= 0 && change.After == "":
		lines = append(lines[:index], lines[index+1:]...)
	case index >= 0:
		lines[index] = change.After
	case len(lines) == 1 && lines[0] == "":
		lines[0] = change.After
	default:
		lines = append(lines, change.After)
	}
	body := strings.Join(lines, "\n")
	if body != "" {
		body += "\n"
	}
	return atomicWrite(f.root, change.File, []byte(body), 0600)
}

func (d *dmsBackend) disconnect(ctx context.Context, change dmsChange) error {
	mode := "disabled"
	if change.After == "" {
		mode = "removed"
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	// Verify that the change detector has rebuilt the runtime userdb without
	// reading password hashes out of the container.
	const probe = `
		tolower($1) == account { found = 1; if ($2 != "{BLF-CRYPT}!") unlocked = 1 }
		END { if ((mode == "removed" && !found) || (mode == "disabled" && found && !unlocked)) print "ready" }
	`
	ticker := time.NewTicker(250 * time.Millisecond)
	defer ticker.Stop()
	for {
		out, err := d.exec(ctx, "awk", "-F", ":", "-v", "account="+change.Address, "-v", "mode="+mode, probe, "/etc/dovecot/userdb")
		if err != nil {
			return err
		}
		if strings.TrimSpace(string(out)) == "ready" {
			break
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("DMS change detector did not settle for %s: %w", change.Address, ctx.Err())
		case <-ticker.C:
		}
	}
	if _, err := d.exec(ctx, "doveadm", "auth", "cache", "flush", change.Address); err != nil {
		return err
	}
	_, err := d.exec(ctx, "doveadm", "kick", "--", change.Address)
	return err
}

func (d *dmsBackend) owned(ctx context.Context, f dmsFiles, domain string) (*dmsDomain, error) {
	state, err := f.domain(domain)
	if err != nil || state == nil {
		return state, err
	}
	tenant, _ := ctx.Value(dmsTenantKey{}).(string)
	if validateLinuxUser(tenant) != nil || !strings.HasPrefix(state.Marker, "HostKit tenant "+tenant+" domain ") {
		return nil, fmt.Errorf("%w: DMS domain belongs to another tenant", ErrScope)
	}
	if len(state.Pending) != 0 || len(state.Disconnect) != 0 {
		if err := d.verifyMounts(ctx); err != nil {
			return nil, err
		}
	}
	if err := d.apply(ctx, f, domain, state); err != nil {
		return nil, err
	}
	if state.Deleting {
		return nil, nil
	}
	return state, nil
}

func (d *dmsBackend) withDomain(ctx context.Context, domain string, fn func(dmsFiles, *dmsDomain) error) error {
	return d.withFiles(func(f dmsFiles) error {
		state, err := d.owned(ctx, f, domain)
		if err != nil {
			return err
		}
		if state == nil {
			return fmt.Errorf("%w: missing DMS domain reservation", ErrScope)
		}
		return fn(f, state)
	})
}

func (d *dmsBackend) commit(ctx context.Context, f dmsFiles, domain string, state *dmsDomain, changes ...dmsChange) error {
	type target struct{ file, address string }
	planned := make(map[target]string, len(changes))
	for _, change := range changes {
		key := target{change.File, change.Address}
		if previous, ok := planned[key]; ok {
			if previous != change.Before {
				return fmt.Errorf("inconsistent DMS journal changes")
			}
		} else if err := f.requireLine(change.File, change.Address, change.Before); err != nil {
			return err
		}
		planned[key] = change.After
		if change.File == dmsAccounts && change.Before != "" && change.Before != change.After &&
			(change.After == "" || strings.HasSuffix(change.After, "|"+dmsLockedPassword)) &&
			!strings.Contains(change.Before, "|"+dmsLockedPassword) {
			state.Disconnect = append(state.Disconnect, change)
		}
	}
	if len(changes) != 0 {
		if err := d.verifyMounts(ctx); err != nil {
			return err
		}
	}
	state.Pending = changes
	if err := f.save(domain, state); err != nil {
		return err
	}
	return d.apply(ctx, f, domain, state)
}

func dmsAccountLine(address string, box dmsMailbox, domainActive bool) string {
	if box.Hash == "" {
		return ""
	}
	hash := dmsLockedPassword
	if box.Active && domainActive {
		hash = box.Hash
	}
	return address + "|" + hash
}

func dmsQuotaLine(address string, box dmsMailbox) string {
	if box.Quota == 0 {
		return ""
	}
	return address + ":" + strconv.Itoa(box.Quota) + "M"
}

func dmsAliasLine(address string, alias dmsAlias, domainActive bool) string {
	if !alias.Active || !domainActive {
		return ""
	}
	return address + " " + alias.To
}
