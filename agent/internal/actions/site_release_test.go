package actions

import (
	"archive/zip"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/emanuele/hostkit/agent/internal/deployarchive"
)

func releaseTestRoot(t *testing.T) (*Executor, string) {
	t.Helper()
	home := filepath.Join(t.TempDir(), backupTestTenant)
	if err := os.Mkdir(home, 0700); err != nil {
		t.Fatal(err)
	}
	root, err := os.OpenRoot(home)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { root.Close() })
	e := NewExecutor(NewRegistry(), filepath.Dir(home), nil)
	e.files = root
	e.host = fakeHost(func(context.Context, string, io.Reader, []string, string, ...string) ([]byte, error) {
		t.Fatal("unexpected host command")
		return nil, nil
	})
	if err := e.prepareSiteRoot(12, 13001); err != nil {
		t.Fatal(err)
	}
	return e, home
}

func TestReleaseStagingAndRetention(t *testing.T) {
	e, home := releaseTestRoot(t)
	file, err := os.CreateTemp(t.TempDir(), "artifact-")
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	w := zip.NewWriter(file)
	for _, name := range []string{"index.html", "dist/index.html"} {
		entry, err := w.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = entry.Write([]byte(name)); err != nil {
			t.Fatal(err)
		}
	}
	if err = w.Close(); err != nil {
		t.Fatal(err)
	}
	limits := deployarchive.Limits{CompressedBytes: 1 << 20, UncompressedBytes: 1 << 20, Entries: 100, ExpansionRatio: 200}
	for _, number := range []int64{1, 2, 3, 4} {
		size, err := e.stageSiteRelease(t.Context(), 12, number, 13001, file, "zip", limits, releaseBuild{OutputDir: "dist"}, nil)
		if err != nil || size != int64(len("dist/index.html")) {
			t.Fatalf("stage %d: size %d, err %v", number, size, err)
		}
	}
	if _, err := e.stageSiteRelease(t.Context(), 12, 1, 13001, file, "zip", limits, releaseBuild{}, nil); err == nil {
		t.Fatal("replaced existing release")
	}
	if _, err := e.stageSiteRelease(t.Context(), 12, 5, 13001, file, "zip", limits, releaseBuild{OutputDir: "../dist"}, nil); err == nil {
		t.Fatal("accepted traversal")
	}
	if err := e.activateSiteRelease(t.Context(), backupTestTenant, home, 12, 4, nil); err != nil {
		t.Fatal(err)
	}
	if err := e.activateSiteRelease(t.Context(), backupTestTenant, home, 12, 1, nil); err != nil {
		t.Fatal(err)
	}
	if got := e.pruneSiteReleases(12, 1, 4, 1); !reflect.DeepEqual(got, []int64{2, 3}) {
		t.Fatalf("pruned %v", got)
	}
	for _, n := range []int64{0, 1, 4} {
		if _, err := checkedSitePublic(e.files, 12, n); err != nil {
			t.Fatal(err)
		}
	}
	active, err := activeSitePublic(e.files, 12)
	if err != nil || active != filepath.Join(siteReleaseBase(12), siteReleaseTarget(1)) {
		t.Fatalf("unexpected active webroot %q: %v", active, err)
	}
	stage := filepath.Join(home, siteReleaseBase(12), ".restore-test")
	staged := filepath.Join(stage, "data", "public")
	if err := os.MkdirAll(staged, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(staged, "index.html"), []byte("restored"), 0600); err != nil {
		t.Fatal(err)
	}
	e.host = &fakeWebRestoreHost{fakeHost: e.host.(fakeHost)}
	preserve := false
	if _, err := e.replaceWebroot(t.Context(), backupTestTenant, home, stage, "12", &preserve); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(home, active, "index.html"))
	if err != nil || string(data) != "restored" {
		t.Fatalf("restored bytes %q: %v", data, err)
	}
}

func TestReleaseSwitchIsAtomicAndRejectsForeignTarget(t *testing.T) {
	e, home := releaseTestRoot(t)
	release := filepath.Join(siteReleaseBase(12), siteReleaseTarget(1))
	if err := e.files.MkdirAll(release, 0755); err != nil {
		t.Fatal(err)
	}
	if err := switchSitePublic(e.files, 12, 0); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(siteReleaseBase(12), "current")
	var readers sync.WaitGroup
	readers.Go(func() {
		for range 1000 {
			target, err := e.files.Readlink(link)
			if err != nil || (target != "public" && target != siteReleaseTarget(1)) {
				t.Errorf("invalid transient symlink %q: %v", target, err)
				return
			}
		}
	})
	for i := range 100 {
		if err := switchSitePublic(e.files, 12, int64(i%2)); err != nil {
			t.Error(err)
			break
		}
	}
	readers.Wait()
	for _, target := range []string{"../13/public", "releases/01/public", "releases/1/../1/public", filepath.Join(home, release)} {
		if err := e.files.Remove(link); err != nil {
			t.Fatal(err)
		}
		if err := e.files.Symlink(target, link); err != nil {
			t.Fatal(err)
		}
		if _, err := activeSitePublic(e.files, 12); err == nil {
			t.Errorf("accepted pointer %q", target)
		}
	}
}

func TestReleaseHealthcheckRecoversOriginalManifest(t *testing.T) {
	e, home := releaseTestRoot(t)
	if err := e.files.MkdirAll(filepath.Join(siteReleaseBase(12), siteReleaseTarget(1)), 0755); err != nil {
		t.Fatal(err)
	}
	if err := ensureClientDir(e.files); err != nil {
		t.Fatal(err)
	}
	manifest := []byte("services:\n  site-12-web:\n    image: nginx\n    volumes:\n      - {type: bind, source: ./sites/12/public, target: /srv/site}\n")
	if err := atomicWrite(e.files, siteManifestPath(12), manifest, 0600); err != nil {
		t.Fatal(err)
	}
	starts := 0
	e.host = fakeHost(func(_ context.Context, _ string, _ io.Reader, _ []string, command string, args ...string) ([]byte, error) {
		switch {
		case command == "docker" && args[0] == "ps":
			return []byte(strconv.Quote(home)), nil
		case command == "docker" && slices.Contains(args, "up"):
			starts++
			active, err := activeSitePublic(e.files, 12)
			if err != nil {
				return nil, err
			}
			if starts == 1 {
				if !strings.Contains(active, siteReleaseTarget(1)) {
					t.Error("new release was not activated")
				}
				return nil, errors.New("unhealthy")
			}
			if active != sitePublicPath(12) {
				t.Error("original release was not restored")
			}
			return nil, nil
		case command == "docker" && slices.Contains(args, "ps"):
			return []byte(`[{"Service":"site-12-web","State":"running","Health":"healthy"}]`), nil
		default:
			return nil, fmt.Errorf("unexpected command: %s %v", command, args)
		}
	})
	err := e.activateSiteRelease(t.Context(), backupTestTenant, home, 12, 1, nil)
	if err == nil || !strings.Contains(err.Error(), "previous release was restored") || starts != 2 {
		t.Fatalf("activation error %v, starts %d", err, starts)
	}
	current, err := e.files.ReadFile(siteManifestPath(12))
	if err != nil || string(current) != string(manifest) {
		t.Fatal("original manifest not restored")
	}
}

func TestBuildContainerUsesBoundedOfflineArgv(t *testing.T) {
	e, home := releaseTestRoot(t)
	t.Setenv("HOSTKIT_BUILD_NODE_IMAGE", "node:22@sha256:"+strings.Repeat("a", 64))
	root, err := os.OpenRoot(home)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	var calls [][]string
	e.host = fakeHost(func(_ context.Context, _ string, input io.Reader, env []string, command string, args ...string) ([]byte, error) {
		if command != "docker" || input != nil || len(env) > 0 {
			t.Error("unexpected host call")
		}
		calls = append(calls, args)
		return nil, nil
	})
	if err := e.buildRelease(t.Context(), root, 13001, releaseBuild{Preset: "npm", CPU: 10, Memory: 4096, PIDs: 900}); err != nil {
		t.Fatal(err)
	}
	if len(calls) != 2 {
		t.Fatalf("expected two invocations, got %d", len(calls))
	}
	for _, argv := range calls {
		for _, flag := range []string{"--network", "none", "--read-only", "--log-driver", "--cap-drop", "--memory", "2048m", "13001:13001", "--pull", "never", "--"} {
			if !slices.Contains(argv, flag) {
				t.Errorf("missing argv element %s", flag)
			}
		}
	}
	for _, path := range []string{"../outside", "/absolute", "a\\b"} {
		if err := e.buildRelease(t.Context(), root, 13001, releaseBuild{Preset: "npm", WorkingDir: path, CPU: 1, Memory: 128, PIDs: 16}); err == nil {
			t.Errorf("accepted malicious working directory %q", path)
		}
	}
}
