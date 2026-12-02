package actions

import (
	"context"
	"crypto/rand"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"
)

type releaseBuild struct {
	Preset     string `json:"preset"`
	WorkingDir string `json:"working_dir"`
	OutputDir  string `json:"output_dir"`
	CPU        int    `json:"cpu"`
	Memory     int    `json:"memory"`
	PIDs       int    `json:"pids"`
}

func validBuildPath(path string) bool {
	return path == "" || (len(path) <= 256 && fs.ValidPath(path) && !strings.ContainsAny(path, "\\:\r\n\x00"))
}

var buildImage = regexp.MustCompile(`^[a-z0-9][a-z0-9./:_-]*@sha256:[a-f0-9]{64}$`)

func (e *Executor) buildRelease(ctx context.Context, root *os.Root, uid int64, settings releaseBuild) error {
	if !validBuildPath(settings.WorkingDir) || !validBuildPath(settings.OutputDir) {
		return fmt.Errorf("invalid build directories")
	}
	var image string
	var commands [][]string
	switch settings.Preset {
	case "", "none":
		return nil
	case "npm":
		image = os.Getenv("HOSTKIT_BUILD_NODE_IMAGE")
		commands = [][]string{{"npm", "ci", "--offline", "--no-audit", "--no-fund"}, {"npm", "run", "build"}}
	case "composer":
		image = os.Getenv("HOSTKIT_BUILD_COMPOSER_IMAGE")
		commands = [][]string{{"composer", "install", "--no-dev", "--no-interaction", "--no-progress"}}
	default:
		return fmt.Errorf("invalid build preset")
	}
	if !buildImage.MatchString(image) || settings.CPU < 1 || settings.Memory < 16 || settings.PIDs < 16 {
		return fmt.Errorf("build image or runtime budget unavailable")
	}
	if strings.ContainsAny(root.Name(), ",\"\r\n") {
		return fmt.Errorf("unsupported build workspace path")
	}
	work := "/checkout"
	if settings.WorkingDir != "" && settings.WorkingDir != "." {
		if _, err := releaseOutput(root, settings.WorkingDir); err != nil {
			return fmt.Errorf("build working directory unavailable")
		}
		work += "/" + settings.WorkingDir
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	for _, command := range commands {
		name := "hostkit-build-" + strings.ToLower(rand.Text())
		id := strconv.FormatInt(uid, 10)
		args := []string{"run", "--rm", "--name", name, "--pull", "never", "--network", "none", "--read-only",
			"--cap-drop", "ALL", "--security-opt", "no-new-privileges", "--log-driver", "none", "--user", id + ":" + id,
			"--cpus", strconv.Itoa(min(2, settings.CPU)), "--memory", strconv.Itoa(min(2048, settings.Memory)) + "m",
			"--memory-swap", strconv.Itoa(min(2048, settings.Memory)) + "m", "--pids-limit", strconv.Itoa(min(256, settings.PIDs)),
			"--tmpfs", "/tmp:rw,nosuid,nodev,size=256m", "--env", "HOME=/tmp", "--env", "COMPOSER_DISABLE_NETWORK=1",
			"--mount", "type=bind,src=" + root.Name() + ",dst=/checkout", "--workdir", work, "--entrypoint", command[0], "--", image}
		args = append(args, command[1:]...)
		if err := e.host.runDiscard(ctx, nil, nil, "docker", args...); err != nil {
			cleanup, stop := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
			_ = e.host.runDiscard(cleanup, nil, nil, "docker", "rm", "--force", "--", name)
			stop()
			return fmt.Errorf("isolated build failed")
		}
	}
	return nil
}

func releaseOutput(root *os.Root, path string) (string, error) {
	if path == "" || path == "." {
		return root.Name(), nil
	}
	if !validBuildPath(path) {
		return "", fmt.Errorf("invalid release output directory")
	}
	var current string
	for part := range strings.SplitSeq(path, "/") {
		current = filepath.Join(current, part)
		info, err := root.Lstat(current)
		if err != nil || !info.IsDir() {
			return "", fmt.Errorf("release output must be a real directory")
		}
	}
	return filepath.Join(root.Name(), current), nil
}

func checkBuildOutput(ctx context.Context, path string, maxBytes int64, maxFiles int) (int64, error) {
	var size int64
	count := 0
	err := filepath.WalkDir(path, func(_ string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		stat, ok := info.Sys().(*syscall.Stat_t)
		if !ok || info.Mode()&(fs.ModeSetuid|fs.ModeSetgid|fs.ModeSticky) != 0 ||
			(!info.IsDir() && (!info.Mode().IsRegular() || stat.Nlink != 1)) {
			return fmt.Errorf("unsafe build output")
		}
		count++
		if count > maxFiles || (!info.IsDir() && info.Size() > maxBytes-size) {
			return fmt.Errorf("build output exceeds limits")
		}
		if !info.IsDir() {
			size += info.Size()
		}
		return nil
	})
	return size, err
}
