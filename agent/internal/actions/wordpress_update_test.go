package actions

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/emanuele/hostkit/agent/internal/wordpress"
	"gopkg.in/yaml.v3"
)

func TestWordPressUpdateCommands(t *testing.T) {
	for _, tc := range []struct {
		mode            string
		plugins, themes bool
		want            [][]string
	}{
		{"minor", false, false, [][]string{{"core", "update", "--minor"}, {"core", "update-db"}}},
		{"major", true, true, [][]string{{"core", "update"}, {"plugin", "update", "--all"}, {"theme", "update", "--all"}, {"core", "update-db"}}},
		{"none", false, true, [][]string{{"theme", "update", "--all"}, {"core", "update-db"}}},
		{"none", false, false, nil},
		{"minor;touch /tmp/pwn", false, false, nil},
	} {
		got, err := wordpressUpdateCommands(wordpressInstallInput{Core: tc.mode, Plugins: tc.plugins, Themes: tc.themes})
		if (err != nil) != (tc.want == nil) || !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s: got %v (%v), want %v", tc.mode, got, err, tc.want)
		}
	}
}

type wordpressSnapshotHost struct{ fakeHost }

func (h wordpressSnapshotHost) exchange(left, right string) error {
	tmp := left + "-exchange"
	if err := os.Rename(left, tmp); err != nil {
		return err
	}
	if err := os.Rename(right, left); err != nil {
		return err
	}
	return os.Rename(tmp, right)
}

func TestWordPressSnapshotAndRestore(t *testing.T) {
	t.Setenv("HOSTKIT_DB_ALLOW_UNVERIFIED_TLS", "1")
	t.Setenv("HOSTKIT_MYSQL_ADMIN_CA", "")
	t.Setenv("HOSTKIT_MYSQL_ADMIN_PASSWORD", "operator-secret")
	home := t.TempDir()
	root, err := os.OpenRoot(home)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	req := wordpressInstallInput{
		siteCommandInput: siteCommandInput{AccountInput: AccountInput{Tenant: isolationTenant, UID: int64(os.Getuid())}, SiteID: 7},
		IncludeUploads:   true,
		JobID:            3, DBName: isolationTenant + "_blog", DBUser: isolationTenant + "_user",
	}
	public := sitePublicPath(req.SiteID)
	parent := filepath.Join(filepath.Dir(public), ".wordpress-snapshots")
	for _, name := range []string{".hostkit", public, filepath.Join(parent, "1"), filepath.Join(parent, "2"), wordpressUploadsPath(req.SiteID)} {
		if err := root.MkdirAll(name, 0700); err != nil {
			t.Fatal(err)
		}
	}
	for name, data := range map[string][]byte{
		"index.php":     []byte("before"),
		"wp-config.php": wordpress.Config(wordpress.DatabaseConfig{Name: req.DBName, User: req.DBUser, Host: "mysql", Password: "site-secret"}),
	} {
		if err := atomicWrite(root, filepath.Join(public, name), data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	media := filepath.Join(wordpressUploadsPath(req.SiteID), "image.png")
	if err := atomicWrite(root, media, []byte("original media"), 0600); err != nil {
		t.Fatal(err)
	}
	manifest, _, err := renderSite(isolationTenant, siteDeployment{ID: 7, Runtime: "php", Version: "8.4", WordPress: true}, "20000", 1, 128, 64)
	if err != nil {
		t.Fatal(err)
	}
	body, err := yaml.Marshal(manifest)
	if err != nil {
		t.Fatal(err)
	}
	if err := atomicWrite(root, siteManifestPath(7), body, 0600); err != nil {
		t.Fatal(err)
	}
	var dumps, restores, drops int
	host := wordpressSnapshotHost{fakeHost(func(_ context.Context, _ string, input io.Reader, _ []string, name string, args ...string) ([]byte, error) {
		if strings.Contains(strings.Join(args, " "), "operator-secret") || strings.Contains(strings.Join(args, " "), "site-secret") {
			t.Fatal("secret in argv")
		}
		switch name {
		case "mysql":
			sql, _ := io.ReadAll(input)
			switch {
			case strings.HasPrefix(string(sql), "SELECT SUBSTRING_INDEX"):
				return []byte("172.31.250.2\n"), nil
			case strings.HasPrefix(string(sql), "SELECT EXISTS"):
				return []byte("0\n"), nil
			case strings.HasPrefix(string(sql), "DROP USER IF EXISTS"):
				drops++
			case strings.HasPrefix(string(sql), "CREATE USER"):
			case strings.HasPrefix(string(sql), "GRANT ALL"):
				if !strings.Contains(string(sql), "`"+mysqlGrantDatabase(req.DBName)+"`.*") {
					t.Fatal("backup account grant was not scoped")
				}
			case string(sql) == "snapshot-sql":
				restores++
				if !slices.Contains(args, "--binary-mode") || !slices.Contains(args, "--local-infile=0") {
					t.Fatal("restore command does not disable unsafe client operations")
				}
			default:
				t.Fatalf("unexpected SQL %s", sql)
			}
		case "mysqldump":
			dumps++
			if !slices.Equal(args[len(args)-2:], []string{"--", req.DBName}) || !strings.HasPrefix(args[0], "--defaults-file=") {
				t.Fatalf("unexpected dump argv %v", args)
			}
			file := strings.TrimPrefix(args[0], "--defaults-file=")
			if info, err := os.Stat(file); err != nil || info.Mode().Perm() != 0600 {
				t.Fatal("MySQL defaults are not private")
			}
			return []byte("snapshot-sql"), nil
		case "docker":
			if slices.Contains(args, "up") {
				return nil, nil
			}
			if args[0] == "compose" && slices.Contains(args, "ps") {
				return []byte("[{\"Service\":\"site-7-web\",\"State\":\"running\"},{\"Service\":\"site-7-fpm\",\"State\":\"running\"}]"), nil
			}
		default:
			t.Fatalf("unexpected host executable %s", name)
		}
		return nil, nil
	})}
	e := Executor{files: root, host: host}
	snapshot := filepath.Join(parent, "3")
	if err := root.Symlink("index.php", filepath.Join(public, "link.php")); err != nil {
		t.Fatal(err)
	}
	if err := e.snapshotWordPress(t.Context(), req, home, public, parent, snapshot, "binding"); err == nil || dumps != 0 {
		t.Fatal("snapshot accepted a symlink")
	}
	if err := root.Remove(filepath.Join(public, "link.php")); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := e.snapshotWordPress(t.Context(), req, home, public, parent, snapshot, "binding"); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := root.Stat(filepath.Join(parent, "1")); !os.IsNotExist(err) {
		t.Fatal("oldest snapshot was not pruned")
	}
	if err := atomicWrite(root, filepath.Join(public, "index.php"), []byte("after"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := atomicWrite(root, filepath.Join(public, "new.php"), []byte("new"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := atomicWrite(root, media, []byte("pushed media"), 0600); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := e.restoreWordPress(t.Context(), req, home, public, snapshot); err != nil {
			t.Fatal(err)
		}
	}
	data, err := root.ReadFile(filepath.Join(public, "index.php"))
	if err != nil || string(data) != "before" || dumps != 1 || restores != 1 || drops != 2 {
		t.Fatal(fmt.Sprintf("restore did not converge: %q %v, dumps=%d restores=%d drops=%d", data, err, dumps, restores, drops))
	}
	if _, err := root.Stat(filepath.Join(public, "new.php")); !os.IsNotExist(err) {
		t.Fatal("rollback retained a file added by the update")
	}
	if mediaBytes, err := root.ReadFile(media); err != nil || string(mediaBytes) != "original media" {
		t.Fatalf("rollback did not restore uploads: %q %v", mediaBytes, err)
	}

}

func TestWordPressUpdateRunnerUsesWritableTenantBindAndInternalNetwork(t *testing.T) {
	home := t.TempDir()
	root, err := os.OpenRoot(home)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if err := root.Mkdir(".hostkit", 0700); err != nil {
		t.Fatal(err)
	}
	site := siteDeployment{ID: 7, Runtime: "php", Version: "8.4", WordPress: true, PHPSettings: map[string]string{"extensions": "mysqli,zip"}}
	manifest, _, err := renderSite(isolationTenant, site, "20000", 1, 128, 64)
	if err != nil {
		t.Fatal(err)
	}
	const fpm = "site-7-fpm"
	const db = "site-7-db"
	network := siteNetworkName(isolationTenant, 7, "db")
	id, digest := strings.Repeat("a", 64), strings.Repeat("b", 64)
	runs, stops := 0, 0
	host := fakeHost(func(_ context.Context, _ string, _ io.Reader, _ []string, exe string, args ...string) ([]byte, error) {
		if exe != "docker" {
			t.Fatalf("unexpected runner executable %s", exe)
		}
		switch {
		case args[0] == "ps" && slices.Contains(args, "label=com.docker.compose.service="+fpm):
			return []byte(id), nil
		case args[0] == "ps":
			return nil, nil
		case slices.Equal(args, []string{"container", "inspect", "--", id}):
			return fmt.Appendf(nil, `[{"Id":%q,"Image":%q,"Config":{"User":"20000:20000","Labels":{"com.docker.compose.project":%q,"com.docker.compose.project.working_dir":%q,"com.docker.compose.service":%q,"com.docker.compose.oneoff":"False"}}}]`,
				id, "sha256:"+digest, isolationTenant, home, fpm), nil
		case args[0] == "network" && args[1] == "ls":
			return []byte("bridge-id"), nil
		case args[0] == "network" && args[1] == "inspect":
			return fmt.Appendf(nil, `{"Id":"bridge-id","Driver":"bridge","Internal":true,"Labels":{%q:%q},"IPAM":{"Config":[{"Subnet":"172.30.128.0/28"}]}}`, siteNetworkOwner, network), nil
		case args[0] == "compose" && slices.Contains(args, "stop"):
			stops++
			return nil, nil
		case args[0] == "compose" && slices.Contains(args, "run"):
			runs++
			raw, err := root.ReadFile(".hostkit/wordpress-run.yml")
			if err != nil {
				t.Fatal(err)
			}
			var spec siteManifest
			if err := yaml.Unmarshal(raw, &spec); err != nil {
				t.Fatal(err)
			}
			svc := spec.Services[wordpressService]
			if len(spec.Services) != 1 || svc.User != "20000:20000" || !svc.ReadOnly ||
				len(svc.Volumes) != 2 || svc.Volumes[0].ReadOnly || svc.Volumes[0].Target != siteWebRoot ||
				!svc.Volumes[1].ReadOnly || svc.Volumes[1].Target != "/run/hostkit" ||
				!slices.Equal(svc.Networks, []string{db}) || len(spec.Networks) != 1 || spec.Networks[db].Name != network ||
				!slices.Contains(svc.Entrypoint, "--require=/run/hostkit/metadata.php") ||
				!slices.Equal(svc.Entrypoint[len(svc.Entrypoint)-3:], []string{"core", "update", "--minor"}) {
				t.Fatalf("unexpected update runner manifest: %s", raw)
			}
			return nil, nil
		default:
			t.Fatalf("unexpected docker arguments %v", args)
			return nil, nil
		}
	})
	e := Executor{files: root, host: host}
	req := wordpressInstallInput{
		siteCommandInput: siteCommandInput{AccountInput: AccountInput{Tenant: isolationTenant, UID: 20000}, SiteID: 7},
		Hostname:         "example.test",
	}
	relay := readOnlySiteBind(".hostkit/relay", "/run/hostkit")
	err = e.runWordPressCLI(t.Context(), req, home, sitePublicPath(7), site, manifest, true, &relay, func(run wordpressCLI) error {
		return run(time.Second, nil, io.Discard, "core", "update", "--minor")
	})
	if err != nil || runs != 1 || stops != 1 {
		t.Fatalf("runner did not execute: runs=%d stops=%d %v", runs, stops, err)
	}
}
