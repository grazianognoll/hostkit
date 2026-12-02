package actions

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"
)

func TestWordPressPreflightAndPublishResume(t *testing.T) {
	t.Setenv("HOSTKIT_AGENT_MODE", "")
	root := t.TempDir()
	home := filepath.Join(root, isolationTenant)
	const siteID int64 = 7
	public := filepath.Join(home, sitePublicPath(siteID))
	for _, dir := range []string{filepath.Join(home, ".hostkit"), public} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	write := func(name, contents string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(home, name), []byte(contents), 0600); err != nil {
			t.Fatal(err)
		}
	}
	manifest, _, err := renderSite(isolationTenant, siteDeployment{ID: siteID, Runtime: "php", Version: "8.4"}, "20000", 1, 128, 64)
	if err != nil {
		t.Fatal(err)
	}
	body, err := yaml.Marshal(manifest)
	if err != nil {
		t.Fatal(err)
	}
	write(siteManifestPath(siteID), string(body))
	write(".hostkit/development-uid", "20000")
	e := NewExecutor(NewRegistry(), root, nil)
	e.host = fakeHost(func(_ context.Context, _ string, input io.Reader, _ []string, exe string, args ...string) ([]byte, error) {
		if exe == "getent" {
			return fmt.Appendf(nil, "%s:x:20000:20000::%s:%s\n", isolationTenant, home, tenantShell), nil
		}
		t.Fatalf("unexpected host operation %s", exe)
		return nil, nil
	})
	req := wordpressInstallInput{
		siteCommandInput: siteCommandInput{AccountInput: AccountInput{Tenant: isolationTenant, UID: 20000}, SiteID: siteID},
		JobID:            9, Version: "7.1.5", Hostname: "blog.example.test", Title: `Summer's "$(title)"`,
		AdminUser: "site-admin", AdminEmail: "admin+blog@example.test", AdminPassword: strings.Repeat("a", 28),
		DBName: isolationTenant + "_wpdb", DBUser: isolationTenant + "_wpuser", DBPassword: strings.Repeat("b", 28),
	}
	execute := func(action, tenant string, req wordpressInstallInput) (string, error) {
		t.Helper()
		raw, err := json.Marshal(req)
		if err != nil {
			t.Fatal(err)
		}
		return e.ExecuteContext(t.Context(), action, tenant, raw)
	}
	if result, err := execute(ActionWordPressPreflight, isolationTenant, req); err != nil || result != "ready" {
		t.Fatalf("empty webroot result %q: %v", result, err)
	}
	write(filepath.Join(sitePublicPath(siteID), ".keep"), "custom file")
	if result, err := execute(ActionWordPressPreflight, isolationTenant, req); err != nil || result != "not_empty" {
		t.Fatalf("non-empty webroot result %q: %v", result, err)
	}
	foreignSite := req
	foreignSite.SiteID++
	for _, action := range []string{ActionWordPressPreflight, ActionWordPressCoreVersion, ActionWordPressSnapshot, ActionWordPressUpdate, ActionWordPressHealth, ActionWordPressRestore} {
		if _, err := execute(action, "t0000000000000002", req); !errors.Is(err, ErrScope) {
			t.Fatalf("wrong signed tenant was accepted by %s: %v", action, err)
		}
		if _, err := execute(action, isolationTenant, foreignSite); err == nil {
			t.Fatalf("%s accepted a site without a tenant-owned manifest", action)
		}
	}
	foreignDB := req
	foreignDB.DBName = "t0000000000000002_wpdb"
	if _, err := execute(ActionWordPressInstall, isolationTenant, foreignDB); !errors.Is(err, ErrScope) {
		t.Fatalf("foreign database was accepted: %v", err)
	}
	for _, action := range []string{ActionWordPressSnapshot, ActionWordPressUpdate, ActionWordPressHealth, ActionWordPressRestore} {
		if _, err := execute(action, isolationTenant, foreignDB); !errors.Is(err, ErrScope) {
			t.Fatalf("%s accepted a foreign database: %v", action, err)
		}
	}

	for _, edit := range []func(*wordpressInstallInput){
		func(r *wordpressInstallInput) { r.AdminUser = "--require=file.php" },
		func(r *wordpressInstallInput) { r.AdminEmail = "Name <admin@example.test>" },
		func(r *wordpressInstallInput) { r.Title = "control\x00text" },
		func(r *wordpressInstallInput) { r.Hostname = "blog.example.test/wp-admin" },
	} {
		bad := req
		edit(&bad)
		if _, err := execute(ActionWordPressInstall, isolationTenant, bad); err == nil {
			t.Fatal("invalid install fields were accepted")
		}
	}
	req.ConfirmOverwrite = true
	work := filepath.Join(siteReleaseBase(siteID), ".wordpress-9")
	app := filepath.Join(work, "app")
	if err := os.MkdirAll(filepath.Join(home, app), 0700); err != nil {
		t.Fatal(err)
	}
	write(filepath.Join(app, "index.php"), "installed files")
	write(filepath.Join(work, "ready"), "")
	// Simulate a crash after moving the old webroot, before publishing staging.
	if err := os.Rename(public, filepath.Join(home, work, "previous-public")); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if result, err := execute(ActionWordPressInstall, isolationTenant, req); err != nil || result != "installed" {
			t.Fatalf("publish resume result %q: %v", result, err)
		}
	}
	got, err := os.ReadFile(filepath.Join(public, "index.php"))
	if err != nil || string(got) != "installed files" {
		t.Fatalf("staged release not published: %v", err)
	}
	prior, err := os.ReadFile(filepath.Join(home, work, "previous-public", ".keep"))
	if err != nil || string(prior) != "custom file" {
		t.Fatalf("previous release not retained: %v", err)
	}
}

func TestWordPressUploadsAreConstrainedToPHPAndNginxServesThemStatically(t *testing.T) {
	extensions := map[string]string{"extensions": "mysqli,gd,intl,zip,exif,opcache"}
	for _, wordpress := range []bool{false, true} {
		site := siteDeployment{ID: 7, Runtime: "php", Version: "8.4", WordPress: wordpress, PHPSettings: extensions}
		manifest, configs, err := renderSite(isolationTenant, site, "20000", 1, 128, 64)
		if err != nil {
			t.Fatal(err)
		}
		for name, service := range manifest.Services {
			index := slices.IndexFunc(service.Volumes, func(v siteBind) bool { return v.Target == wordpressUploadsTarget })
			if wordpress != (index >= 0) {
				t.Fatalf("unexpected writable media exposure on %s", name)
			}
			if index >= 0 {
				bind := service.Volumes[index]
				if bind.ReadOnly != strings.HasSuffix(name, "-web") || bind.Source != "./"+wordpressUploadsPath(site.ID) {
					t.Fatalf("wrong media mount for %s: %+v", name, bind)
				}
			}
		}
		for path, cfg := range configs {
			if strings.HasSuffix(path, "nginx.conf") && wordpress {
				deny := strings.Index(cfg, "location ^~ /wp-content/uploads/")
				fastCGI := strings.Index(cfg, "fastcgi_pass")
				if deny < 0 || fastCGI < deny || !strings.Contains(cfg, "try_files $uri $uri/ /index.php?$args") {
					t.Fatal("WordPress nginx lacks static uploads handling or front controller")
				}
			}
		}
	}
}

func TestWordPressRunnerUsesTenantContainerAndStdin(t *testing.T) {
	t.Setenv("HOSTKIT_AGENT_MODE", "")
	home := t.TempDir()
	if err := os.Mkdir(filepath.Join(home, ".hostkit"), 0700); err != nil {
		t.Fatal(err)
	}
	root, err := os.OpenRoot(home)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	const siteID int64 = 7
	site := siteDeployment{
		ID: siteID, Runtime: "php", Version: "8.4",
		PHPSettings: map[string]string{"extensions": "mysqli,gd,intl,zip,exif,opcache"},
	}
	manifest, _, err := renderSite(isolationTenant, site, "20000", 1, 128, 64)
	if err != nil {
		t.Fatal(err)
	}
	network := siteNetworkName(isolationTenant, siteID, "db")
	image := "sha256:" + strings.Repeat("d", 64)
	id := strings.Repeat("a", 64)
	req := wordpressInstallInput{
		siteCommandInput: siteCommandInput{SiteID: siteID, AccountInput: AccountInput{Tenant: isolationTenant, UID: 20000}},
		Hostname:         "blog.example.test", Title: `Summer's $(blog)`, Locale: "fr_FR",
		AdminUser: "site-admin", AdminEmail: "owner+blog@example.test",
		AdminPassword: strings.Repeat("A", 26), DBPassword: strings.Repeat("B", 26),
	}
	var runs int
	checking, extensions := false, false
	stopped, restarted := false, false
	host := fakeHost(func(_ context.Context, _ string, input io.Reader, _ []string, name string, args ...string) ([]byte, error) {
		if name != "docker" {
			t.Fatalf("unexpected executable %s", name)
		}
		call := strings.Join(args, " ")
		if strings.Contains(call, req.AdminPassword) || strings.Contains(call, req.DBPassword) {
			t.Fatal("secret in Docker arguments")
		}
		switch {
		case args[0] == "ps" && strings.Contains(call, "{{json"):
			return json.Marshal(home)
		case args[0] == "ps" && strings.Contains(call, "service="+wordpressService):
			return nil, nil
		case args[0] == "ps" && strings.Contains(call, "service=site-7-fpm"):
			return []byte(id), nil
		case slices.Equal(args[:2], []string{"container", "inspect"}):
			return json.Marshal([]map[string]any{{
				"Id": id, "Image": image, "Config": map[string]any{"User": "20000:20000",
					"Labels": map[string]string{"com.docker.compose.project": isolationTenant,
						"com.docker.compose.project.working_dir": home, "com.docker.compose.service": "site-7-fpm",
						"com.docker.compose.oneoff": "False"}},
			}})
		case slices.Equal(args[:2], []string{"network", "ls"}):
			return []byte("network-id"), nil
		case slices.Equal(args[:2], []string{"network", "inspect"}):
			return fmt.Appendf(nil, `{"Id":"network-id","Driver":"bridge","Internal":true,"Labels":{"%s":%q},"IPAM":{"Config":[{"Subnet":"172.30.128.0/28"}]}}`, siteNetworkOwner, network), nil
		case args[0] == "compose" && slices.Contains(args, "stop"):
			stopped = true
			return nil, nil
		case args[0] == "compose" && slices.Contains(args, "start"):
			restarted = true
			return nil, nil
		case args[0] == "compose" && slices.Contains(args, "run"):
			runs++
			serviceName, path := wordpressService, ".hostkit/wordpress-run.yml"
			if checking {
				serviceName, path = "hostkit-wordpress-version", ".hostkit/wordpress-version.yml"
			}
			raw, err := root.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			var generated siteManifest
			if yaml.Unmarshal(raw, &generated) != nil || strings.Contains(string(raw), req.AdminPassword) || strings.Contains(string(raw), req.DBPassword) {
				t.Fatal("invalid or sensitive runner manifest")
			}
			svc := generated.Services[serviceName]
			if extensions {
				if stopped || restarted || svc.NetworkMode != "" || !slices.Equal(svc.Networks, []string{"site-7-db"}) ||
					len(svc.Volumes) != 2 || !svc.Volumes[0].ReadOnly || !svc.Volumes[1].ReadOnly ||
					svc.Volumes[1].Target != "/run/hostkit" || !slices.Contains(svc.Entrypoint, "--require=/run/hostkit/metadata.php") ||
					!slices.Equal(svc.Entrypoint[len(svc.Entrypoint)-4:], []string{"theme", "list", "--update=available", "--format=json"}) {
					t.Fatalf("unsafe extension runner: %+v", svc)
				}
				return []byte("[]"), nil
			}
			if checking {
				if stopped || restarted || svc.NetworkMode != "none" || len(svc.Networks) != 0 ||
					len(svc.Volumes) != 1 || !svc.Volumes[0].ReadOnly || svc.Volumes[0].Source != "./sites/7/public" ||
					!slices.Equal(svc.Entrypoint[len(svc.Entrypoint)-2:], []string{"core", "version"}) {
					t.Fatalf("unsafe core version runner: %+v", svc)
				}
				return []byte("7.1.6\n"), nil
			}
			if !stopped || restarted {
				t.Fatal("transient install used the PHP service budget concurrently")
			}

			if !svc.ReadOnly || !svc.Init || svc.User != "20000:20000" || svc.Image != image || svc.Logging.Driver != "none" ||
				!slices.Equal(svc.Networks, []string{"site-7-db"}) || len(svc.Volumes) != 2 ||
				svc.Volumes[0].Target != siteWebRoot || !svc.Volumes[0].ReadOnly ||
				svc.Volumes[1].ReadOnly || svc.Volumes[1].Target != wordpressUploadsTarget ||
				!slices.Equal(svc.Security, []string{"no-new-privileges:true"}) || !slices.Equal(svc.Drop, []string{"ALL"}) {
				t.Fatalf("unsafe runner manifest: %+v", svc)
			}
			stdin, err := io.ReadAll(input)
			if err != nil {
				t.Fatal(err)
			}
			if runs == 1 {
				if !slices.Contains(svc.Entrypoint, "--title=Summer's $$(blog)") ||
					!slices.Contains(svc.Entrypoint, "--admin_email=owner+blog@example.test") ||
					!slices.Contains(svc.Entrypoint, "--prompt=admin_password") || string(stdin) != req.AdminPassword+"\n" {
					t.Fatal("installer did not preserve title, email or credential channel")
				}
			} else {
				var verification [2]string
				if !slices.Contains(svc.Entrypoint, "eval") || json.Unmarshal(stdin, &verification) != nil ||
					verification != [2]string{req.AdminUser, req.AdminPassword} {
					t.Fatal("administrator credentials were not verified")
				}
			}
			return nil, nil
		default:
			t.Fatalf("unrecognized host operation %v", args)
			return nil, nil
		}
	})
	e := &Executor{host: host, files: root}
	if err := e.runWordPress(t.Context(), req, home, "sites/7/.wordpress-1/app", site, manifest); err != nil {
		t.Fatal(err)
	}
	if !restarted || runs != 2 {
		t.Fatalf("expected two WP-CLI invocations and PHP restart, got %d, restarted %t", runs, restarted)
	}
	if _, err := root.Lstat(".hostkit/wordpress-run.yml"); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("transient manifest was retained")
	}
	checking, stopped, restarted = true, false, false
	var output wordpressVersionOutput
	if err := e.withWordPressCLI(t.Context(), req, home, "sites/7/public", site, manifest, false, func(run wordpressCLI) error {
		return run(time.Second, nil, &output, "core", "version")
	}); err != nil {
		t.Fatal(err)
	}
	if output.String() != "7.1.6\n" || stopped || restarted || runs != 3 {
		t.Fatalf("unexpected version probe output or service change: %q", output.String())
	}
	if _, err := output.Write(make([]byte, 65)); err == nil {
		t.Fatal("oversized output was accepted")
	}
	extensions = true
	bind := readOnlySiteBind(".hostkit/wp-meta-test", "/run/hostkit")
	if err := e.runWordPressCLI(t.Context(), req, home, "sites/7/public", site, manifest, false, &bind, func(run wordpressCLI) error {
		return run(time.Second, nil, io.Discard, "theme", "list", "--update=available", "--format=json")
	}); err != nil {
		t.Fatal(err)
	}
	if runs != 4 {
		t.Fatalf("expected extension runner to execute, got %d WP-CLI invocations", runs)
	}

}
