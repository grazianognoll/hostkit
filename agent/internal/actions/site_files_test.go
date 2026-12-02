package actions

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

type forbiddenFileRunner struct{ t *testing.T }

func (f forbiddenFileRunner) runSiteFiles(context.Context, *os.File, uint32, siteFileRequest) (string, error) {
	f.t.Error("unauthorized file worker execution")
	return "", errors.New("unexpected invocation")
}

func TestSiteFileValidation(t *testing.T) {
	for _, name := range []string{"", "/index", "a/../b", "a//b", ".hostkit/a", "a/.hostkit", "a\\b", "a\x00b", "a\nb", "a/."} {
		if validFilePath(name, true) {
			t.Errorf("accepted unsafe path %q", name)
		}
	}
	if !validFilePath(".", true) || !validFilePath("images/café.png", false) {
		t.Fatal("valid file path rejected")
	}
	for _, request := range []siteFileRequest{
		{Operation: "edit", Path: ".", Data: "dGVzdA=="},
		{Operation: "edit", Path: "index.php", Data: "AA=="},
		{Operation: "edit", Path: "index.php", Data: "not base64"},
		{Operation: "delete", Path: "index.php"},
		{Operation: "chmod", Path: "index.php", Mode: "4755"},
		{Operation: "chmod", Path: "index.php", Mode: "0777"},
		{Operation: "move", Path: "index.php", Destination: "../sibling"},
	} {
		if request.validate() == nil {
			t.Errorf("accepted invalid %s request", request.Operation)
		}
	}
}

func TestSiteFileActionScopeAndRelease(t *testing.T) {
	t.Setenv("HOSTKIT_HOST_MODE", "native")
	root := t.TempDir()
	executor := NewExecutor(NewRegistry(), root, nil)
	executor.siteFileHost = forbiddenFileRunner{t}
	const tenant, foreign = "t0000000000000001", "t0000000000000002"
	for _, directory := range []string{
		filepath.Join(root, tenant),
		filepath.Join(root, foreign, sitePublicPath(9)),
		filepath.Join(root, tenant, siteReleaseBase(10), siteReleaseTarget(1)),
	} {
		if err := os.MkdirAll(directory, 0755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(siteReleaseTarget(1), filepath.Join(root, tenant, siteReleaseBase(10), "current")); err != nil {
		t.Fatal(err)
	}
	for _, input := range []struct {
		user string
		site int64
	}{
		{foreign, 9}, {tenant, 9}, {tenant, 10},
	} {
		payload, err := json.Marshal(map[string]any{"tenant_linux_user": input.user, "unix_uid": 20000, "site_id": input.site, "operation": "list", "path": "."})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := executor.ExecuteContext(t.Context(), ActionSiteFiles, tenant, payload); err == nil {
			t.Fatalf("accepted out-of-scope site request %+v", input)
		}
	}
}
