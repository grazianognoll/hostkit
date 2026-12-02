// git-fetch runs solely inside the agent's network-disabled fetch container.
package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/emanuele/hostkit/agent/internal/gitdeploy"
)

var commitID = regexp.MustCompile(`^([0-9a-f]{40}|[0-9a-f]{64})$`)

func main() {
	if filepath.Base(os.Args[0]) == "hostkit-git-ssh" {
		args := append([]string{"-F", "/tmp/ssh-config"}, os.Args[1:]...)
		cmd := exec.Command("/usr/bin/ssh", args...)
		cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
		if cmd.Run() != nil {
			os.Exit(1)
		}
		return
	}
	if run() != nil {
		os.Exit(1)
	}
}

func run() error {
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
	defer cancel()
	var req gitdeploy.Request
	if json.NewDecoder(io.LimitReader(os.Stdin, 131072)).Decode(&req) != nil || !req.Source.Normalize() {
		return errors.New("invalid Git request")
	}
	u, _ := gitdeploy.ParseGitURL(req.Source.URL)
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return err
	}
	defer listener.Close()
	port := listener.Addr().(*net.TCPAddr).Port
	env := gitEnvironment(u.Scheme, req.Credential)
	target := u.String()
	dial := func(ctx context.Context) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", "/run/hostkit-git.sock")
	}
	if u.Scheme == "https" {
		proxy := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != "CONNECT" || r.Host != u.Host+":443" {
				w.WriteHeader(403)
				return
			}
			remote, err := dial(r.Context())
			if err != nil {
				w.WriteHeader(502)
				return
			}
			defer remote.Close()
			conn, buf, err := http.NewResponseController(w).Hijack()
			if err != nil {
				return
			}
			defer conn.Close()
			if _, err := buf.WriteString("HTTP/1.1 200 Connection Established\r\n\r\n"); err != nil || buf.Flush() != nil {
				return
			}
			if buf.Reader.Buffered() > 0 {
				if _, err := io.CopyN(remote, buf.Reader, int64(buf.Reader.Buffered())); err != nil {
					return
				}
			}
			gitdeploy.Relay(ctx, conn, remote)
		}), ReadHeaderTimeout: 5 * time.Second, MaxHeaderBytes: 4096}
		defer proxy.Close()
		go func() { _ = proxy.Serve(listener) }()
		env = append(env, fmt.Sprintf("https_proxy=http://127.0.0.1:%d", port))
	} else {
		if req.Credential == "" {
			return errors.New("SSH deploy key required")
		}
		if err := os.WriteFile("/tmp/known-hosts", []byte(req.KnownHosts), 0600); err != nil {
			return err
		}
		if err := os.WriteFile("/tmp/deploy-key", []byte(req.Credential), 0600); err != nil {
			return err
		}
		defer os.Remove("/tmp/deploy-key")
		// OpenSSH uses the OS account home for user configuration. Supply
		// a fixed command via a dedicated wrapper entry point instead.
		if err := os.WriteFile("/tmp/ssh-config", []byte(fmt.Sprintf("Host 127.0.0.1\nHostKeyAlias %s\nIdentityFile /tmp/deploy-key\nIdentitiesOnly yes\nStrictHostKeyChecking yes\nGlobalKnownHostsFile /tmp/known-hosts\nUserKnownHostsFile /dev/null\nBatchMode yes\n", u.Host)), 0600); err != nil {
			return err
		}
		env = append(env, "GIT_SSH=/usr/local/bin/hostkit-git-ssh", "GIT_SSH_VARIANT=ssh")
		target = fmt.Sprintf("ssh://git@127.0.0.1:%d%s", port, u.Path)
		go gitdeploy.Serve(ctx, listener, dial)
	}
	git := func(args ...string) *exec.Cmd {
		cmd := exec.CommandContext(ctx, "/usr/bin/git", args...)
		cmd.Dir = "/tmp"
		cmd.Env = env
		return cmd
	}
	return fetchArchive(git, target, req.Source.Ref, req.Source.Subdir, os.Stdout)
}

func gitEnvironment(protocol, credential string) []string {
	env := []string{"PATH=/usr/bin:/bin", "HOME=/tmp", "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null",
		"GIT_TERMINAL_PROMPT=0", "GIT_ALLOW_PROTOCOL=" + protocol, "GIT_CONFIG_KEY_0=http.followRedirects", "GIT_CONFIG_VALUE_0=false"}
	if protocol != "https" || credential == "" {
		return append(env, "GIT_CONFIG_COUNT=1")
	}
	token := base64.StdEncoding.EncodeToString([]byte("oauth2:" + credential))
	// Keep credentials off the Git and Docker command lines.
	return append(env, "GIT_CONFIG_COUNT=2", "GIT_CONFIG_KEY_1=http.extraHeader", "GIT_CONFIG_VALUE_1=Authorization: Basic "+token)
}

func fetchArchive(git func(...string) *exec.Cmd, target, ref, subdir string, output io.Writer) error {
	objectFormat := "sha1"
	if len(ref) == 64 && commitID.MatchString(ref) {
		objectFormat = "sha256"
	}
	if err := git("init", "--bare", "--template=", "--object-format="+objectFormat, "--", "checkout").Run(); err != nil {
		return err
	}
	runGit := func(args ...string) *exec.Cmd { return git(append([]string{"-C", "checkout"}, args...)...) }
	if err := runGit("fetch", "--quiet", "--depth=1", "--no-tags", "--no-recurse-submodules", "--", target, ref).Run(); err != nil {
		return err
	}
	sha, err := runGit("rev-parse", "--verify", "FETCH_HEAD^{commit}").Output()
	revision := strings.TrimSpace(string(sha))
	if err != nil || !commitID.MatchString(revision) {
		return errors.New("invalid Git revision")
	}
	object := revision + "^{tree}"
	if subdir != "" && subdir != "." {
		object = revision + ":" + subdir
	}
	treeBytes, err := runGit("rev-parse", "--verify", object).Output()
	tree := strings.TrimSpace(string(treeBytes))
	if err != nil || !commitID.MatchString(tree) {
		return errors.New("invalid Git tree")
	}
	kind, err := runGit("cat-file", "-t", tree).Output()
	if err != nil || string(kind) != "tree\n" {
		return errors.New("Git subdirectory must be a tree")
	}
	// Prefix the stream with a fixed-size revision line. The parent processes
	// the archive using the same bounded validator as an uploaded artifact.
	if _, err := fmt.Fprintln(output, revision); err != nil {
		return err
	}
	archive := runGit("archive", "--format=tar.gz", tree, "--")
	archive.Env = gitEnvironment("", "") // Archive creation does not need the credential.
	archive.Stdout = output
	return archive.Run()
}
