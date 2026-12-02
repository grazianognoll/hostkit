package actions

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"syscall"

	"github.com/emanuele/hostkit/agent/internal/deployarchive"
	"gopkg.in/yaml.v3"
)

func siteReleaseBase(id int64) string {
	return filepath.Dir(sitePublicPath(id))
}

func siteReleaseTarget(number int64) string {
	if number == 0 {
		return "public"
	}
	return filepath.Join("releases", strconv.FormatInt(number, 10), "public")
}

func parseReleaseTarget(target string) (int64, bool) {
	if target == "public" {
		return 0, true
	}
	number, err := strconv.ParseInt(filepath.Base(filepath.Dir(target)), 10, 64)
	return number, err == nil && number > 0 && target == siteReleaseTarget(number)
}

func trustedReleaseDirectory(root *os.Root, path string) error {
	info, err := root.Lstat(path)
	if err != nil {
		return err
	}
	if !info.IsDir() || !trustedOwner(info) {
		return fmt.Errorf("invalid agent-controlled release directory")
	}
	return nil
}

// activeSitePublic resolves only the agent's canonical release links. Keep the
// final component named public so Restic snapshots retain their existing format.
func activeSitePublic(root *os.Root, siteID int64) (string, error) {
	base := siteReleaseBase(siteID)
	for _, path := range []string{"sites", base} {
		if err := trustedReleaseDirectory(root, path); err != nil {
			return "", err
		}
	}
	link := filepath.Join(base, "current")
	target, err := root.Readlink(link)
	if errors.Is(err, os.ErrNotExist) {
		target = "public"
	} else if err != nil {
		return "", fmt.Errorf("invalid site release pointer")
	}
	number, ok := parseReleaseTarget(target)
	if !ok {
		return "", fmt.Errorf("invalid site release target")
	}
	return checkedSitePublic(root, siteID, number)
}

func checkedSitePublic(root *os.Root, siteID, number int64) (string, error) {
	base := siteReleaseBase(siteID)
	public := filepath.Join(base, siteReleaseTarget(number))
	if number > 0 {
		for _, path := range []string{filepath.Join(base, "releases"), filepath.Dir(public)} {
			if err := trustedReleaseDirectory(root, path); err != nil {
				return "", err
			}
		}
	}
	info, err := root.Lstat(public)
	if err != nil {
		return "", err
	}
	if !info.IsDir() {
		return "", fmt.Errorf("release webroot must be a real directory")
	}
	return public, nil
}

// stageSiteRelease publishes the unpacked files only after extraction and
// ownership changes finish. The tenant operation lock must cover this and
// any subsequent activation, pruning, backup, or restore.
func (e *Executor) stageSiteRelease(ctx context.Context, siteID, number, uid int64, archive *os.File, format string, limits deployarchive.Limits, build releaseBuild, beforeBuild func()) (int64, error) {
	if siteID <= 0 || number <= 0 || uid < 1000 || uid > 2147483647 {
		return 0, fmt.Errorf("invalid release identity")
	}
	if err := e.prepareSiteRoot(siteID, uid); err != nil {
		return 0, err
	}
	parent := filepath.Join(siteReleaseBase(siteID), "releases")
	if err := e.files.Mkdir(parent, 0755); err != nil && !os.IsExist(err) {
		return 0, err
	}
	if err := trustedReleaseDirectory(e.files, parent); err != nil {
		return 0, err
	}
	workspace, err := os.MkdirTemp(filepath.Join(e.files.Name(), parent), ".release-")
	if err != nil {
		return 0, err
	}
	defer os.RemoveAll(workspace)
	content, _, err := deployarchive.Stage(ctx, workspace, archive, format, limits)
	if err != nil {
		return 0, err
	}
	stage, err := os.OpenRoot(content)
	if err != nil {
		return 0, err
	}
	defer stage.Close()
	if err := ownReleaseFiles(ctx, e.host, stage, int(uid)); err != nil {
		return 0, err
	}
	if beforeBuild != nil {
		beforeBuild()
	}
	if err := e.buildRelease(ctx, stage, uid, build); err != nil {
		return 0, err
	}
	output, err := releaseOutput(stage, build.OutputDir)
	if err != nil {
		return 0, err
	}
	size, err := checkBuildOutput(ctx, output, limits.UncompressedBytes, limits.Entries)
	if err != nil {
		return 0, err
	}
	if err := os.Rename(output, filepath.Join(workspace, "public")); err != nil {
		return 0, err
	}
	if output != content {
		if err := os.RemoveAll(content); err != nil {
			return 0, err
		}
	}
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	if err := os.Chmod(workspace, 0755); err != nil {
		return 0, err
	}
	destination := filepath.Join(parent, strconv.FormatInt(number, 10))
	if _, err := e.files.Lstat(destination); !os.IsNotExist(err) {
		return 0, fmt.Errorf("release destination already exists or is inaccessible")
	}
	if err := e.files.Rename(filepath.Join(parent, filepath.Base(workspace)), destination); err != nil {
		return 0, err
	}
	return size, nil
}

func ownReleaseFiles(ctx context.Context, host hostCommand, root *os.Root, uid int) error {
	return filepath.WalkDir(root.Name(), func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		name, err := filepath.Rel(root.Name(), path)
		if err != nil {
			return err
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		stat, ok := info.Sys().(*syscall.Stat_t)
		if !ok || (!info.IsDir() && (!info.Mode().IsRegular() || stat.Nlink != 1)) {
			return fmt.Errorf("invalid staged release file")
		}
		// Give the runtime access to the webroot after the private staging
		// directory is published.
		if name == "." {
			if err := root.Chmod(".", 0750); err != nil {
				return err
			}
		}
		return host.chown(root, name, uid, uid)
	})
}

func switchSitePublic(root *os.Root, siteID, number int64) error {
	base := siteReleaseBase(siteID)
	if _, err := activeSitePublic(root, siteID); err != nil {
		return err
	}
	if _, err := checkedSitePublic(root, siteID, number); err != nil {
		return err
	}
	temp, err := os.MkdirTemp(filepath.Join(root.Name(), base), ".switch-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(temp)
	pending := filepath.Join(base, filepath.Base(temp), "current")
	if err := root.Symlink(siteReleaseTarget(number), pending); err != nil {
		return err
	}
	return root.Rename(pending, filepath.Join(base, "current"))
}

func bindSitePublic(manifest *siteManifest, public string) {
	for name, service := range manifest.Services {
		for i := range service.Volumes {
			if service.Volumes[i].Target == siteWebRoot {
				service.Volumes[i].Source = "./" + filepath.ToSlash(public)
			}
		}
		manifest.Services[name] = service
	}
}

// activateSiteRelease changes the pointer and recreates running bind mounts.
// Compose resolves a source at container creation, so changing a link alone
// cannot update an existing container.
func (e *Executor) activateSiteRelease(ctx context.Context, tenant, home string, siteID, number int64, progress func(string)) error {
	prior, err := activeSitePublic(e.files, siteID)
	if err != nil {
		return err
	}
	destination, err := checkedSitePublic(e.files, siteID, number)
	if err != nil {
		return err
	}
	if prior == destination {
		return nil
	}
	relative, err := filepath.Rel(siteReleaseBase(siteID), prior)
	if err != nil {
		return err
	}
	previous, ok := parseReleaseTarget(relative)
	if !ok {
		return fmt.Errorf("invalid previous release")
	}
	services, err := e.webRestoreServices(ctx, tenant, home, siteID)
	if err != nil {
		return err
	}
	exists, err := e.siteManifestExists(siteID)
	if err != nil {
		return err
	}
	var original, updated []byte
	if exists {
		original, err = e.files.ReadFile(siteManifestPath(siteID))
		if err != nil {
			return err
		}
		var manifest siteManifest
		if err := yaml.Unmarshal(original, &manifest); err != nil {
			return err
		}
		bindSitePublic(&manifest, destination)
		updated, err = yaml.Marshal(manifest)
		if err != nil {
			return err
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if progress != nil {
		progress("activate")
	}
	if err := switchSitePublic(e.files, siteID, number); err != nil {
		return err
	}
	if exists {
		err = atomicWrite(e.files, siteManifestPath(siteID), updated, 0600)
	}
	if err == nil && len(services) != 0 {
		if progress != nil {
			progress("healthcheck")
		}
		err = e.recreateSite(ctx, tenant, home, siteID, services)
	}
	if err == nil {
		return nil
	}
	recovery := switchSitePublic(e.files, siteID, previous)
	if exists {
		recovery = errors.Join(recovery, atomicWrite(e.files, siteManifestPath(siteID), original, 0600))
	}
	if recovery == nil && len(services) != 0 {
		recovery = e.recreateSite(context.WithoutCancel(ctx), tenant, home, siteID, services)
	}
	if recovery != nil {
		return fmt.Errorf("release activation and recovery failed")
	}
	return fmt.Errorf("release activation failed and the previous release was restored")
}
