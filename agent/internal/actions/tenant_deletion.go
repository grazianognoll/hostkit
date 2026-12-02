package actions

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

const (
	ActionTenantEraseInventory    = "tenant_deletion_inventory"
	ActionTenantDeletionSuspend   = "tenant_deletion_suspend"
	ActionTenantErase             = "tenant_erase_host"
	ActionBackupPurge             = "backup_purge"
	ActionBackupDeletionInventory = "backup_deletion_inventory"
)

func (e *Executor) eraseTenantHost(ctx context.Context, tenant string, payload json.RawMessage) (string, error) {
	var req struct {
		AccountInput
		JobID int64   `json:"job_id"`
		Sites []int64 `json:"sites"`
	}
	if err := json.Unmarshal(payload, &req); err != nil {
		return "", err
	}
	if _, err := req.uid(); err != nil {
		return "", err
	}
	if req.Tenant != tenant || req.Archive || req.JobID <= 0 {
		return "", ErrScope
	}
	for _, id := range req.Sites {
		if id <= 0 {
			return "", fmt.Errorf("invalid site identifier")
		}
	}
	clients, err := os.OpenRoot(e.clientsRoot)
	if err != nil {
		return "", err
	}
	defer clients.Close()
	rootInfo, err := os.Lstat(e.clientsRoot)
	opened, openErr := clients.Stat(".")
	if err != nil || openErr != nil || !rootInfo.IsDir() || !trustedOwner(rootInfo) || !os.SameFile(rootInfo, opened) {
		return "", fmt.Errorf("untrusted clients root")
	}
	home, err := filepath.Abs(filepath.Join(e.clientsRoot, tenant))
	if err != nil {
		return "", err
	}
	files, err := e.openTenant(tenant, false)
	if err != nil && !os.IsNotExist(err) {
		return "", err
	}
	// The marker lives outside the tenant mount so a replay can continue after
	// unmounting the image or removing the account and home.
	marker := ".hostkit-erased-" + tenant
	err = e.prepareTenantErase(ctx, clients, files, marker, tenant, req.JobID, req.Sites)
	if files != nil {
		// An open directory descriptor would keep the quota filesystem busy.
		closeErr := files.Close()
		if err == nil {
			err = closeErr
		}
	}
	if err != nil {
		return "", err
	}
	if err := e.checkTenantEraseMounts(ctx, home); err != nil {
		return "", err
	}
	if _, err := e.deleteLinuxUser(payload); err != nil {
		return "", err
	}
	if containerMode() {
		if err := e.eraseTenantVolume(ctx, tenant, home); err != nil {
			return "", err
		}
	}

	if err := removeTenantHome(e.clientsRoot, tenant); err != nil {
		return "", err
	}
	archive := filepath.Join(e.clientsRoot, ".archive")
	if _, err := clients.Lstat(filepath.Join(".archive", tenant)); err == nil {
		if err := e.checkTenantEraseMounts(ctx, filepath.Join(archive, tenant)); err != nil {
			return "", err
		}
		if err := removeTenantHome(archive, tenant); err != nil {
			return "", err
		}
	} else if !os.IsNotExist(err) {
		return "", err
	}
	return "tenant host resources removed", nil
}

func (e *Executor) prepareTenantErase(ctx context.Context, clients, files *os.Root, marker, tenant string, jobID int64, sites []int64) error {
	identity := strconv.FormatInt(jobID, 10) + "\n"
	info, err := clients.Lstat(marker)
	if err == nil {
		if !info.Mode().IsRegular() || !trustedOwner(info) || info.Size() != int64(len(identity)) {
			return fmt.Errorf("invalid host deletion marker")
		}
		raw, err := clients.ReadFile(marker)
		if err != nil {
			return err
		}
		if string(raw) != identity {
			return fmt.Errorf("host deletion marker belongs to a different job")
		}
		return nil
	}
	if !os.IsNotExist(err) {
		return err
	}
	if files == nil {
		return fmt.Errorf("suspended tenant home is missing")
	}
	state, err := readSuspension(files)
	if err != nil {
		return err
	}
	if !state.Blocked || !state.Complete || state.JobID != jobID {
		return fmt.Errorf("completed tenant suspension is required")
	}
	scoped := *e
	scoped.files = files
	ids, err := scoped.tenantContainers(ctx, tenant)
	if err != nil {
		return err
	}
	for _, id := range ids {
		if !containerIDPattern.MatchString(id) {
			return fmt.Errorf("invalid tenant container ID")
		}
		if _, err := e.host.run(ctx, "", nil, nil, "docker", "rm", "--force", "--volumes", "--", id); err != nil {
			return err
		}
	}
	if err := e.eraseComposeNetworks(ctx, tenant); err != nil {
		return err
	}
	for _, id := range sites {
		if err := e.removeSiteNetworks(ctx, tenant, id); err != nil {
			return err
		}
	}
	return atomicWrite(clients, marker, []byte(identity), 0600)
}

func (e *Executor) eraseTenantVolume(ctx context.Context, tenant, home string) error {
	if e.loops == nil {
		return fmt.Errorf("container volume manager is unavailable")
	}
	root, err := os.OpenRoot(e.loops.root)
	if err != nil {
		return err
	}
	defer root.Close()
	name := tenant + ".img"
	image := filepath.Join(e.loops.root, name)
	if _, err := loopImageInfo(image); os.IsNotExist(err) {
		return nil
	} else if err != nil {
		return err
	}
	dev, err := e.loops.mounted(ctx, e.host, home, image)
	if err != nil {
		return err
	}
	if dev != "" {
		if _, err := e.host.run(ctx, "", nil, nil, "umount", "--", home); err != nil {
			return err
		}
	}
	out, err := e.host.run(ctx, "", nil, nil, "losetup", "--list", "--noheadings", "--output", "NAME", "--associated", image)
	if err != nil {
		return err
	}
	for _, device := range strings.Fields(string(out)) {
		if !loopDevice.MatchString(device) {
			return fmt.Errorf("invalid loop device")
		}
		if _, err := e.host.run(ctx, "", nil, nil, "losetup", "--detach", "--", device); err != nil {
			return err
		}
	}
	return root.Remove(name)
}

func removeTenantHome(directory, tenant string) error {
	if err := validateLinuxUser(tenant); err != nil {
		return err
	}
	info, err := os.Lstat(directory)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if !info.IsDir() || !trustedOwner(info) {
		return fmt.Errorf("untrusted clients root")
	}
	root, err := os.OpenRoot(directory)
	if err != nil {
		return err
	}
	defer root.Close()
	info, err = root.Lstat(tenant)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if !info.IsDir() || !trustedOwner(info) {
		return fmt.Errorf("untrusted tenant home")
	}
	return root.RemoveAll(tenant)
}

func (e *Executor) eraseComposeNetworks(ctx context.Context, tenant string) error {
	const projectLabel = "com.docker.compose.project"
	const networkLabel = "com.docker.compose.network"
	raw, err := e.dockerNetwork(ctx, "ls", "--no-trunc", "--filter", "label="+projectLabel+"="+tenant, "--format", "{{.ID}}")
	if err != nil {
		return err
	}
	for _, id := range strings.Fields(string(raw)) {
		if !containerIDPattern.MatchString(id) {
			return fmt.Errorf("invalid tenant network identifier")
		}
		data, err := e.dockerNetwork(ctx, "inspect", "--format", "{{json .}}", "--", id)
		if err != nil {
			return err
		}
		var network struct {
			ID     string `json:"Id"`
			Name   string
			Labels map[string]string
		}
		if json.Unmarshal(data, &network) != nil || network.ID != id || network.Labels[projectLabel] != tenant ||
			!dockerContainerName.MatchString(network.Labels[networkLabel]) || network.Name != tenant+"_"+network.Labels[networkLabel] {
			return fmt.Errorf("Docker Compose network ownership mismatch")
		}
		if _, err := e.dockerNetwork(ctx, "rm", "--", id); err != nil {
			return err
		}
	}
	return nil
}

// The tenant's managed container quota volume is the only expected mount.
// Refuse nested or foreign mounts so file deletion cannot cross into them.
func (e *Executor) checkTenantEraseMounts(ctx context.Context, home string) error {
	raw, err := e.host.run(ctx, "", nil, nil, "findmnt", "--json", "--list", "--output", "TARGET")
	if err != nil {
		return err
	}
	var mounts struct {
		Filesystems []struct{ Target string }
	}
	if err := json.Unmarshal(raw, &mounts); err != nil {
		return err
	}
	for _, mount := range mounts.Filesystems {
		if strings.HasPrefix(mount.Target, home+"/") || (mount.Target == home && (!containerMode() || !e.tenantHasLoopImage(filepath.Base(home)))) {
			return fmt.Errorf("unexpected mount in tenant home")
		}
	}
	return nil
}

func (e *Executor) tenantEraseInventory(ctx context.Context, tenant string, payload json.RawMessage) (string, error) {
	var req AccountInput
	if err := json.Unmarshal(payload, &req); err != nil {
		return "", err
	}
	if _, err := req.uid(); err != nil {
		return "", err
	}
	if req.Tenant != tenant {
		return "", ErrScope
	}
	items := map[string][]string{"containers": {}, "imported TLS pairs": {}}
	files, err := e.openTenant(tenant, false)
	if err == nil {
		defer files.Close()
		scoped := *e
		scoped.files = files
		ids, err := scoped.tenantContainers(ctx, tenant)
		if err != nil {
			return "", err
		}
		for _, id := range ids {
			if !containerIDPattern.MatchString(id) {
				return "", fmt.Errorf("invalid tenant container ID")
			}
			items["containers"] = append(items["containers"], id)
		}
		hosts, err := tenantTLSInventory(files)
		if err != nil {
			return "", err
		}
		items["imported TLS pairs"] = hosts
	} else if !os.IsNotExist(err) {
		return "", err
	}

	raw, err := json.Marshal(items)
	return string(raw), err
}

func tenantTLSInventory(files *os.Root) ([]string, error) {
	items := []string{}
	info, err := files.Lstat(".hostkit")
	if os.IsNotExist(err) {
		return items, nil
	}
	if err != nil || !info.IsDir() || !trustedOwner(info) {
		return nil, fmt.Errorf("invalid tenant state directory")
	}
	dir, err := files.Open(".hostkit")
	if err != nil {
		return nil, err
	}
	defer dir.Close()
	names, err := dir.Readdirnames(-1)
	if err != nil {
		return nil, err
	}
	for _, name := range names {
		raw, ok := strings.CutPrefix(name, "tls-site-")
		if !ok {
			continue
		}
		id, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || id <= 0 || tlsSiteStorage(id) != filepath.Join(".hostkit", name) {
			return nil, fmt.Errorf("invalid tenant TLS directory")
		}
		path := tlsSiteStorage(id)
		info, err := files.Lstat(path)
		if err != nil || !info.IsDir() || !trustedOwner(info) {
			return nil, fmt.Errorf("invalid tenant TLS directory")
		}
		certs, err := files.Open(path)
		if err != nil {
			return nil, err
		}
		hosts, err := certs.Readdirnames(-1)
		certs.Close()
		if err != nil {
			return nil, err
		}
		for _, host := range hosts {
			if validateHostname(host) != nil {
				return nil, fmt.Errorf("invalid tenant certificate name")
			}
			items = append(items, host)
		}
	}
	slices.Sort(items)
	return items, nil
}
