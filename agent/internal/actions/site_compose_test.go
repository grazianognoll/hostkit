package actions

import (
	"bytes"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func TestSiteComposeGolden(t *testing.T) {
	for _, runtime := range []siteDeployment{
		{ID: 42, Runtime: "static", Domains: []string{"www.example.test", "example.test", "example.test"}},
		{ID: 42, Runtime: "php", Version: "8.4", Domains: []string{"php.example.test"}},
		{ID: 42, Runtime: "node", Version: "22"},
	} {
		t.Run(runtime.Runtime, func(t *testing.T) {
			manifest, config, err := renderSite(isolationTenant, runtime, "20000", .5, 128, 64)
			if err != nil {
				t.Fatal(err)
			}
			content, err := yaml.Marshal(manifest)
			if err != nil {
				t.Fatal(err)
			}
			path := filepath.Join("testdata", runtime.Runtime+".compose.yml")
			if os.Getenv("HOSTKIT_UPDATE_WEBSITE_GOLDENS") == "1" {
				if err := os.WriteFile(path, content, 0644); err != nil {
					t.Fatal(err)
				}
			}
			expected, err := os.ReadFile(path)
			if err != nil || !bytes.Equal(expected, content) {
				t.Fatalf("unexpected manifest (%v)\n%s", err, content)
			}
			for _, service := range manifest.Services {
				for _, bind := range service.Volumes {
					if bind.Source == "./.hostkit/site-42.socket" {
						if bind.Target != "/run/hostkit-fpm" || bind.ReadOnly == strings.Contains(service.Image, "php:") {
							t.Fatalf("invalid socket bind %+v", bind)
						}
						continue
					}
					if !bind.ReadOnly || bind.Bind.CreateHostPath ||
						(bind.Source != "./sites/42/public" && !strings.HasPrefix(bind.Source, "./.hostkit/site-42-")) {
						t.Fatalf("invalid host mount %+v", bind)
					}
				}
			}
			if runtime.Runtime == "php" {
				for path, body := range config {
					if strings.HasSuffix(path, "nginx.conf") && !strings.Contains(body, "fastcgi_pass unix:/run/hostkit-fpm/site.sock;") {
						t.Fatal(body)
					}
				}
			}
		})
	}
}

func TestSiteComposeRejectsUntrustedDeployment(t *testing.T) {
	for _, site := range []siteDeployment{
		{ID: -1, Runtime: "static"},
		{ID: 1, Runtime: "node", Version: "22\nprivileged: true"},
		{ID: 1, Runtime: "php", Version: "../../outside"},
		{ID: 1, Runtime: "../../static"},
		{ID: 1, Runtime: "static", Domains: []string{"a.test`) || HostRegexp(`.*"}},
		{ID: 1, Runtime: "static", Domains: []string{"${CUSTOM_HOST}"}},
	} {
		if _, _, err := renderSite(isolationTenant, site, "20000", 1, 128, 64); err == nil {
			t.Errorf("accepted invalid deployment %+v", site)
		}
	}
	if _, _, err := renderSite("../tenant", siteDeployment{ID: 1, Runtime: "static"}, "20000", 1, 128, 64); err == nil {
		t.Fatal("accepted invalid tenant")
	}
}

func TestSiteComposePathsAndSymlinkRejection(t *testing.T) {
	files, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer files.Close()
	if err := ensureClientDir(files); err != nil {
		t.Fatal(err)
	}
	executor := &Executor{files: files, host: fakeHost(nil)}
	req := containerInput{AccountInput: AccountInput{Tenant: isolationTenant, UID: 20000}, CPU: 1, Memory: 128, PIDs: 64}
	policy, err := hardenedCompose([]byte(defaultComposeTemplate()+"x-hostkit-domains: {rules: [old]}\n"), req, false)
	if err != nil || bytes.Contains(policy, []byte("x-hostkit-domains")) {
		t.Fatalf("legacy metadata survived: %s %v", policy, err)
	}
	req.Sites = []siteDeployment{{ID: 5, Runtime: "static"}, {ID: 5, Runtime: "static"}}
	if _, err := executor.siteComposeFiles(policy, req); err == nil {
		t.Fatal("accepted duplicate site")
	}
	req.Sites[1].ID = 2
	paths, err := executor.siteComposeFiles(policy, req)
	if err != nil || !reflect.DeepEqual(paths, []string{".hostkit/site-2.yml", ".hostkit/site-5.yml"}) {
		t.Fatalf("site paths: %v %v", paths, err)
	}
	if err := files.Remove("sites/5/public"); err != nil {
		t.Fatal(err)
	}
	outside := t.TempDir()
	if err := files.Symlink(outside, "sites/5/public"); err != nil {
		t.Fatal(err)
	}
	if _, err := executor.siteComposeFiles(policy, req); err == nil {
		t.Fatal("accepted foreign bind source")
	}
	scoped := NewExecutor(NewRegistry(), t.TempDir(), nil)
	if _, err := scoped.Execute(ActionDeployTenantStack, isolationTenant,
		[]byte(`{"tenant_linux_user":"t0000000000000002","sites":[{"id":5,"runtime":"static"}]}`)); err == nil {
		t.Fatal("accepted deployment for a different signed tenant")
	}
}
