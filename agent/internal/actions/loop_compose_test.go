package actions

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func repoRoot(t *testing.T) string {
	t.Helper()
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("missing caller path")
	}
	return filepath.Clean(filepath.Join(filepath.Dir(file), "..", "..", ".."))
}

func TestLoopOverlayGrantsOnlineResizeCapabilities(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join(repoRoot(t), "deploy", "compose.standalone-loop.yml"))
	if err != nil {
		t.Fatal(err)
	}
	text := string(raw)
	if !strings.Contains(text, "SYS_ADMIN") || !strings.Contains(text, "SYS_RESOURCE") {
		t.Fatalf("loop overlay is missing required agent capabilities:\n%s", text)
	}
}

func TestPanelRoutersAttachSecurityHeaders(t *testing.T) {
	root := repoRoot(t)
	dynamic, err := os.ReadFile(filepath.Join(root, "deploy", "traefik", "dynamic.yml"))
	if err != nil {
		t.Fatal(err)
	}
	headers := string(dynamic)
	for _, needle := range []string{"frameDeny: true", "contentTypeNosniff: true", "referrerPolicy: strict-origin-when-cross-origin", "stsSeconds:", "Permissions-Policy"} {
		if !strings.Contains(headers, needle) {
			t.Fatalf("hostkit-headers missing %q:\n%s", needle, headers)
		}
	}
	for _, rel := range []string{
		filepath.Join("deploy", "compose.standalone-edge.yml"),
		filepath.Join("deploy", "compose.installer-http.yml"),
		"docker-compose.prod.yml",
	} {
		raw, err := os.ReadFile(filepath.Join(root, rel))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(raw), "hostkit-headers@file") {
			t.Fatalf("%s does not attach hostkit-headers to the panel routers", rel)
		}
	}
}
