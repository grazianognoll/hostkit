package main

import (
	"bytes"
	"encoding/pem"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/emanuele/hostkit/agent/internal/deployarchive"
)

func TestFetchArchiveFromLocalBareRepository(t *testing.T) {
	binary, err := exec.LookPath("git")
	if err != nil {
		t.Skip("Git is unavailable")
	}
	workspace := t.TempDir()
	source := filepath.Join(workspace, "remote")
	environment := append(gitEnvironment("file", ""), "GIT_AUTHOR_NAME=Test", "GIT_AUTHOR_EMAIL=test@example.invalid", "GIT_COMMITTER_NAME=Test", "GIT_COMMITTER_EMAIL=test@example.invalid")
	command := func(args ...string) *exec.Cmd {
		cmd := exec.CommandContext(t.Context(), binary, args...)
		cmd.Dir, cmd.Env = workspace, environment
		return cmd
	}
	run := func(input string, args ...string) string {
		t.Helper()
		cmd := command(args...)
		cmd.Stdin = strings.NewReader(input)
		output, err := cmd.Output()
		if err != nil {
			t.Fatalf("Git fixture %v: %v", args, err)
		}
		return strings.TrimSpace(string(output))
	}
	run("", "init", "--bare", "--template=", "--", source)
	blob := run("release contents", "-C", source, "hash-object", "-w", "--stdin")
	leaf := run("100644 blob "+blob+"\tindex.html\n", "-C", source, "mktree")
	root := run("040000 tree "+leaf+"\tsite\n", "-C", source, "mktree")
	commit := run("fixture\n", "-C", source, "commit-tree", root)
	run("", "-C", source, "update-ref", "refs/heads/release", commit)
	var release bytes.Buffer
	if err := fetchArchive(command, "file://"+filepath.ToSlash(source), "refs/heads/release", "site", &release); err != nil {
		t.Fatal(err)
	}
	header, artifact, ok := bytes.Cut(release.Bytes(), []byte{'\n'})
	if !ok || string(header) != commit {
		t.Fatal("missing fetched revision")
	}
	file, err := os.CreateTemp(workspace, "archive-")
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	if _, err := file.Write(artifact); err != nil {
		t.Fatal(err)
	}
	location, _, err := deployarchive.Stage(t.Context(), workspace, file, "tar.gz", deployarchive.Limits{
		CompressedBytes: 1 << 20, UncompressedBytes: 1 << 20, Entries: 10, ExpansionRatio: 200,
	})
	if err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(filepath.Join(location, "index.html"))
	if err != nil || string(got) != "release contents" {
		t.Fatal("unexpected staged contents")
	}
}

func TestGitRefusesHTTPSRedirect(t *testing.T) {
	binary, err := exec.LookPath("git")
	if err != nil {
		t.Skip("Git is unavailable")
	}
	var redirected atomic.Int32
	target := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		redirected.Add(1)
		w.WriteHeader(http.StatusBadRequest)
	}))
	defer target.Close()
	var original atomic.Int32
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		original.Add(1)
		want := "canary-private-credential"
		if user, token, ok := r.BasicAuth(); !ok || user != "oauth2" || token != want {
			t.Error("expected Git credential on configured origin")
		}
		http.Redirect(w, r, target.URL+r.URL.Path, http.StatusFound)
	}))
	defer server.Close()
	workspace := t.TempDir()
	ca := filepath.Join(workspace, "ca.pem")
	if err := os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw}), 0600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), binary, "ls-remote", "--", server.URL+"/repo")
	cmd.Dir = workspace
	cmd.Env = append(gitEnvironment("https", "canary-private-credential"), "GIT_SSL_CAINFO="+ca)
	cmd.Stdout, cmd.Stderr = io.Discard, io.Discard
	if err := cmd.Run(); err == nil || original.Load() != 1 || redirected.Load() != 0 {
		t.Fatalf("redirect was not blocked: initial=%d redirected=%d error=%v", original.Load(), redirected.Load(), err)
	}
}
