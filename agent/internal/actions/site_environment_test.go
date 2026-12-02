package actions

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func TestSiteEnvironmentIsLiteralAndFileBacked(t *testing.T) {
	const secret = "space ${MISSING} 'quoted' \"quoted\" #comment \\ backslash"
	site := siteDeployment{ID: 7, Runtime: "php", Version: "8.4",
		Environment: map[string]string{"API_TOKEN": secret}, EnvironmentRevision: strings.Repeat("a", 64)}
	manifest, config, err := renderSite(isolationTenant, site, "20000", 1, 128, 64)
	if err != nil {
		t.Fatal(err)
	}
	content, err := yaml.Marshal(manifest)
	if err != nil || strings.Contains(string(content), secret) || !strings.Contains(string(content), "format: raw") {
		t.Fatal("compose did not use a separate raw environment file")
	}
	if config[siteEnvPath(site.ID)] != "API_TOKEN="+secret+"\n" || len(manifest.Services["site-7-web"].EnvFile) != 0 {
		t.Fatal("environment file or service assignment was incorrect")
	}
	found := false
	for path, body := range config {
		if strings.HasSuffix(path, "fpm.conf") {
			found = strings.Contains(body, "clear_env = yes") && strings.Contains(body, "env[API_TOKEN] = $API_TOKEN")
		}
	}
	if !found {
		t.Fatal("FPM did not explicitly pass the saved variable")
	}

	for name, value := range map[string]string{"A\nB": "x", "PATH": "x", "DOCKER_HOST": "x", "LD_PRELOAD": "x", "NODE_ENV": "x", "APP": "a\nb", "APP2": strings.Repeat("x", 8193)} {
		bad := site
		bad.Environment = map[string]string{name: value}
		if _, _, err := renderSite(isolationTenant, bad, "20000", 1, 128, 64); err == nil {
			t.Errorf("accepted invalid environment name %q or value", name)
		}
	}
}

func TestApplyEnvironmentCannotCrossTenant(t *testing.T) {
	e := NewExecutor(NewRegistry(), t.TempDir(), nil)
	e.host = fakeHost(func(context.Context, string, io.Reader, []string, string, ...string) ([]byte, error) {
		t.Fatal("foreign apply operation called the host")
		return nil, nil
	})
	if !e.registry.IsAllowed(ActionSiteApplyEnvironment) || !e.registry.IsAllowed(ActionSiteLogs) {
		t.Fatal("new site action missing from registry")
	}
	if _, err := e.Execute(ActionSiteApplyEnvironment, "t0000000000000002", []byte(fmt.Sprintf(`{"tenant_linux_user":%q,"site_id":7}`, isolationTenant))); err == nil {
		t.Fatal("foreign environment apply accepted")
	}
}

func TestSiteEnvironmentFileModeAndRemoval(t *testing.T) {
	dir := t.TempDir()
	files, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer files.Close()
	if err := ensureClientDir(files); err != nil {
		t.Fatal(err)
	}
	e := NewExecutor(NewRegistry(), dir, nil)
	e.files = files
	e.host = fakeHost(func(context.Context, string, io.Reader, []string, string, ...string) ([]byte, error) { return nil, nil })
	site := siteDeployment{ID: 7, Runtime: "node", Version: "22", Environment: map[string]string{"APP": "value"}, EnvironmentRevision: strings.Repeat("b", 64)}
	req := containerInput{AccountInput: AccountInput{Tenant: isolationTenant, UID: 20000}, Sites: []siteDeployment{site}, CPU: 1, Memory: 128, PIDs: 64}
	policy := []byte("services: {}")
	if _, err := e.siteComposeFiles(policy, req); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, siteEnvPath(7))
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatal("environment file permissions are not 0600")
	}
	req.Sites[0].Environment = nil
	if _, err := e.siteComposeFiles(policy, req); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("removed environment left an on-disk file")
	}
}
