package actions

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// WebRestoreRecoveryError describes the on-disk and service state after recovery.
type WebRestoreRecoveryError string

func (e WebRestoreRecoveryError) Error() string { return string(e) }

func (e *Executor) replaceWebroot(ctx context.Context, tenant, home, stage, site string, preserve *bool) (string, error) {
	siteID, err := strconv.ParseInt(site, 10, 64)
	if err != nil || siteID <= 0 || strconv.FormatInt(siteID, 10) != site {
		return "", fmt.Errorf("invalid restore site ID")
	}
	destination, err := activeSitePublic(e.files, siteID)
	if err != nil {
		return "", err
	}
	current := filepath.Join(home, destination)
	staged := filepath.Join(stage, "data", "public")
	for _, path := range []string{current, staged} {
		info, err := os.Lstat(path)
		if err != nil || !info.IsDir() {
			return "", fmt.Errorf("live or staged webroot is unavailable")
		}
	}
	host, ok := e.host.(interface{ exchange(string, string) error })
	if !ok {
		return "", fmt.Errorf("atomic web restore is unavailable")
	}
	services, err := e.webRestoreServices(ctx, tenant, home, siteID)
	if err != nil {
		return "", err
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if err := host.exchange(current, staged); err != nil {
		return "", err
	}

	message := "The site will use the restored files when next started."
	if len(services) != 0 {
		if err := e.recreateSite(ctx, tenant, home, siteID, services); err != nil {
			// Keep the lock through recovery, even if the request was canceled.
			if swapErr := host.exchange(current, staged); swapErr != nil {
				*preserve = true
				return "", WebRestoreRecoveryError(fmt.Sprintf("site restart failed: %v; restore rollback exchange failed: %v; previous files remain in %s", err, swapErr, staged))
			}
			if recoveryErr := e.recreateSite(context.WithoutCancel(ctx), tenant, home, siteID, services); recoveryErr != nil {
				*preserve = true
				return "", WebRestoreRecoveryError(fmt.Sprintf("restore was rolled back on disk after site restart failed: %v; restarting the original site also failed: %v; staged files remain in %s", err, recoveryErr, staged))
			}
			return "", WebRestoreRecoveryError(fmt.Sprintf("restore was rolled back and the original site restarted: %v", err))
		}
		message = "The site containers were recreated and verified running."
	}

	*preserve = true
	if os.Getenv("HOSTKIT_RESTORE_KEEP_PREVIOUS") == "1" {
		name := "restored-previous-" + time.Now().UTC().Format("20060102T150405Z") + "-" + strings.TrimPrefix(filepath.Base(stage), ".restore-")
		if err := os.Rename(stage, filepath.Join(filepath.Dir(stage), name)); err != nil {
			message += fmt.Sprintf(" Previous files remain in %s because retention rename failed.", staged)
		} else {
			message += fmt.Sprintf(" Previous files were kept in %s.", filepath.Join(siteReleaseBase(siteID), name, "data", "public"))
		}
	} else if err := os.RemoveAll(stage); err != nil {
		message += fmt.Sprintf(" Cleanup failed. Check %s for remaining previous files.", stage)
	}
	result, err := json.Marshal(map[string]string{"destination": destination, "message": message})
	return string(result), err
}

func (e *Executor) webRestoreServices(ctx context.Context, tenant, home string, siteID int64) ([]string, error) {
	state, err := readSuspension(e.files)
	if err != nil || state.Blocked {
		return nil, err
	}
	if _, err := e.files.Lstat(siteStopPath(siteID)); !os.IsNotExist(err) {
		return nil, err
	}
	exists, err := e.siteManifestExists(siteID)
	if err != nil || !exists {
		return nil, err
	}
	if err := e.host.checkChroot(home); err != nil {
		return nil, err
	}
	if err := e.checkComposeProject(ctx, composeProject(tenant), home); err != nil {
		return nil, err
	}
	manifest, err := e.readSiteManifest(siteID)
	if err != nil {
		return nil, err
	}
	web, fpm := fmt.Sprintf("site-%d-web", siteID), fmt.Sprintf("site-%d-fpm", siteID)
	if _, ok := manifest.Services[web]; !ok {
		return nil, fmt.Errorf("site manifest is missing its web service")
	}
	services := []string{web}
	if _, ok := manifest.Services[fpm]; ok {
		services = append(services, fpm)
	}
	if len(services) != len(manifest.Services) {
		return nil, fmt.Errorf("site manifest contains unexpected services")
	}
	return services, nil
}
