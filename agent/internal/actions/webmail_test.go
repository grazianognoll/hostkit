package actions

import (
	"context"
	"io"
	"slices"
	"testing"
)

func TestWebmailContainerHealth(t *testing.T) {
	for _, status := range []string{"healthy webmail\n", "unhealthy webmail", "healthy unrelated", "starting webmail"} {
		backend := dmsBackend{host: fakeHost(func(_ context.Context, _ string, _ io.Reader, _ []string, name string, args ...string) ([]byte, error) {
			want := []string{"inspect", "--type=container", "--format",
				"{{.State.Health.Status}} {{index .Config.Labels \"org.hostkit.service\"}}", "--", "hostkit-webmail"}
			if name != "docker" || !slices.Equal(args, want) {
				t.Fatalf("unexpected command %s %q", name, args)
			}
			return []byte(status), nil
		})}
		if got := backend.webmailHealthy(t.Context()); got != (status == "healthy webmail\n") {
			t.Errorf("health for %q = %v", status, got)
		}
	}
}

func TestSiteCannotRouteOperatorWebmailHostname(t *testing.T) {
	t.Setenv("HOSTKIT_MAIL_BACKEND", "docker-mailserver")
	t.Setenv("HOSTKIT_WEBMAIL_HOST", "webmail.example.test")
	site := siteDeployment{ID: 1, Runtime: "static", Domains: []string{"webmail.example.test"}}
	if _, _, err := renderSite("t0000000000000001", site, "20000", 1, 128, 64); err == nil {
		t.Fatal("tenant site claimed the operator webmail hostname")
	}
}
