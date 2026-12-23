package api

import (
	"context"
	"encoding/json"
	"net/http"
	"regexp"
	"time"

	"github.com/emanuele/hostkit/backend/internal/agentclient"
	"github.com/emanuele/hostkit/backend/internal/jobs"
	"github.com/emanuele/hostkit/backend/internal/storage/repository"
)

var wordpressCoreVersion = regexp.MustCompile(`^[1-9][0-9]{0,2}\.[0-9]{1,3}(\.[0-9]{1,3})?$`)

type wordpressVersions struct {
	PluginUpdates        *int   `json:"plugin_updates,omitempty"`
	ThemeUpdates         *int   `json:"theme_updates,omitempty"`
	ExtensionCheckFailed bool   `json:"extension_check_failed,omitempty"`
	Installed            string `json:"installed_version"`
	Available            string `json:"available_version,omitempty"`
	Latest               string `json:"latest_version,omitempty"`
	CheckFailed          bool   `json:"check_failed,omitempty"`
}

func (s *Server) siteWordPressVersions(w http.ResponseWriter, r *http.Request, site repository.Site) {
	w.Header().Set("Cache-Control", "no-store")
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	item, err := s.store.WordPress().BySite(ctx, site.TenantID, site.ID)
	if err != nil || item.Status != "installed" || site.DeploymentStatus != "active" || site.Runtime != "php" {
		writeJSON(w, 409, map[string]string{"error": "WordPress must be installed on an active PHP site"})
		return
	}
	hostname, err := jobs.WordPressHostname(ctx, s.store, site, item.Hostname)
	if err != nil {
		writeJSON(w, 409, map[string]string{"error": "WordPress requires its verified hostname"})
		return
	}
	unavailable := func() {
		writeJSON(w, 503, map[string]string{"error": "WordPress version check is unavailable"})
	}
	tenant, err := s.store.Tenants().ByID(ctx, site.TenantID)
	if err != nil || tenant.Status != "active" {
		unavailable()
		return
	}
	client, err := agentclient.ForTenant(ctx, s.store, s.cfg.AgentClient, tenant)
	if err != nil {
		unavailable()
		return
	}
	raw, err := json.Marshal(map[string]any{
		"tenant_linux_user": tenant.SystemID, "unix_uid": tenant.UnixUID, "site_id": site.ID, "hostname": hostname,
	})
	if err != nil {
		unavailable()
		return
	}
	result, err := client.Execute(ctx, agentclient.ExecuteRequest{Action: "wordpress_core_version", Tenant: tenant.SystemID, Payload: raw})
	var versions wordpressVersions
	if err != nil || result.Status != "ok" || json.Unmarshal([]byte(result.Output), &versions) != nil {
		unavailable()
		return
	}
	normalized, ok := normalizeWordPressVersions(versions)
	if !ok {
		unavailable()
		return
	}
	writeJSON(w, 200, normalized)
}

func normalizeWordPressVersions(versions wordpressVersions) (wordpressVersions, bool) {
	if !wordpressCoreVersion.MatchString(versions.Installed) ||
		(versions.PluginUpdates != nil && *versions.PluginUpdates < 0) || (versions.ThemeUpdates != nil && *versions.ThemeUpdates < 0) ||
		(versions.Available != "" && !wordpressCoreVersion.MatchString(versions.Available)) ||
		(versions.Latest != "" && !wordpressCoreVersion.MatchString(versions.Latest)) {
		return versions, false
	}
	if versions.Latest == "" {
		versions.Latest = versions.Available
	}
	if versions.Available == "" {
		versions.Available = versions.Latest
	}
	if !versions.CheckFailed && (!wordpressCoreVersion.MatchString(versions.Available) || !wordpressCoreVersion.MatchString(versions.Latest)) {
		return versions, false
	}
	return versions, true
}
