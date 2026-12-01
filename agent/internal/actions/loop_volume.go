package actions

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
)

const minLoopMB = 16

var loopDevice = regexp.MustCompile(`^/dev/loop[0-9]+$`)

type loopVolumes struct {
	mu          sync.Mutex
	root        string
	status      string
	propagation bool
	sparse      bool
	unavailable int
}

func volumeRoot() string {
	if root := os.Getenv("HOSTKIT_VOLUME_ROOT"); root != "" {
		return root
	}
	return "/var/lib/hostkit/volumes"
}

func initialDiskLimit(a AccountInput) int64 {
	if a.DiskLimitMB == 0 {
		return 10240
	}
	return a.DiskLimitMB
}

// PrepareHost runs before accepting requests, including on restarts after the
// kernel loses its mount table. Existing images never enroll as measured data.
func (e *Executor) PrepareHost(ctx context.Context) error {
	if HostMode() != "systemd" && !containerMode() {
		return fmt.Errorf("HOSTKIT_HOST_MODE must be systemd or container")
	}
	if !containerMode() {
		return nil
	}
	if _, err := configuredQuota(); err != nil {
		return err
	}
	q := &loopVolumes{root: volumeRoot(), status: "loop devices and mount capabilities not enabled", sparse: os.Getenv("HOSTKIT_LOOP_SPARSE") == "1"}
	e.loops = q
	for _, path := range []string{q.root, e.clientsRoot} {
		if !quotaPath.MatchString(path) || filepath.Clean(path) != path || path == "/" {
			return fmt.Errorf("loop and client roots must be clean absolute directories")
		}
		if err := e.host.checkChroot(path); err != nil {
			return err
		}
	}
	if q.root == e.clientsRoot || strings.HasPrefix(q.root, e.clientsRoot+"/") || strings.HasPrefix(e.clientsRoot, q.root+"/") {
		return fmt.Errorf("loop and client roots must be separate")
	}
	propagation, err := e.host.run(ctx, "", nil, nil, "findmnt", "-nro", "PROPAGATION", "--mountpoint", e.clientsRoot)
	q.propagation = err == nil && slices.Contains(strings.Split(strings.TrimSpace(string(propagation)), ","), "shared")
	if os.Getenv("HOSTKIT_QUOTA_BACKEND") == "measure" {
		q.status = "measurement explicitly configured"
	} else if os.Getenv("HOSTKIT_LOOP_ENABLED") == "1" {
		q.status = "clients root mount does not have shared propagation"
		if q.propagation {
			q.status = "loop mount probe failed (check device mappings, free loops and mount permissions)"
			if err := q.probe(ctx, e.host, e.clientsRoot); err == nil {
				q.status = "ok"
			} else {
				slog.Warn("loop quota probe failed", "error", err)
				var command commandError
				if errors.As(err, &command) {
					q.status = "loop mount probe failed: " + command.Error()
				}
			}
		}
	}
	entries, err := os.ReadDir(q.root)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		tenant, ok := strings.CutSuffix(entry.Name(), ".img")
		if !ok || validateLinuxUser(tenant) != nil {
			continue
		}
		home := filepath.Join(e.clientsRoot, tenant)
		image := filepath.Join(q.root, entry.Name())
		err := e.host.checkChroot(home)
		if err == nil && q.status == "ok" {
			err = q.ensureMounted(ctx, e.host, home, image)
		} else if err == nil {
			// Preserve existing hard limits if the filesystem is still visible.
			var device string
			device, err = q.mounted(ctx, e.host, home, image)
			if err == nil && device == "" {
				err = fmt.Errorf("loop mounting is unavailable")
			}
		}
		if err != nil {
			q.unavailable++
			slog.Warn("tenant volume unavailable", "tenant", tenant, "error", err)
		}
	}
	return nil
}

func (q *loopVolumes) probe(ctx context.Context, host hostCommand, clients string) error {
	dir, err := os.MkdirTemp(clients, ".loop-probe-")
	if err != nil {
		return err
	}
	defer os.Remove(dir)
	img, err := os.CreateTemp(q.root, ".loop-probe-")
	if err != nil {
		return err
	}
	image := img.Name()
	defer os.Remove(image)
	if err := img.Close(); err != nil {
		return err
	}
	if err := q.format(ctx, host, image, minLoopMB); err != nil {
		return err
	}
	if err := q.ensureMounted(ctx, host, dir, image); err != nil {
		return err
	}
	_, err = host.run(ctx, "", nil, nil, "umount", "--", dir)
	return err
}

func loopImageInfo(image string) (os.FileInfo, error) {
	info, err := os.Lstat(image)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || !trustedOwner(info) || info.Mode().Perm() != 0600 {
		return nil, fmt.Errorf("unsafe tenant volume image")
	}
	return info, nil
}

func (q *loopVolumes) format(ctx context.Context, host hostCommand, image string, limit int64) error {
	if err := q.allocate(ctx, host, image, limit); err != nil {
		return err
	}
	_, err := host.run(ctx, "", nil, nil, "mkfs.ext4", "-q", "-m", "0", "-F", "--", image)
	return err
}

func (q *loopVolumes) allocate(ctx context.Context, host hostCommand, image string, limit int64) error {
	if q.sparse {
		return os.Truncate(image, limit*1024*1024)
	}
	_, err := host.run(ctx, "", nil, nil, "fallocate", "--length", strconv.FormatInt(limit*1024*1024, 10), "--", image)
	return err
}

func (q *loopVolumes) mounted(ctx context.Context, host hostCommand, home, image string) (string, error) {
	out, err := host.run(ctx, "", nil, nil, "findmnt", "-nro", "SOURCE,FSTYPE", "--mountpoint", home)
	if exited(err, 1) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	fields := strings.Fields(string(out))
	if len(fields) != 2 || fields[1] != "ext4" || !loopDevice.MatchString(fields[0]) {
		return "", fmt.Errorf("unexpected filesystem at tenant mount")
	}
	out, err = host.run(ctx, "", nil, nil, "losetup", "--list", "--noheadings", "--output", "NAME", "--associated", image)
	if err != nil || !slices.Contains(strings.Fields(string(out)), fields[0]) {
		return "", fmt.Errorf("tenant mount does not match its volume image")
	}
	return fields[0], nil
}

func (q *loopVolumes) ensureMounted(ctx context.Context, host hostCommand, home, image string) error {
	if _, err := loopImageInfo(image); err != nil {
		return err
	}
	if dev, err := q.mounted(ctx, host, home, image); dev != "" || err != nil {
		return err
	}
	entries, err := os.ReadDir(home)
	if err != nil {
		return err
	}
	if len(entries) != 0 {
		return fmt.Errorf("refusing to mount over existing tenant data")
	}
	out, err := host.run(ctx, "", nil, nil, "losetup", "--find", "--show", "--nooverlap", "--", image)
	if err != nil {
		return err
	}
	dev := strings.TrimSpace(string(out))
	if !loopDevice.MatchString(dev) {
		return fmt.Errorf("invalid loop device")
	}
	_, mountErr := host.run(ctx, "", nil, nil, "mount", "-t", "ext4", "-o", "nodev,nosuid", "--", dev, home)
	// Linux defers detachment while the device remains mounted.
	_, detachErr := host.run(context.WithoutCancel(ctx), "", nil, nil, "losetup", "--detach", dev)
	if mountErr != nil {
		return mountErr
	}
	if detachErr != nil {
		_, unmountErr := host.run(context.WithoutCancel(ctx), "", nil, nil, "umount", "--", home)
		return errors.Join(detachErr, unmountErr)
	}
	return nil
}

func (e *Executor) prepareTenantVolume(ctx context.Context, a AccountInput, limit int64, create bool) error {
	if _, err := a.uid(); err != nil {
		return err
	}
	if limit < 1 || limit > maxDiskMB {
		return fmt.Errorf("invalid tenant disk limit")
	}
	q := e.loops
	if q == nil {
		return fmt.Errorf("container volume manager is not initialized")
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	home := filepath.Join(e.clientsRoot, a.Tenant)
	if err := e.host.checkChroot(home); err != nil {
		return err
	}
	image := filepath.Join(q.root, a.Tenant+".img")
	info, err := loopImageInfo(image)
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	if q.status != "ok" {
		if info != nil {
			return fmt.Errorf("existing hard quota volume is unavailable")
		}
		return nil
	}
	if limit < minLoopMB {
		return fmt.Errorf("loop volume must be at least %d MiB", minLoopMB)
	}
	if info == nil {
		if !create {
			return fmt.Errorf("existing measured data requires offline migration to a loop volume")
		}
		entries, err := os.ReadDir(home)
		if err != nil {
			return err
		}
		if len(entries) != 0 {
			return fmt.Errorf("refusing to cover existing tenant data with a loop volume")
		}
		temp, err := os.CreateTemp(q.root, ".volume-")
		if err != nil {
			return err
		}
		defer os.Remove(temp.Name())
		if err := temp.Close(); err != nil {
			return err
		}
		if err := q.format(ctx, e.host, temp.Name(), limit); err != nil {
			return err
		}
		if err := os.Rename(temp.Name(), image); err != nil {
			return err
		}
		return q.ensureMounted(ctx, e.host, home, image)
	}
	if err := q.ensureMounted(ctx, e.host, home, image); err != nil {
		return err
	}
	if create {
		return nil
	}
	if limit*1024*1024 < info.Size() {
		return fmt.Errorf("reducing a loop quota requires an offline filesystem migration")
	}
	dev, err := q.mounted(ctx, e.host, home, image)
	if err != nil || dev == "" {
		return fmt.Errorf("tenant loop mount unavailable")
	}
	if limit*1024*1024 > info.Size() {
		if err := q.allocate(ctx, e.host, image, limit); err != nil {
			return err
		}
	}
	if _, err := e.host.run(ctx, "", nil, nil, "losetup", "--set-capacity", dev); err != nil {
		return err
	}
	_, err = e.host.run(ctx, "", nil, nil, "resize2fs", "--", dev)
	return err
}

func (e *Executor) checkTenantVolume(ctx context.Context, tenant string) error {
	q := e.loops
	if q == nil {
		return fmt.Errorf("container volume manager is not initialized")
	}
	image := filepath.Join(q.root, tenant+".img")
	if _, err := loopImageInfo(image); os.IsNotExist(err) {
		return nil
	} else if err != nil {
		return err
	}
	home := filepath.Join(e.clientsRoot, tenant)
	dev, err := q.mounted(ctx, e.host, home, image)
	if err != nil || dev == "" {
		return fmt.Errorf("tenant hard quota volume is unavailable")
	}
	return nil
}

func (e *Executor) tenantHasLoopImage(tenant string) bool {
	if !containerMode() || e.loops == nil {
		return false
	}
	_, err := loopImageInfo(filepath.Join(e.loops.root, tenant+".img"))
	return err == nil
}
