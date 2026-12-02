package actions

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

type siteCommandInput struct {
	AccountInput
	SiteID int64 `json:"site_id"`
}

type siteContainer struct {
	Service  string
	State    string
	Health   string
	ExitCode int
}

func siteManifestPath(siteID int64) string {
	return filepath.Join(".hostkit", fmt.Sprintf("site-%d.yml", siteID))
}

func siteStopPath(siteID int64) string {
	return filepath.Join(".hostkit", fmt.Sprintf("site-%d.stopped", siteID))
}

func siteComposeArgs(tenant, directory string, siteID int64) []string {
	return []string{"compose", "--project-name", composeProject(tenant), "--env-file", os.DevNull,
		"-f", siteManifestPath(siteID), "--project-directory", directory}
}

func (e *Executor) siteManifestExists(siteID int64) (bool, error) {
	if err := ensureClientDir(e.files); err != nil {
		return false, err
	}
	info, err := e.files.Lstat(siteManifestPath(siteID))
	if os.IsNotExist(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if !info.Mode().IsRegular() || !trustedOwner(info) {
		return false, fmt.Errorf("invalid agent site manifest")
	}
	return true, nil
}

func (e *Executor) siteContainers(ctx context.Context, tenant, home string, siteID int64) ([]siteContainer, error) {
	exists, err := e.siteManifestExists(siteID)
	if err != nil || !exists {
		return nil, err
	}
	raw, err := e.host.run(ctx, home, nil, nil, "docker", append(siteComposeArgs(tenant, home, siteID),
		"ps", "--all", "--format", "json")...)
	if err != nil {
		return nil, err
	}
	return parseSiteContainers(raw, siteID)
}

func (e *Executor) recreateSite(ctx context.Context, tenant, home string, siteID int64, services []string) error {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	args := append(siteComposeArgs(tenant, home, siteID),
		"up", "-d", "--force-recreate", "--wait", "--wait-timeout", "100", "--")
	if _, err := e.host.run(ctx, home, nil, nil, "docker", append(args, services...)...); err != nil {
		return err
	}
	items, err := e.siteContainers(ctx, tenant, home, siteID)
	if err != nil {
		return err
	}
	for _, service := range services {
		running := 0
		for _, item := range items {
			if item.Service == service && item.State == "running" && (item.Health == "" || item.Health == "healthy") {
				running++
			}
		}
		if running != 1 {
			return fmt.Errorf("expected one running container for %s, found %d", service, running)
		}
	}
	return nil
}

func parseSiteContainers(raw []byte, siteID int64) ([]siteContainer, error) {
	raw = bytes.TrimSpace(raw)
	var items []siteContainer
	if len(raw) > 0 && raw[0] == '[' {
		if err := json.Unmarshal(raw, &items); err != nil {
			return nil, fmt.Errorf("invalid Compose status: %w", err)
		}
	} else {
		for line := range bytes.SplitSeq(raw, []byte("\n")) {
			if len(bytes.TrimSpace(line)) == 0 {
				continue
			}
			var item siteContainer
			if err := json.Unmarshal(line, &item); err != nil {
				return nil, fmt.Errorf("invalid Compose status: %w", err)
			}
			items = append(items, item)
		}
	}
	web, fpm := fmt.Sprintf("site-%d-web", siteID), fmt.Sprintf("site-%d-fpm", siteID)
	filtered := make([]siteContainer, 0, 2)
	for _, item := range items {
		if item.Service == web || item.Service == fpm {
			filtered = append(filtered, item)
		}
	}
	return filtered, nil
}

func (e *Executor) siteCommand(action string, payload json.RawMessage) (string, error) {
	var req siteCommandInput
	if err := json.Unmarshal(payload, &req); err != nil {
		return "", err
	}
	if req.SiteID <= 0 {
		return "", fmt.Errorf("invalid site ID")
	}
	home, err := e.trustedTenantPath(req.Tenant)
	if err != nil {
		return "", err
	}
	if err := e.host.checkChroot(home); err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
	defer cancel()
	if err := e.checkComposeProject(ctx, composeProject(req.Tenant), home); err != nil {
		return "", err
	}
	if action == ActionSiteStatus {
		items, err := e.siteContainers(ctx, req.Tenant, home, req.SiteID)
		if err != nil {
			return "", err
		}
		if items == nil {
			items = []siteContainer{}
		}
		raw, err := json.Marshal(items)
		return string(raw), err
	}
	if err := e.requireAccount(ctx, req.AccountInput); err != nil {
		return "", err
	}
	if err := e.syncSiteCertificates(req.Tenant, req.SiteID, nil); err != nil {
		return "", err
	}
	exists, err := e.siteManifestExists(req.SiteID)
	if err != nil {
		return "", err
	}
	if action == ActionSiteRestart {
		if !exists {
			return "", fmt.Errorf("site has no deployed manifest")
		}
		if _, err := e.files.Lstat(siteStopPath(req.SiteID)); !os.IsNotExist(err) {
			return "", fmt.Errorf("restart requires an active site")
		}
		args := append(siteComposeArgs(req.Tenant, home, req.SiteID), "restart")
		if _, err := e.host.run(ctx, home, nil, nil, "docker", args...); err != nil {
			return "", fmt.Errorf("site restart failed")
		}
		return "site restarted", nil
	}
	if exists {
		args := siteComposeArgs(req.Tenant, home, req.SiteID)
		if _, err := e.host.run(ctx, home, nil, nil, "docker", append(args, "stop")...); err != nil {
			return "", err
		}
	}
	if err := atomicWrite(e.files, siteStopPath(req.SiteID), []byte("stopped\n"), 0600); err != nil {
		return "", err
	}
	if exists && action == ActionSiteDelete {
		args := siteComposeArgs(req.Tenant, home, req.SiteID)
		if _, err := e.host.run(ctx, home, nil, nil, "docker", append(args, "rm", "--force")...); err != nil {
			return "", err
		}
	}
	if action == ActionSiteDelete {
		if exists {
			manifest, err := e.readSiteManifest(req.SiteID)
			if err != nil {
				return "", err
			}
			if manifest.Networks[fmt.Sprintf("site-%d-edge", req.SiteID)].External {
				if err := e.removeSiteNetworks(ctx, req.Tenant, req.SiteID); err != nil {
					return "", err
				}
			}
		}
		if err := e.files.RemoveAll(siteSocketPath(req.SiteID)); err != nil {
			return "", err
		}
		if err := e.archiveSite(req.SiteID); err != nil {
			return "", err
		}
		if err := e.files.RemoveAll(tlsSiteStorage(req.SiteID)); err != nil {
			return "", err
		}
		if err := e.removeSiteConfigs(req.SiteID); err != nil {
			return "", err
		}
	}
	return "site operation confirmed", nil
}

func (e *Executor) removeSiteConfigs(siteID int64) error {
	dir, err := e.files.Open(".hostkit")
	if err != nil {
		return err
	}
	defer dir.Close()
	entries, err := dir.ReadDir(-1)
	if err != nil {
		return err
	}
	prefix := fmt.Sprintf("site-%d-", siteID)
	for _, entry := range entries {
		if !strings.HasPrefix(entry.Name(), prefix) {
			continue
		}
		if err := e.files.Remove(filepath.Join(".hostkit", entry.Name())); err != nil && !os.IsNotExist(err) {
			return err
		}
	}
	for _, path := range []string{siteManifestPath(siteID), siteStopPath(siteID)} {
		if err := e.files.Remove(path); err != nil && !os.IsNotExist(err) {
			return err
		}
	}
	return nil
}

func (e *Executor) archiveSite(siteID int64) error {
	source := filepath.Dir(sitePublicPath(siteID))
	info, err := e.files.Lstat(source)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if !info.IsDir() || !trustedOwner(info) {
		return fmt.Errorf("invalid site directory")
	}
	parent, err := e.files.Lstat("sites")
	if err != nil {
		return err
	}
	if !parent.IsDir() || !trustedOwner(parent) {
		return fmt.Errorf("invalid sites directory")
	}
	if e.deleteSiteFiles {
		return e.files.RemoveAll(source)
	}
	const archiveDir = ".hostkit/site-archive"
	if err := e.files.Mkdir(archiveDir, 0700); err != nil && !os.IsExist(err) {
		return err
	}
	archive, err := e.files.Lstat(archiveDir)
	if err != nil {
		return err
	}
	if !archive.IsDir() || !trustedOwner(archive) || archive.Mode().Perm() != 0700 {
		return fmt.Errorf("invalid site archive directory")
	}
	destination := filepath.Join(archiveDir, fmt.Sprint(siteID))
	if _, err := e.files.Lstat(destination); !os.IsNotExist(err) {
		return fmt.Errorf("site archive destination already exists or is inaccessible")
	}
	return e.files.Rename(source, destination)
}

// A routing refresh only updates existing running sites. A stopped site's
// next start renders the current verified routes.
func (e *Executor) refreshSiteRouting(payload json.RawMessage) (string, error) {
	var req containerInput
	if err := json.Unmarshal(payload, &req); err != nil {
		return "", err
	}
	if req.RecreateOnly && (len(req.Sites) != 1 || req.SiteID != req.Sites[0].ID || req.Sites[0].WithdrawRoutes) {
		return "", fmt.Errorf("invalid routing recreation scope")
	}
	if len(req.Sites) > 256 {
		return "", fmt.Errorf("too many sites")
	}
	existing := make([]siteDeployment, 0, len(req.Sites))
	for _, site := range req.Sites {
		if site.ID <= 0 {
			return "", fmt.Errorf("invalid routing site ID")
		}
		exists, err := e.siteManifestExists(site.ID)
		if err != nil {
			return "", err
		}
		if exists {
			existing = append(existing, site)
		}
	}
	if len(existing) == 0 {
		return "no site routes to update", nil
	}
	home, err := e.trustedTenantPath(req.Tenant)
	if err != nil {
		return "", err
	}
	if err := e.host.checkChroot(home); err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	if err := e.checkComposeProject(ctx, composeProject(req.Tenant), home); err != nil {
		return "", err
	}
	if err := e.requireAccount(ctx, req.AccountInput); err != nil {
		return "", err
	}
	if err := e.checkComposeFile(); err != nil {
		return "", err
	}
	policy, err := e.files.ReadFile("compose.yml")
	if err != nil {
		return "", err
	}
	policy, err = hardenedCompose(policy, req, false)
	if err != nil {
		return "", err
	}
	for _, site := range existing {
		items, err := e.siteContainers(ctx, req.Tenant, home, site.ID)
		if err != nil {
			return "", err
		}
		hasRoute := false
		for _, item := range items {
			if item.Service == fmt.Sprintf("site-%d-web", site.ID) && item.State != "exited" && item.State != "created" && item.State != "dead" {
				hasRoute = true
			}
		}
		if len(items) == 0 {
			if err := e.syncSiteCertificates(req.Tenant, site.ID, nil); err != nil {
				return "", err
			}
			continue
		}
		_, stopErr := e.files.Lstat(siteStopPath(site.ID))
		if stopErr != nil && !os.IsNotExist(stopErr) {
			return "", stopErr
		}
		if req.RecreateOnly {
			if !hasRoute || stopErr == nil {
				if err := e.syncSiteCertificates(req.Tenant, site.ID, nil); err != nil {
					return "", err
				}
				return "", fmt.Errorf("routing recreation requires a running site")
			}
			_, routes, err := e.inventoryContainers(ctx, req.Tenant, true)
			if err != nil {
				return "", err
			}
			prefix := fmt.Sprintf("site-%d-web:", site.ID)
			for resource := range routes {
				if host, ok := strings.CutPrefix(resource, prefix); ok && !slices.Contains(site.Domains, host) {
					return "", fmt.Errorf("routing recreation would withdraw an existing route")
				}
			}
		}
		if !hasRoute || stopErr == nil {
			// Remove stale stopped or partially created containers so a
			// daemon restart cannot republish released hostname labels.
			if _, err := e.host.run(ctx, home, nil, nil, "docker", append(siteComposeArgs(req.Tenant, home, site.ID), "rm", "--stop", "--force")...); err != nil {
				return "", err
			}
			continue
		}
		prior, err := e.readSiteManifest(site.ID)
		if err != nil {
			return "", err
		}
		if site.WithdrawRoutes {
			if err := e.syncSiteCertificates(req.Tenant, site.ID, nil); err != nil {
				return "", err
			}
			// Disable old labels first. A failed replacement must not leave
			// a revoked hostname served by the previous containers.
			if _, err := e.host.run(ctx, home, nil, nil, "docker", append(siteComposeArgs(req.Tenant, home, site.ID), "stop")...); err != nil {
				return "", err
			}
		}
		if err := site.useDeployedRuntime(prior); err != nil {
			return "", err
		}
		one := req
		one.Sites = []siteDeployment{site}
		// Routing updates preserve deployed resource limits and cannot grow the project.
		one.allocated, err = deployedRuntimeShare(prior)
		if err != nil {
			return "", err
		}
		if _, err := e.siteComposeFiles(policy, one); err != nil {
			return "", err
		}
		if err := e.ensureSiteNetworks(ctx, req.Tenant, site); err != nil {
			return "", err
		}
		args := append(siteComposeArgs(req.Tenant, home, site.ID), "up", "-d", "--wait", "--wait-timeout", "100")
		if req.RecreateOnly {
			args = append(args, "--no-deps", "--", fmt.Sprintf("site-%d-web", site.ID))
		}
		if _, err := e.host.run(ctx, home, nil, nil, "docker", args...); err != nil {
			return "", err
		}
		if err := e.syncSiteCertificates(req.Tenant, site.ID, site.Domains); err != nil {
			return "", err
		}
	}
	return "site routes updated", nil
}

func (e *Executor) removePreviousFPM(ctx context.Context, home, tenant string, site siteDeployment) error {
	if site.Runtime == "php" {
		return nil
	}
	exists, err := e.siteManifestExists(site.ID)
	if err != nil || !exists {
		return err
	}
	manifest, err := e.readSiteManifest(site.ID)
	if err != nil {
		return err
	}
	service := fmt.Sprintf("site-%d-fpm", site.ID)
	if _, ok := manifest.Services[service]; !ok {
		return nil
	}
	args := siteComposeArgs(tenant, home, site.ID)
	_, err = e.host.run(ctx, home, nil, nil, "docker", append(args, "rm", "--stop", "--force", "--", service)...)
	return err
}

func (e *Executor) readSiteManifest(siteID int64) (siteManifest, error) {
	var manifest siteManifest
	raw, err := e.files.ReadFile(siteManifestPath(siteID))
	if err != nil {
		return manifest, err
	}
	err = yaml.Unmarshal(raw, &manifest)
	return manifest, err
}

func (site *siteDeployment) useDeployedRuntime(manifest siteManifest) error {
	prefix := fmt.Sprintf("site-%d-", site.ID)
	switch manifest.Services[prefix+"web"].Image {
	case siteNginxImage:
		fpm, ok := manifest.Services[prefix+"fpm"]
		if !ok {
			site.Runtime, site.Version = "static", ""
			return nil
		}
		for version, image := range sitePHPImages {
			if fpm.Image == image || fpm.Image == extendedPHPImage(version) {
				site.PHPSettings = manifest.PHPSettings
				site.WordPress = manifest.WordPress
				site.Runtime, site.Version = "php", version
				return nil
			}
		}
	case siteNodeImage:
		site.Runtime, site.Version = "node", "22"
		return nil
	}
	return fmt.Errorf("unsupported deployed site runtime")
}
