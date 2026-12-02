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
	"testing"
)

func TestSiteActionsOnlyManageRequestedTenantAndSite(t *testing.T) {
	root := t.TempDir()
	tenantHome := filepath.Join(root, isolationTenant)
	otherHome := filepath.Join(root, "t0000000000000002")
	for _, home := range []string{tenantHome, otherHome} {
		for _, subdir := range []string{".hostkit", "sites/7/public", "sites/8/public"} {
			if err := os.MkdirAll(filepath.Join(home, subdir), 0700); err != nil {
				t.Fatal(err)
			}
		}
		for _, id := range []int64{7, 8} {
			if err := os.WriteFile(filepath.Join(home, siteManifestPath(id)), []byte("services: {}\n"), 0600); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(home, sitePublicPath(id), "index.html"), []byte("tenant content"), 0600); err != nil {
				t.Fatal(err)
			}
		}
	}
	executor := NewExecutor(NewRegistry(), root, nil)
	executor.deleteSiteFiles = false
	var operations []string
	executor.host = fakeHost(func(_ context.Context, dir string, _ io.Reader, _ []string, command string, args ...string) ([]byte, error) {
		if command == "getent" {
			return fmt.Appendf(nil, "%s:x:20000:20000::%s:%s\n", isolationTenant, tenantHome, tenantShell), nil
		}
		if command == "docker" && args[0] == "ps" {
			return json.Marshal(tenantHome)
		}
		if command != "docker" || dir != tenantHome || len(args) < 10 || !slices.Equal(args[:9], siteComposeArgs(isolationTenant, tenantHome, 7)) {
			t.Fatalf("command escaped site scope: %s %s %v", dir, command, args)
		}
		operation := args[9]
		operations = append(operations, operation)
		if operation == "ps" {
			return []byte(`{"Service":"site-7-web","State":"running","Health":"healthy","Command":"sensitive"}
{"Service":"site-8-web","State":"running"}`), nil
		}
		return nil, nil
	})
	payload := json.RawMessage(`{"tenant_linux_user":"t0000000000000001","unix_uid":20000,"site_id":7}`)
	if _, err := executor.Execute(ActionSiteDelete, "t0000000000000002", payload); err == nil {
		t.Fatal("cross-tenant deletion was accepted")
	}
	if _, err := executor.Execute(ActionSiteDeploy, isolationTenant, payload); err == nil {
		t.Fatal("deployment accepted without target manifest data")
	}
	if _, err := executor.Execute(ActionSiteStop, isolationTenant, []byte(`{"tenant_linux_user":"t0000000000000001","site_id":-1}`)); err == nil {
		t.Fatal("negative site ID was accepted")
	}
	output, err := executor.Execute(ActionSiteStatus, isolationTenant, payload)
	if err != nil || output != `[{"Service":"site-7-web","State":"running","Health":"healthy","ExitCode":0}]` {
		t.Fatalf("site status = %s, %v", output, err)
	}
	if _, err := executor.Execute(ActionSiteRestart, "t0000000000000002", payload); err == nil {
		t.Fatal("cross-tenant restart was accepted")
	}
	if _, err := executor.Execute(ActionSiteRestart, isolationTenant, payload); err != nil {
		t.Fatal(err)
	}
	if _, err := executor.Execute(ActionSiteStop, isolationTenant, payload); err != nil {
		t.Fatal(err)
	}
	if _, err := executor.Execute(ActionSiteRestart, isolationTenant, payload); err == nil {
		t.Fatal("restart accepted for explicitly stopped site")
	}
	if _, err := executor.Execute(ActionSiteDelete, isolationTenant, payload); err != nil {
		t.Fatal(err)
	}
	// A retry after the host operation returned successfully is a no-op.
	if _, err := executor.Execute(ActionSiteDelete, isolationTenant, payload); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(operations, []string{"ps", "restart", "stop", "stop", "rm"}) {
		t.Fatalf("unexpected Compose operations: %v", operations)
	}
	for _, path := range []string{
		filepath.Join(tenantHome, ".hostkit", "site-archive", "7", "public", "index.html"),
		filepath.Join(tenantHome, sitePublicPath(8), "index.html"),
		filepath.Join(otherHome, sitePublicPath(7), "index.html"),
	} {
		if raw, err := os.ReadFile(path); err != nil || string(raw) != "tenant content" {
			t.Fatalf("content missing at %s: %s %v", path, raw, err)
		}
	}
	for _, path := range []string{filepath.Join(tenantHome, sitePublicPath(7)), filepath.Join(tenantHome, siteManifestPath(7))} {
		if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("deleted path still available: %s %v", path, err)
		}
	}
}

func TestSiteFileRemovalRejectsSymlinkAndSupportsPurge(t *testing.T) {
	root := t.TempDir()
	foreign := t.TempDir()
	if err := os.WriteFile(filepath.Join(foreign, "keep"), []byte("foreign"), 0600); err != nil {
		t.Fatal(err)
	}
	files, err := os.OpenRoot(root)
	if err != nil {
		t.Fatal(err)
	}
	defer files.Close()
	if err := files.Mkdir("sites", 0700); err != nil {
		t.Fatal(err)
	}
	if err := files.Symlink(foreign, "sites/7"); err != nil {
		t.Fatal(err)
	}
	executor := &Executor{files: files, deleteSiteFiles: true}
	if err := executor.archiveSite(7); err == nil {
		t.Fatal("accepted a symlinked site root")
	}
	if err := files.MkdirAll("sites/8/public", 0700); err != nil {
		t.Fatal(err)
	}
	if err := files.Symlink(foreign, "sites/8/public/link"); err != nil {
		t.Fatal(err)
	}
	if err := executor.archiveSite(8); err != nil {
		t.Fatal(err)
	}
	if _, err := files.Lstat("sites/8"); !os.IsNotExist(err) {
		t.Fatalf("purged site root still exists: %v", err)
	}
	if _, err := os.Stat(filepath.Join(foreign, "keep")); err != nil {
		t.Fatal(err)
	}
}
