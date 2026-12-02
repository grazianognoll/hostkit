package actions

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/emanuele/hostkit/agent/internal/gitdeploy"
)

var gitFetchSlots = make(chan struct{}, 2)

var gitCommitID = regexp.MustCompile(`^([0-9a-f]{40}|[0-9a-f]{64})$`)

func (e *Executor) fetchGitRelease(ctx context.Context, uid int64, req gitdeploy.Request, budget releaseBuild) (*os.File, string, error) {
	image := os.Getenv("HOSTKIT_GIT_FETCH_IMAGE")
	hosts := strings.Fields(os.Getenv("HOSTKIT_GIT_ALLOWED_HOSTS"))
	blockedConfig := strings.TrimSpace(os.Getenv("HOSTKIT_GIT_DENY_CIDRS"))
	if HostMode() != "systemd" || !buildImage.MatchString(image) || blockedConfig == "" || !req.Source.Normalize() ||
		budget.CPU < 1 || budget.Memory < 16 || budget.PIDs < 16 || uid < 1000 || uid > 2147483647 {
		return nil, "", errors.New("Git fetch is unavailable")
	}
	select {
	case gitFetchSlots <- struct{}{}:
		defer func() { <-gitFetchSlots }()
	default:
		return nil, "", errors.New("Git fetch concurrency limit reached")
	}
	u, _ := gitdeploy.ParseGitURL(req.Source.URL)
	if !slices.Contains(hosts, u.Host) || len(req.Credential) > 8192 {
		return nil, "", errors.New("Git host or credential denied")
	}
	port := "443"
	req.KnownHosts = "" // Only the operator can set trusted SSH host keys.
	if u.Scheme == "ssh" {
		port = "22"
		path := os.Getenv("HOSTKIT_GIT_KNOWN_HOSTS")
		if !filepath.IsAbs(path) || req.Credential == "" {
			return nil, "", errors.New("Git SSH trust configuration unavailable")
		}
		file, err := os.Open(path)
		if err != nil {
			return nil, "", err
		}
		defer file.Close()
		info, err := file.Stat()
		if err != nil || !info.Mode().IsRegular() || !trustedOwner(info) || info.Mode().Perm()&0022 != 0 {
			return nil, "", errors.New("Git SSH trust configuration unavailable")
		}
		raw, err := io.ReadAll(io.LimitReader(file, 65537))
		if err != nil || len(raw) == 0 || len(raw) > 65536 {
			return nil, "", errors.New("invalid Git SSH trust configuration")
		}
		req.KnownHosts = string(raw)
	}
	ctx, cancel := context.WithTimeout(ctx, 4*time.Minute)
	defer cancel()
	pin := func(ctx context.Context) (netip.Addr, error) {
		blocked, err := gitdeploy.LocalDenials(blockedConfig)
		if err != nil {
			return netip.Addr{}, err
		}
		return gitdeploy.Pin(ctx, e.gitResolver, u.Host, blocked)
	}
	dial := func(ctx context.Context) (net.Conn, error) {
		ip, err := pin(ctx)
		if err != nil {
			return nil, err
		}
		return (&net.Dialer{}).DialContext(ctx, "tcp", net.JoinHostPort(ip.String(), port))
	}
	if _, err := pin(ctx); err != nil {
		return nil, "", err
	}
	dir, err := os.MkdirTemp("", "hk-git-")
	if err != nil {
		return nil, "", err
	}
	defer os.RemoveAll(dir)
	socket := filepath.Join(dir, "git.sock")
	if strings.ContainsAny(socket, ",\"\r\n") {
		return nil, "", errors.New("invalid Git socket path")
	}
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: socket, Net: "unix"})
	if err != nil {
		return nil, "", err
	}
	defer listener.Close()
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, "", err
	}
	defer root.Close()
	if err := root.Chmod("git.sock", 0600); err != nil {
		return nil, "", err
	}
	if err := e.host.chown(root, "git.sock", int(uid), int(uid)); err != nil {
		return nil, "", err
	}
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		gitdeploy.Serve(ctx, listener, dial)
	}()
	defer func() { cancel(); <-stopped }()
	file, err := os.CreateTemp(dir, "archive-")
	if err != nil {
		return nil, "", err
	}
	keep := false
	defer func() {
		if !keep {
			_ = file.Close()
		}
	}()
	limit := DeploymentUploadLimit()
	if limit == 0 {
		return nil, "", errors.New("invalid Git archive limit")
	}
	output := &gitArchiveOutput{archive: file, remaining: limit}
	input, err := json.Marshal(req)
	if err != nil {
		return nil, "", err
	}
	name := "hostkit-git-" + strings.ToLower(rand.Text())
	id := strconv.FormatInt(uid, 10)
	memory := strconv.Itoa(min(2048, budget.Memory)) + "m"
	args := []string{"--host", "unix:///var/run/docker.sock", "run", "--rm", "--name", name, "--pull", "never", "--network", "none", "--read-only", "--interactive",
		"--cap-drop", "ALL", "--security-opt", "no-new-privileges", "--log-driver", "none", "--user", id + ":" + id,
		"--cpus", strconv.Itoa(min(2, budget.CPU)), "--memory", memory, "--memory-swap", memory, "--pids-limit", strconv.Itoa(min(256, budget.PIDs)),
		"--tmpfs", "/tmp:rw,nosuid,nodev,noexec,size=" + strconv.Itoa(min(512, budget.Memory/2)) + "m",
		"--mount", "type=bind,src=" + socket + ",dst=/run/hostkit-git.sock,readonly",
		"--entrypoint", "/usr/local/bin/hostkit-git-fetch", "--", image}
	if err := e.host.runStream(ctx, bytes.NewReader(input), output, "docker", args...); err != nil {
		cleanup, stop := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		defer stop()
		_ = e.host.runDiscard(cleanup, nil, nil, "docker", "--host", "unix:///var/run/docker.sock", "rm", "--force", "--", name)
		return nil, "", errors.New("isolated Git fetch failed")
	}
	commit := output.commit
	if commit == "" || output.remaining == limit {
		return nil, "", errors.New("Git fetch returned no release")
	}
	if gitCommitID.MatchString(req.Source.Ref) && req.Source.Ref != commit {
		return nil, "", errors.New("fetched revision did not match requested commit")
	}
	keep = true
	return file, commit, nil
}

type gitArchiveOutput struct {
	archive   io.Writer
	remaining int64
	header    []byte
	commit    string
}

func (w *gitArchiveOutput) Write(p []byte) (int, error) {
	prefix := 0
	if w.commit == "" {
		line, rest, complete := bytes.Cut(p, []byte{'\n'})
		if len(w.header)+len(line) > 64 {
			return 0, errors.New("invalid fetched Git revision")
		}
		w.header = append(w.header, line...)
		if !complete {
			return len(p), nil
		}
		if !gitCommitID.Match(w.header) {
			return 0, errors.New("invalid fetched Git revision")
		}
		w.commit = string(w.header)
		prefix = len(line) + 1
		p = rest
	}
	if int64(len(p)) > w.remaining {
		return prefix, fmt.Errorf("Git archive exceeds limits")
	}
	n, err := w.archive.Write(p)
	w.remaining -= int64(n)
	return prefix + n, err
}
