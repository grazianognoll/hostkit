package actions

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"runtime"
	"slices"
	"strings"
	"time"
)

type hostCommand interface {
	runStream(context.Context, io.Reader, io.Writer, string, ...string) error
	runDiscard(context.Context, io.Reader, []string, string, ...string) error
	checkChroot(string) error
	chown(*os.Root, string, int, int) error
	run(ctx context.Context, directory string, input io.Reader, env []string, executable string, args ...string) ([]byte, error)
}

type linuxHost struct{}

func (linuxHost) checkChroot(home string) error { return checkChroot(home) }

func (linuxHost) chown(root *os.Root, path string, uid, gid int) error {
	return root.Chown(path, uid, gid)
}

func (h linuxHost) run(ctx context.Context, directory string, input io.Reader, env []string, executable string, args ...string) ([]byte, error) {
	return h.command(ctx, directory, input, env, false, executable, args...)
}

func (h linuxHost) runDiscard(ctx context.Context, input io.Reader, env []string, executable string, args ...string) error {
	_, err := h.command(ctx, "", input, env, true, executable, args...)
	return err
}

func (linuxHost) runStream(ctx context.Context, input io.Reader, output io.Writer, executable string, args ...string) error {
	if runtime.GOOS != "linux" {
		return fmt.Errorf("%s requires a Linux host", executable)
	}
	cmd := exec.CommandContext(ctx, executable, args...)
	cmd.Stdin, cmd.Stdout = input, output
	cmd.WaitDelay = 5 * time.Second
	if err := cmd.Run(); err != nil {
		return commandError{executable, exitCode(err)}
	}
	return nil
}

func (linuxHost) command(ctx context.Context, directory string, input io.Reader, env []string, discard bool, executable string, args ...string) ([]byte, error) {
	if runtime.GOOS != "linux" {
		return nil, fmt.Errorf("%s requires a Linux host", executable)
	}
	cmd := exec.CommandContext(ctx, executable, args...)
	cmd.Dir = directory
	cmd.Stdin = input
	cmd.Env = os.Environ()
	for _, setting := range env {
		if strings.Contains(setting, "=") {
			cmd.Env = append(cmd.Env, setting)
		} else {
			// An unset variable differs from one set to an empty value for libpq.
			cmd.Env = slices.DeleteFunc(cmd.Env, func(item string) bool {
				return strings.HasPrefix(item, setting+"=")
			})
		}
	}
	if discard {
		if err := cmd.Run(); err != nil {
			return nil, commandError{executable, exitCode(err)}
		}
		return nil, nil
	}
	var stderr bytes.Buffer
	if executable == "xfs_quota" {
		cmd.Stderr = &stderr
	}
	output, err := cmd.Output()
	if err == nil && stderr.Len() != 0 {
		return nil, fmt.Errorf("xfs_quota reported a filesystem error")
	}
	if err != nil {
		// Discard stderr. Utilities can echo secrets supplied via stdin.
		return nil, commandError{executable, exitCode(err)}
	}
	return output, nil
}

type commandError struct {
	name string
	code int
}

func (e commandError) Error() string { return fmt.Sprintf("%s failed (exit %d)", e.name, e.code) }
func exitCode(err error) int {
	var process *exec.ExitError
	if errors.As(err, &process) {
		return process.ExitCode()
	}
	return -1
}
func exited(err error, code int) bool {
	var command commandError
	return errors.As(err, &command) && command.code == code
}
