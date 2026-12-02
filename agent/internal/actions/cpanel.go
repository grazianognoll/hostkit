package actions

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
)

const ActionCPanelCopyWeb = "cpanel_copy_web"

var cpanelImportID = regexp.MustCompile(`^import-[A-Z2-7]{26}$`)
var cpanelTenant = regexp.MustCompile(`^t[0-9a-f]{16}$`)
var errCPanelWeb = errors.New("could not stage cPanel website files")

type cpanelWebInput struct {
	AccountInput
	ID   string `json:"import_id"`
	Site int64  `json:"site_id"`
}

func (e *Executor) copyCPanelWeb(ctx context.Context, tenant string, payload json.RawMessage) (string, error) {
	var input cpanelWebInput
	if json.Unmarshal(payload, &input) != nil || !cpanelImportID.MatchString(input.ID) ||
		!cpanelTenant.MatchString(tenant) || input.Tenant != tenant || input.Site < 1 {
		return "", ErrScope
	}
	if _, err := input.uid(); err != nil || input.DiskLimitMB <= 0 || input.DiskLimitMB > 1<<30 {
		return "", ErrScope
	}
	home, err := e.trustedTenantPath(tenant)
	if err != nil {
		return "", errCPanelWeb
	}
	if containerMode() || !developmentAccounts {
		found, err := e.account(ctx, input.AccountInput, home)
		if err != nil || !found {
			return "", errCPanelWeb
		}
	}
	tree, sourceUID, err := openCPanelDelivery(tenant, input.ID, strconv.FormatInt(input.Site, 10), input.UID)
	if err != nil {
		return "", err
	}
	defer tree.Close()
	if err := e.installCPanelWeb(ctx, tree, input, sourceUID); err != nil {
		return "", err
	}
	return "cPanel website files copied", nil
}

func openCPanelDelivery(tenant, id, subtree string, tenantUID int64) (*os.Root, uint32, error) {
	spoolPath := os.Getenv("HOSTKIT_CPANEL_DELIVERY_ROOT")
	spoolUID, err := strconv.ParseUint(backupEnv("HOSTKIT_CPANEL_DELIVERY_UID", "65532"), 10, 32)
	if err != nil || spoolUID == uint64(tenantUID) || !filepath.IsAbs(spoolPath) || filepath.Clean(spoolPath) != spoolPath {
		return nil, 0, errCPanelWeb
	}
	if real, err := filepath.EvalSymlinks(spoolPath); err != nil || real != spoolPath {
		return nil, 0, errCPanelWeb
	}
	spool, err := os.OpenRoot(spoolPath)
	if err != nil {
		return nil, 0, errCPanelWeb
	}
	defer spool.Close()
	source := filepath.Join(tenant, id, subtree)
	for _, pwd := range []string{".", tenant, filepath.Join(tenant, id), source} {
		entry, err := spool.Lstat(pwd)
		if err != nil || !entry.IsDir() || !cpanelOwner(entry, uint32(spoolUID), 0700) {
			return nil, 0, errCPanelWeb
		}
	}
	tree, err := spool.OpenRoot(source)
	if err != nil {
		return nil, 0, errCPanelWeb
	}
	return tree, uint32(spoolUID), nil
}

func cpanelOwner(info os.FileInfo, uid uint32, mode os.FileMode) bool {
	stat, ok := info.Sys().(*syscall.Stat_t)
	return ok && stat.Uid == uid && info.Mode().Perm() == mode
}

func (e *Executor) installCPanelWeb(ctx context.Context, tree *os.Root, in cpanelWebInput, sourceUID uint32) error {
	public := sitePublicPath(in.Site)
	parent := filepath.Dir(public)
	for _, name := range []string{"sites", parent} {
		mkdirErr := e.files.Mkdir(name, 0755)
		if mkdirErr != nil && !os.IsExist(mkdirErr) {
			return errCPanelWeb
		}
		entry, err := e.files.Lstat(name)
		if err != nil || !entry.IsDir() || !trustedOwner(entry) {
			return errCPanelWeb
		}
		if mkdirErr == nil && e.files.Chmod(name, 0755) != nil {
			return errCPanelWeb
		}
	}
	marker := filepath.Join(parent, ".cpanel-"+in.ID)
	if existing, err := e.files.Lstat(public); err == nil {
		info, markerErr := e.files.Lstat(marker)
		if !existing.IsDir() || markerErr != nil || !info.Mode().IsRegular() || !trustedOwner(info) || info.Size() > 128 {
			return errors.New("cPanel import requires a new webroot")
		}
		data, markerErr := e.files.ReadFile(marker)
		if markerErr != nil || string(data) != cpanelFileID(existing) {
			return errors.New("cPanel import requires a new webroot")
		}
		return nil
	} else if !os.IsNotExist(err) {
		return errCPanelWeb
	}

	// Keep the working tree inaccessible while assigning ownership. Publish by
	// moving its completed child into the agent-controlled site directory.
	stage := filepath.Join(parent, ".cpanel-stage-"+rand.Text())
	if err := e.files.Mkdir(stage, 0700); err != nil {
		return errCPanelWeb
	}
	defer e.files.RemoveAll(stage)
	staging, err := e.files.OpenRoot(stage)
	if err != nil {
		return errCPanelWeb
	}
	defer staging.Close()
	if err := staging.Mkdir("public", 0750); err != nil {
		return errCPanelWeb
	}
	remaining := in.DiskLimitMB << 20
	count := 0
	if err := fs.WalkDir(tree.FS(), ".", func(name string, entry fs.DirEntry, err error) error {
		count++
		if err != nil || ctx.Err() != nil || count > 1000001 || strings.ContainsAny(name, "\\\x00\r\n") {
			return errCPanelWeb
		}
		info, err := entry.Info()
		if err != nil {
			return errCPanelWeb
		}
		target := filepath.Join("public", name)
		switch {
		case entry.IsDir() && cpanelOwner(info, sourceUID, 0700):
			if name != "." && staging.Mkdir(target, 0750) != nil {
				return errCPanelWeb
			}
			if staging.Chmod(target, 0750) != nil {
				return errCPanelWeb
			}
		case entry.Type().IsRegular() && cpanelOwner(info, sourceUID, 0600):
			if info.Size() < 0 || info.Size() > remaining {
				return errCPanelWeb
			}
			remaining -= info.Size()
			if copyCPanelFile(ctx, tree, staging, name, target, info.Size()) != nil {
				return errCPanelWeb
			}
		default:
			return errCPanelWeb
		}
		return e.host.chown(staging, target, int(in.UID), int(in.UID))
	}); err != nil {
		return errCPanelWeb
	}
	info, err := staging.Lstat("public")
	if err != nil || ctx.Err() != nil {
		return errCPanelWeb
	}
	// Write the inode marker before publishing. A lost response can be retried
	// without replacing a webroot created or modified by another operation.
	if err := staging.WriteFile("marker", []byte(cpanelFileID(info)), 0600); err != nil {
		return errCPanelWeb
	}
	if err := e.files.Rename(filepath.Join(stage, "marker"), marker); err != nil {
		return errCPanelWeb
	}
	if err := e.files.Rename(filepath.Join(stage, "public"), public); err != nil {
		return errCPanelWeb
	}
	return nil
}

func cpanelFileID(info os.FileInfo) string {
	stat := info.Sys().(*syscall.Stat_t)
	return strconv.FormatUint(uint64(stat.Dev), 10) + ":" + strconv.FormatUint(uint64(stat.Ino), 10)
}

func copyCPanelFile(ctx context.Context, source, dest *os.Root, name, target string, size int64) error {
	from, err := source.Open(name)
	if err != nil {
		return err
	}
	defer from.Close()
	to, err := dest.OpenFile(target, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0640)
	if err != nil {
		return err
	}
	_, err = io.CopyN(to, cpanelReader{ctx, from}, size)
	return errors.Join(err, to.Chmod(0640), to.Close())
}

type cpanelReader struct {
	ctx  context.Context
	file *os.File
}

func (r cpanelReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.file.Read(p)
}
