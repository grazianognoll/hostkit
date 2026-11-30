package actions

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func TestComposeHardeningAndSiteManifests(t *testing.T) {
	req := containerInput{AccountInput: AccountInput{Tenant: isolationTenant, UID: 20000}, CPU: .5, Memory: 128, PIDs: 64}
	input := []byte("services:\n  web:\n    image: example/web:release\n    user: '0:0'\n    read_only: false\n    security_opt: [seccomp:unconfined]\n")
	output, err := hardenedCompose(input, req, true)
	if err != nil {
		t.Fatal(err)
	}
	var manifest composeManifest
	if err := yaml.Unmarshal(output, &manifest); err != nil {
		t.Fatal(err)
	}
	service := manifest.Services["web"]
	if service.User != "20000:20000" || service.CPU != .5 || service.Memory != "128m" ||
		service.Swap != service.Memory || service.PIDs != 64 || !service.ReadOnly ||
		!reflect.DeepEqual(service.Security, []string{"no-new-privileges:true"}) ||
		!reflect.DeepEqual(service.Drop, []string{"ALL"}) || service.Logging.Options["max-size"] != "10m" {
		t.Fatalf("incorrect container policy: %+v", service)
	}
	req.Memory = 256
	again, err := hardenedCompose(output, req, false)
	if err != nil || !bytes.Equal(output, again) {
		t.Fatalf("redeploy lost the effective limits: %s %v", again, err)
	}
	for _, field := range []string{
		"privileged: true", "network_mode: host", "devices: [/dev/sda]",
		"volumes: [/var/run/docker.sock:/var/run/docker.sock]",
		"env_file: [/etc/shadow]", "cap_add: [SYS_ADMIN]", "extends: {file: ../foreign.yml, service: web}",
	} {
		bad := "services:\n  web:\n    image: example/web:v1\n    " + field + "\n"
		if _, err := hardenedCompose([]byte(bad), req, true); err == nil {
			t.Errorf("accepted prohibited Compose directive %q", field)
		}
	}
	for _, bad := range []string{
		"include: [../other/compose.yml]\nservices: {}\n",
		"services: {web: {image: '${IMAGE}'}}\n",
		"services: {web: {image: nginx}}\n---\nservices: {}\n",
		"services: {}\n",
	} {
		if _, err := hardenedCompose([]byte(bad), req, true); err == nil {
			t.Errorf("accepted invalid Compose %q", bad)
		}
	}

	dir := t.TempDir()
	files, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer files.Close()
	if err := ensureClientDir(files); err != nil {
		t.Fatal(err)
	}
	executor := &Executor{files: files}
	if _, err := executor.siteComposeFiles(output, []int64{5, 5}); err == nil {
		t.Fatal("duplicate site IDs accepted")
	}
	if _, err := executor.siteComposeFiles(output, []int64{-1}); err == nil {
		t.Fatal("negative site ID accepted")
	}
	paths, err := executor.siteComposeFiles(output, []int64{5, 2})
	if err != nil || !reflect.DeepEqual(paths, []string{".hostkit/site-2.yml", ".hostkit/site-5.yml"}) {
		t.Fatalf("site paths: %v %v", paths, err)
	}
	for i, site := range []string{"site-2-web", "site-5-web"} {
		data, err := files.ReadFile(paths[i])
		if err != nil {
			t.Fatal(err)
		}
		var perSite composeManifest
		if err := yaml.Unmarshal(data, &perSite); err != nil || !reflect.DeepEqual(perSite.Services[site], service) {
			t.Fatalf("incorrect site policy: %s %v", data, err)
		}
	}
}

func TestQuotaLinuxCommands(t *testing.T) {
	home := "/srv/clients/" + isolationTenant
	tests := []struct {
		mode, options string
		apply, clear  []string
	}{
		{"xfs", "rw,prjquota",
			[]string{
				"xfs_quota -x -D /dev/null -P /dev/null -c project -s -d 0 -p " + home + " -p " + home + "/web -p " + home + "/logs -p " + home + "/tmp 20000 -- /srv/clients",
				"xfs_quota -x -D /dev/null -P /dev/null -c limit -p bsoft=0 bhard=8192k 20000 -- /srv/clients",
			}, []string{"xfs_quota -x -D /dev/null -P /dev/null -c limit -p bsoft=0 bhard=0k 20000 -- /srv/clients"}},
		{"ext4", "rw,usrquota",
			[]string{"setquota -u -- 20000 0 8192 0 0 /srv/clients"}, []string{"setquota -u -- 20000 0 0 0 0 /srv/clients"}},
		{"ext4", "rw,usrquota,prjquota",
			[]string{"setquota -u -- 20000 0 8192 0 0 /srv/clients",
				"chattr -p 20000 +P -- " + home,
				"chattr -p 20000 +P -- " + home + "/web",
				"chattr -p 20000 +P -- " + home + "/logs",
				"chattr -p 20000 +P -- " + home + "/tmp",
				"setquota -P -- 20000 0 8192 0 0 /srv/clients",
			}, []string{"setquota -u -- 20000 0 0 0 0 /srv/clients", "setquota -P -- 20000 0 0 0 0 /srv/clients"}},
	}
	for _, tt := range tests {
		t.Run(tt.mode+"/"+tt.options, func(t *testing.T) {
			var calls []string
			mount := "/srv/clients"
			host := fakeHost(func(_ context.Context, _ string, _ io.Reader, _ []string, name string, argv ...string) ([]byte, error) {
				if name == "findmnt" {
					return fmt.Appendf(nil, "%s %s %s\n", mount, tt.mode, tt.options), nil
				}
				calls = append(calls, name+" "+strings.Join(argv, " "))
				return nil, nil
			})
			backend := linuxQuota{tt.mode, "/srv/clients"}
			if err := backend.set(context.Background(), host, home, "20000", 8, true); err != nil || !reflect.DeepEqual(calls, tt.apply) {
				t.Fatalf("apply: %v %v", calls, err)
			}
			calls = nil
			if err := backend.set(context.Background(), host, home, "20000", 0, false); err != nil || !reflect.DeepEqual(calls, tt.clear) {
				t.Fatalf("clear: %v %v", calls, err)
			}
			calls = nil
			if err := backend.set(context.Background(), host, home+" -p /foreign", "20000", 8, true); err == nil || len(calls) != 0 {
				t.Fatal("quota path command injection accepted")
			}
			if err := backend.set(context.Background(), host, home, "20000 -p /foreign", 8, true); err == nil || len(calls) != 0 {
				t.Fatal("quota ID command injection accepted")
			}
			mount = "/foreign"
			if err := backend.set(context.Background(), host, home, "20000", 8, false); err == nil || len(calls) != 0 {
				t.Fatal("invalid quota mount accepted")
			}
		})
	}
}

func TestMeasureOnlyQuotaAndForeignTenant(t *testing.T) {
	t.Setenv("HOSTKIT_QUOTA_BACKEND", "none")
	base := t.TempDir()
	tenant := filepath.Join(base, isolationTenant)
	if err := os.Mkdir(tenant, 0700); err != nil {
		t.Fatal(err)
	}
	files, err := os.OpenRoot(tenant)
	if err != nil {
		t.Fatal(err)
	}
	defer files.Close()
	if err := os.Symlink("/etc/hosts", filepath.Join(tenant, "symlink")); err != nil {
		t.Fatal(err)
	}
	e := NewExecutor(NewRegistry(), base, nil)
	e.files = files
	e.host = fakeHost(func(context.Context, string, io.Reader, []string, string, ...string) ([]byte, error) {
		t.Fatal("unexpected host command for measurement-only quota")
		return nil, nil
	})
	if err := e.applyDiskQuota(context.Background(), AccountInput{Tenant: isolationTenant, UID: 20000}, 1); err != nil {
		t.Fatal(err)
	}
	if err := e.checkDiskLimit(1); err != nil {
		t.Fatal(err)
	}
	if err := files.WriteFile("payload", make([]byte, 1<<20), 0600); err != nil {
		t.Fatal(err)
	}
	if used, err := e.diskUsage(); err != nil || used != 1<<20 {
		t.Fatalf("wrong disk measure: %d %v", used, err)
	}
	payload := fmt.Appendf(nil, `{"tenant_linux_user":"%s","disk_limit_mb":1}`, isolationTenant)
	if _, err := e.Execute(ActionScaffoldTenantFiles, isolationTenant, payload); err == nil || !strings.Contains(err.Error(), "disk limit reached") {
		t.Fatalf("scaffold exceeded tenant quota: %v", err)
	}
	if _, err := e.Execute(ActionSetDiskQuota, "t0000000000000002", payload); err == nil || !strings.Contains(err.Error(), "does not match") {
		t.Fatalf("cross-tenant quota action accepted: %v", err)
	}
}

func TestSSHPolicyRollsBackAndValidatesBeforeReload(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HOSTKIT_SSHD_TENANTS_DIR", dir)
	path := filepath.Join(dir, isolationTenant+".conf")
	previous := []byte("Match User " + isolationTenant + "\n    PasswordAuthentication no\n")
	if err := os.WriteFile(path, previous, 0600); err != nil {
		t.Fatal(err)
	}
	for _, fail := range []string{"validate", "reload"} {
		t.Run(fail, func(t *testing.T) {
			var validated, reloaded bool
			e := NewExecutor(NewRegistry(), t.TempDir(), nil)
			e.host = fakeHost(func(_ context.Context, _ string, _ io.Reader, _ []string, name string, args ...string) ([]byte, error) {
				data, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				switch {
				case name == "/usr/sbin/sshd" && args[0] == "-T":
					lines := strings.Split(strings.ToLower(string(data)), "\n")
					for i := range lines {
						lines[i] = strings.TrimSpace(lines[i])
					}
					return []byte(strings.Join(lines, "\n") + "usepam yes\n"), nil
				case name == "/usr/sbin/sshd" && args[0] == "-t":
					if strings.Contains(string(data), "PasswordAuthentication yes") && fail == "validate" {
						return nil, errors.New("invalid SSH candidate")
					}
					validated = true
				case name == "systemctl":
					if !validated {
						t.Fatal("SSH reloaded without validation")
					}
					validated = false
					if strings.Contains(string(data), "PasswordAuthentication yes") {
						if fail != "reload" {
							t.Fatal("invalid candidate reloaded")
						}
						return nil, errors.New("SSH reload failed")
					}
					reloaded = true
				default:
					t.Fatalf("unexpected host command %s %v", name, args)
				}
				return nil, nil
			})
			enabled := true
			err := e.configureSSH(context.Background(), isolationTenant, &enabled)
			current, readErr := os.ReadFile(path)
			if err == nil || readErr != nil || !bytes.Equal(current, previous) || !reloaded {
				t.Fatalf("SSH rollback failed: %v %v %s", err, readErr, current)
			}
		})
	}
}
