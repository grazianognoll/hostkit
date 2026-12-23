package actions

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

const maxDiskMB = 1048576
const quotaTimeout = 30 * time.Second
const loopQuotaTimeout = 2 * time.Minute

var quotaDirs = []string{"web", "logs", "tmp"}

type quotaBackend interface {
	set(context.Context, hostCommand, string, string, int64, bool) error
}

type measureQuota struct{}

func (measureQuota) set(context.Context, hostCommand, string, string, int64, bool) error {
	return nil
}

type linuxQuota struct {
	filesystem string
	mount      string
}

var quotaPath = regexp.MustCompile(`^/[a-zA-Z0-9_./-]*$`)

func configuredQuota() (quotaBackend, error) {
	if containerMode() {
		switch os.Getenv("HOSTKIT_QUOTA_BACKEND") {
		case "", "loop", "measure":
			return measureQuota{}, nil // Loop enrollment uses the volume manager.
		default:
			return nil, fmt.Errorf("container mode supports only loop or measure quota")
		}
	}
	mode := os.Getenv("HOSTKIT_QUOTA_BACKEND")
	switch mode {
	case "", "none", "measure":
		return measureQuota{}, nil
	case "linux", "xfs", "ext4":
		if mode == "linux" {
			mode = os.Getenv("HOSTKIT_QUOTA_FILESYSTEM")
			if mode != "xfs" && mode != "ext4" {
				return nil, fmt.Errorf("HOSTKIT_QUOTA_FILESYSTEM must be xfs or ext4")
			}
		}
		mount := os.Getenv("HOSTKIT_QUOTA_MOUNT")
		if !quotaPath.MatchString(mount) || filepath.Clean(mount) != mount {
			return nil, fmt.Errorf("HOSTKIT_QUOTA_MOUNT must be a clean absolute mount path")
		}
		return linuxQuota{mode, mount}, nil
	default:
		return nil, fmt.Errorf("invalid HOSTKIT_QUOTA_BACKEND")
	}
}

func (q linuxQuota) set(ctx context.Context, host hostCommand, home, uid string, limit int64, initialize bool) error {
	relative, err := filepath.Rel(q.mount, home)
	if err != nil || relative == "." || relative == ".." || strings.HasPrefix(relative, "../") ||
		filepath.Clean(home) != home || !quotaPath.MatchString(home) {
		return fmt.Errorf("unsupported quota home path")
	}
	id, err := strconv.ParseInt(uid, 10, 32)
	if err != nil || id < 1000 || strconv.FormatInt(id, 10) != uid || limit < 0 || limit > maxDiskMB || initialize && limit == 0 {
		return fmt.Errorf("invalid Linux quota assignment")
	}
	target := home
	if limit == 0 {
		target = q.mount
	}
	output, err := host.run(ctx, "", nil, nil, "findmnt", "-nro", "TARGET,FSTYPE,OPTIONS", "--target", target)
	if err != nil {
		return err
	}
	mount := strings.Fields(string(output))
	if len(mount) != 3 || mount[0] != q.mount || mount[1] != q.filesystem {
		return fmt.Errorf("tenant quota filesystem does not match configured mount")
	}
	options := strings.Split(mount[2], ",")
	project := slices.Contains(options, "prjquota") || slices.Contains(options, "pquota")
	if q.filesystem == "xfs" {
		if !project {
			return fmt.Errorf("XFS project quota enforcement requires prjquota")
		}
		if initialize {
			paths := " -p " + home
			for _, dir := range quotaDirs {
				paths += " -p " + filepath.Join(home, dir)
			}
			cmd := "project -s -d 0" + paths + " " + uid
			if _, err := host.run(ctx, "", nil, nil, "xfs_quota", "-x", "-D", os.DevNull, "-P", os.DevNull, "-c", cmd, "--", q.mount); err != nil {
				return err
			}
		}
		cmd := fmt.Sprintf("limit -p bsoft=0 bhard=%dk %s", limit*1024, uid)
		_, err := host.run(ctx, "", nil, nil, "xfs_quota", "-x", "-D", os.DevNull, "-P", os.DevNull, "-c", cmd, "--", q.mount)
		return err
	}
	blocks := strconv.FormatInt(limit*1024, 10)
	if _, err := host.run(ctx, "", nil, nil, "setquota", "-u", "--", uid, "0", blocks, "0", "0", q.mount); err != nil {
		return err
	}
	if !project {
		return nil
	}
	if initialize {
		// Initial assignment only touches agent-controlled directory entries.
		paths := []string{home}
		for _, dir := range quotaDirs {
			paths = append(paths, filepath.Join(home, dir))
		}
		for _, dir := range paths {
			if _, err := host.run(ctx, "", nil, nil, "chattr", "-p", uid, "+P", "--", dir); err != nil {
				return err
			}
		}
	}
	_, err = host.run(ctx, "", nil, nil, "setquota", "-P", "--", uid, "0", blocks, "0", "0", q.mount)
	return err
}

func (e *Executor) setDiskQuota(payload json.RawMessage) (string, error) {
	var req AccountInput
	if err := json.Unmarshal(payload, &req); err != nil {
		return "", err
	}
	timeout := quotaTimeout
	if containerMode() {
		timeout = loopQuotaTimeout
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	if err := e.requireAccount(ctx, req); err != nil {
		return "", err
	}
	if containerMode() {
		return "container disk limit configured", e.prepareTenantVolume(ctx, req, req.DiskLimitMB, false)
	}
	if err := e.applyDiskQuota(ctx, req, req.DiskLimitMB); err != nil {
		return "", err
	}
	return "disk quota configured", nil
}

func (e *Executor) applyDiskQuota(ctx context.Context, account AccountInput, limit int64) error {
	if limit < 1 || limit > maxDiskMB {
		return fmt.Errorf("invalid tenant disk limit")
	}
	uid, err := account.uid()
	if err != nil {
		return err
	}
	home, err := e.trustedTenantPath(account.Tenant)
	if err != nil {
		return err
	}
	if err := e.host.checkChroot(home); err != nil {
		return err
	}
	backend, err := configuredQuota()
	if err != nil {
		return err
	}
	if _, measured := backend.(measureQuota); measured {
		return nil
	}
	if err := ensureClientDir(e.files); err != nil {
		return err
	}
	const marker = ".hostkit/quota-uid"
	previous, err := e.files.ReadFile(marker)
	if err == nil && string(previous) != uid {
		return fmt.Errorf("disk quota state does not match tenant UID")
	}
	initialize := errors.Is(err, fs.ErrNotExist)
	if err != nil && !initialize {
		return err
	}
	if initialize {
		// Refuse recursive assignment on live tenant data. Existing tenants
		// must be migrated offline before enabling project quotas.
		for _, dir := range quotaDirs {
			info, err := e.files.Lstat(dir)
			if err != nil {
				return err
			}
			if !info.IsDir() {
				return fmt.Errorf("quota requires a real tenant %s directory", dir)
			}
			entries, err := fs.ReadDir(e.files.FS(), dir)
			if err != nil {
				return err
			}
			if len(entries) != 0 {
				return fmt.Errorf("quota enrollment requires empty tenant data directories")
			}
		}
	}
	if err := backend.set(ctx, e.host, home, uid, limit, initialize); err != nil {
		return err
	}
	if initialize {
		return atomicWrite(e.files, marker, []byte(uid), 0600)
	}
	return nil
}

func (e *Executor) diskUsage() (int64, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var total int64
	err := fs.WalkDir(e.files.FS(), ".", func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if d.Type().IsRegular() {
			info, err := d.Info()
			if err != nil {
				return err
			}
			total += info.Size()
		}
		return nil
	})
	return total, err
}

func (e *Executor) checkDiskLimit(limit int64) error {
	if limit < 1 || limit > maxDiskMB {
		return fmt.Errorf("invalid tenant disk limit")
	}
	used, err := e.diskUsage()
	if err != nil {
		return err
	}
	if used >= limit*1024*1024 {
		return fmt.Errorf("tenant disk limit reached")
	}
	return nil
}
