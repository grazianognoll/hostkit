package actions

import (
	"fmt"
	"maps"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

var envName = regexp.MustCompile(`^[A-Z_][A-Z0-9_]{0,127}$`)
var envRevision = regexp.MustCompile(`^[0-9a-f]{64}$`)

func siteEnvPath(siteID int64) string {
	return filepath.Join(".hostkit", fmt.Sprintf("site-%d-environment.env", siteID))
}

func renderSiteEnv(site siteDeployment) (string, []string, error) {
	if len(site.Environment) == 0 {
		return "", nil, nil
	}
	if len(site.Environment) > 100 || !envRevision.MatchString(site.EnvironmentRevision) {
		return "", nil, fmt.Errorf("invalid site environment")
	}
	names := slices.Sorted(maps.Keys(site.Environment))
	var content strings.Builder
	for _, name := range names {
		switch name {
		case "PATH", "HOME", "PORT", "HOST", "NODE_ENV", "NODE_OPTIONS", "PHPRC", "PHP_INI_SCAN_DIR":
			return "", nil, fmt.Errorf("reserved environment variable")
		}
		value := site.Environment[name]
		if !envName.MatchString(name) || strings.HasPrefix(name, "LD_") || strings.HasPrefix(name, "HOSTKIT_") || strings.HasPrefix(name, "DOCKER_") ||
			len(value) > 8192 || strings.ContainsAny(value, "\r\n\x00") {
			return "", nil, fmt.Errorf("invalid site environment entry")
		}
		fmt.Fprintf(&content, "%s=%s\n", name, value)
	}
	return content.String(), names, nil
}
