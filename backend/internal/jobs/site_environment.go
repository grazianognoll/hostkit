package jobs

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"

	"github.com/emanuele/hostkit/backend/internal/secretbox"
	"github.com/emanuele/hostkit/backend/internal/storage/repository"
)

const (
	SiteApplyEnvironment = "site_apply_environment"
	SiteApplyRuntime     = "site_apply_runtime"
)

var siteEnvName = regexp.MustCompile(`^[A-Z_][A-Z0-9_]{0,127}$`)

func ValidSiteEnvName(name string) bool {
	if !siteEnvName.MatchString(name) {
		return false
	}
	switch name {
	case "PATH", "HOME", "HOST", "PORT", "NODE_ENV", "NODE_OPTIONS", "PHPRC", "PHP_INI_SCAN_DIR":
		return false
	}
	for _, prefix := range []string{"LD_", "HOSTKIT_", "DOCKER_"} {
		if strings.HasPrefix(name, prefix) {
			return false
		}
	}
	return true
}

func ValidSiteEnvValue(value string) bool {
	return len(value) <= 8192 && !strings.ContainsAny(value, "\x00\r\n")
}

func SiteEnvAAD(tenantID, siteID int64, name string, secret bool) []byte {
	return fmt.Appendf(nil, "site-env:%d:%d:%t:%s", tenantID, siteID, secret, name)
}

func SiteEnvironmentValues(ctx context.Context, store repository.Store, box *secretbox.Box, site repository.Site) (map[string]string, string, error) {
	entries, err := store.SiteEnvironment().List(ctx, site.TenantID, site.ID)
	if err != nil || len(entries) == 0 {
		return nil, "", err
	}
	values := make(map[string]string, len(entries))
	revision := sha256.New()
	for _, entry := range entries {
		value, err := box.Open(entry.Envelope, SiteEnvAAD(site.TenantID, site.ID, entry.Name, entry.Secret))
		if err != nil {
			return nil, "", fmt.Errorf("could not open site environment")
		}
		values[entry.Name] = string(value)
		fmt.Fprintln(revision, entry.Name, entry.Envelope)
	}
	return values, hex.EncodeToString(revision.Sum(nil)), nil
}

// Hydrate from tenant-scoped storage after opening queued job fields. The
// transmitted values are never part of the persisted job payload.
func (w *Worker) attachSiteEnvironment(ctx context.Context, tenantID int64, input json.RawMessage) (json.RawMessage, bool, error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(input, &fields); err != nil {
		return nil, false, err
	}
	var deployments []siteDeployment
	if raw := fields["sites"]; raw == nil {
		return input, false, nil
	} else if err := json.Unmarshal(raw, &deployments); err != nil {
		return nil, false, err
	}
	hasEnvironment := false
	for i := range deployments {
		site := repository.Site{ID: deployments[i].ID, TenantID: tenantID}
		values, rev, err := SiteEnvironmentValues(ctx, w.store, w.secrets, site)
		if err != nil {
			return nil, false, err
		}
		deployments[i].Environment, deployments[i].EnvironmentRevision = values, rev
		hasEnvironment = hasEnvironment || len(values) > 0
	}
	if !hasEnvironment {
		return input, false, nil
	}
	fields["sites"], _ = json.Marshal(deployments)
	encoded, err := json.Marshal(fields)
	if len(encoded) >= (8<<20)-1024 {
		return nil, false, fmt.Errorf("site environment exceeds agent request limit")
	}
	return encoded, true, err
}

func usesSiteEnvironment(action string) bool {
	switch action {
	case SiteApplyEnvironment, SiteApplyRuntime, "site_start", "site_deploy", "deploy_tenant_stack", "set_container_limits", "update_domain_routing":
		return true
	}
	return false
}
