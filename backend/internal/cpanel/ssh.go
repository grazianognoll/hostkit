package cpanel

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os/exec"
	"regexp"
	"strings"
	"time"
)

var ErrSSH = errors.New("SSH cPanel backup pull failed")
var sourceAlias = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,62}$`)
var remoteStage = regexp.MustCompile(`^/var/tmp/hostkit-cpanel\.[a-zA-Z0-9]{12}$`)
var pkgacctUser = regexp.MustCompile(`^[a-z][a-z0-9]{0,31}$`)

type SSHRunner interface {
	Run(ctx context.Context, output io.Writer, args ...string) error
}

type OpenSSH struct{}

func (OpenSSH) Run(ctx context.Context, output io.Writer, args ...string) error {
	cmd := exec.CommandContext(ctx, "ssh", args...)
	cmd.Stdout = output
	cmd.Stderr = io.Discard
	cmd.WaitDelay = 5 * time.Second
	return cmd.Run()
}

// PullSSH uses a preconfigured OpenSSH alias and a one-use remote directory.
// The alias and all remote arguments have restricted alphabets because SSH
// conveys the argv tail as a remote command string.
func PullSSH(ctx context.Context, runner SSHRunner, alias, account string, consume func(io.Reader) error) error {
	if !sourceAlias.MatchString(alias) || !pkgacctUser.MatchString(account) {
		return ErrSSH
	}
	run := func(ctx context.Context, out io.Writer, args ...string) error {
		options := []string{"-T", "-oBatchMode=yes", "-oStrictHostKeyChecking=yes", "-oClearAllForwardings=yes", "-oForwardAgent=no", "-oConnectTimeout=15", "--", alias}
		return runner.Run(ctx, out, append(options, args...)...)
	}
	var output limitedOutput
	if err := run(ctx, &output, "mktemp", "-d", "--", "/var/tmp/hostkit-cpanel.XXXXXXXXXXXX"); err != nil {
		return ErrSSH
	}
	remote := strings.TrimSpace(output.String())
	if !remoteStage.MatchString(remote) {
		return ErrSSH
	}
	defer func() {
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		defer cancel()
		_ = run(cleanup, io.Discard, "rm", "-rf", "--", remote)
	}()
	if err := run(ctx, io.Discard, "/usr/local/cpanel/scripts/pkgacct", account, remote); err != nil {
		return ErrSSH
	}

	reader, writer := io.Pipe()
	done := make(chan struct{})
	streamCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	go func() {
		defer close(done)
		var streamErr error
		if run(streamCtx, writer, "cat", "--", remote+"/cpmove-"+account+".tar.gz") != nil {
			streamErr = ErrSSH
		}
		_ = writer.CloseWithError(streamErr)
	}()
	err := consume(reader)
	cancel()
	_ = reader.Close()
	<-done
	return err
}

type limitedOutput struct{ bytes.Buffer }

func (b *limitedOutput) Write(p []byte) (int, error) {
	if len(p)+b.Len() > 256 {
		return 0, ErrSSH
	}
	return b.Buffer.Write(p)
}
