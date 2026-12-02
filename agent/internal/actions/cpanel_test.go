package actions

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"testing"
)

func TestCPanelCopyWebTenantBoundaryAndReplay(t *testing.T) {
	const tenant = "t0123456789abcdef"
	const other = "t1123456789abcdef"
	const archive = "import-ABCDEFGHIJKLMNOPQRSTUVWXYZ"
	t.Setenv("HOSTKIT_HOST_MODE", "systemd")
	spool, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(spool, 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOSTKIT_CPANEL_DELIVERY_ROOT", spool)
	t.Setenv("HOSTKIT_CPANEL_DELIVERY_UID", strconv.Itoa(os.Geteuid()))
	clients := t.TempDir()
	for _, name := range []string{tenant, other} {
		if err := os.Mkdir(filepath.Join(clients, name), 0755); err != nil {
			t.Fatal(err)
		}
	}
	src := filepath.Join(spool, tenant, archive)
	if err := os.MkdirAll(filepath.Join(src, "42"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "42", "index.php"), []byte("test content"), 0600); err != nil {
		t.Fatal(err)
	}
	dst := filepath.Join(clients, tenant, sitePublicPath(42))
	executor := NewExecutor(NewRegistry(), clients, nil)
	executor.host = fakeHost(func(_ context.Context, _ string, _ io.Reader, _ []string, name string, args ...string) ([]byte, error) {
		if name != "getent" || len(args) != 3 || args[1] != "passwd" {
			t.Fatalf("unexpected host operation: %s %v", name, args)
		}
		return fmt.Appendf(nil, "%s:x:20000:20000::%s:/usr/sbin/nologin\n", args[2], filepath.Join(clients, args[2])), nil
	})
	run := func(signed, input, id string, site int64) error {
		req := cpanelWebInput{AccountInput: AccountInput{Tenant: input, UID: 20000, DiskLimitMB: 1}, ID: id, Site: site}
		raw, err := json.Marshal(req)
		if err != nil {
			t.Fatal(err)
		}
		_, err = executor.ExecuteContext(t.Context(), ActionCPanelCopyWeb, signed, raw)
		return err
	}
	if err := run(other, tenant, archive, 42); err == nil {
		t.Fatal("different signed tenant accepted")
	}
	if err := run(other, other, archive, 42); err == nil {
		t.Fatal("different tenant read the delivery")
	}
	if err := run(tenant, tenant, "../../"+archive, 42); err == nil {
		t.Fatal("path traversal accepted")
	}
	if err := run(tenant, tenant, archive, 99); err == nil {
		t.Fatal("different site read the delivery")
	}
	if err := os.Symlink("/etc/passwd", filepath.Join(src, "42", "link")); err != nil {
		t.Fatal(err)
	}
	if err := run(tenant, tenant, archive, 42); err == nil {
		t.Fatal("link on delivery mount accepted")
	}
	if _, err := os.Lstat(dst); !os.IsNotExist(err) {
		t.Fatal("partially copied webroot was published")
	}
	if err := os.Remove(filepath.Join(src, "42", "link")); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := run(tenant, tenant, archive, 42); err != nil {
			t.Fatal(err)
		}
	}
	data, err := os.ReadFile(filepath.Join(dst, "index.php"))
	if err != nil || string(data) != "test content" {
		t.Fatalf("invalid website content: %v", err)
	}
	if err := os.MkdirAll(filepath.Join(src, "43"), 0700); err != nil {
		t.Fatal(err)
	}
	existing := filepath.Join(clients, tenant, sitePublicPath(43))
	if err := os.MkdirAll(existing, 0755); err != nil {
		t.Fatal(err)
	}
	if err := run(tenant, tenant, archive, 43); err == nil {
		t.Fatal("unmanaged destination was accepted")
	}
}
