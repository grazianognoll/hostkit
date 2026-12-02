package actions

import (
	"bytes"
	"context"
	"io"
	"net/netip"
	"strings"
	"testing"

	"github.com/emanuele/hostkit/agent/internal/gitdeploy"
)

func TestGitArchiveOutputValidatesRevisionAndBoundsArchive(t *testing.T) {
	revision := strings.Repeat("a", 40)
	var archive bytes.Buffer
	out := gitArchiveOutput{archive: &archive, remaining: 4}
	for _, chunk := range []string{revision[:10], revision[10:] + "\nab", "cd"} {
		if n, err := out.Write([]byte(chunk)); err != nil || n != len(chunk) {
			t.Fatalf("write: %d %v", n, err)
		}
	}
	if out.commit != revision || archive.String() != "abcd" {
		t.Fatal("unexpected Git archive output")
	}
	if _, err := out.Write([]byte("e")); err == nil || archive.String() != "abcd" {
		t.Fatal("archive exceeded cap")
	}
	for _, header := range []string{"not-a-revision\n", strings.Repeat("a", 65)} {
		bad := gitArchiveOutput{archive: &archive, remaining: 8}
		if _, err := bad.Write([]byte(header)); err == nil {
			t.Fatal("invalid revision accepted")
		}
	}
}

type gitTestResolver struct{}

func (gitTestResolver) LookupNetIP(context.Context, string, string) ([]netip.Addr, error) {
	return []netip.Addr{netip.MustParseAddr("8.8.8.8")}, nil
}

func TestGitFetchIsolatedHostCommand(t *testing.T) {
	t.Setenv("HOSTKIT_GIT_FETCH_IMAGE", "registry.example.com/hostkit/git@sha256:"+strings.Repeat("f", 64))
	t.Setenv("HOSTKIT_GIT_ALLOWED_HOSTS", "git.example.com")
	t.Setenv("HOSTKIT_GIT_DENY_CIDRS", "192.0.2.0/24")
	const secret = "git-sensitive-canary"
	commit := strings.Repeat("c", 40)
	calls := 0
	e := Executor{gitResolver: gitTestResolver{}, host: fakeHost(func(_ context.Context, _ string, input io.Reader, _ []string, command string, args ...string) ([]byte, error) {
		calls++
		raw, err := io.ReadAll(input)
		if err != nil || !bytes.Contains(raw, []byte(secret)) || command != "docker" {
			t.Fatal("expected fetch input on Docker stdin")
		}
		run := strings.Join(args, " ")
		for _, flag := range []string{"--network none", "--read-only", "--pull never", "--user 1001:1001", "--log-driver none", "--cap-drop ALL", "dst=/run/hostkit-git.sock,readonly"} {
			if !strings.Contains(run, flag) {
				t.Errorf("missing isolation option %q", flag)
			}
		}
		if strings.Contains(run, secret) || strings.Contains(run, "git.example.com") || strings.Contains(run, "dst=/var/run/docker.sock") {
			t.Fatal("unexpected Docker argument")
		}
		return []byte(commit + "\narchive"), nil
	})}
	req := gitdeploy.Request{Source: gitdeploy.GitSource{Type: "git", URL: "https://git.example.com/org/site.git", Ref: "main"}, Credential: secret}
	build := releaseBuild{CPU: 1, Memory: 128, PIDs: 32}
	t.Setenv("HOSTKIT_HOST_MODE", "container")
	if _, _, err := e.fetchGitRelease(t.Context(), 1001, req, build); err == nil || calls != 0 {
		t.Fatal("container host mode must deny Git")
	}
	t.Setenv("HOSTKIT_HOST_MODE", "systemd")
	file, got, err := e.fetchGitRelease(t.Context(), 1001, req, build)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	reader := io.NewSectionReader(file, 0, 100)
	content, err := io.ReadAll(reader)
	if err != nil || string(content) != "archive" || got != commit || calls != 1 {
		t.Fatal("unexpected isolated fetch response")
	}
}
