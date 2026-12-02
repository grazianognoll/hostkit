package cpanel

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"io"
	"net/url"
	"os"
	"path"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/emanuele/hostkit/backend/internal/storage/repository"
	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"
)

var (
	ErrArchiveExists = errors.New("move the existing cpmove archive out of /home before starting a WHM pull")
	ErrRemoteBackup  = errors.New("WHM reported a failed backup")
	ErrRevoke        = errors.New("could not verify revocation of the temporary WHM SSH key")
	remoteSession    = regexp.MustCompile(`^[A-Za-z0-9_-]{1,128}$`)
)

func (r *Remote) findArchive(ctx context.Context, account string) (string, error) {
	if r.source.Kind != "whm" || !pkgacctUser.MatchString(account) {
		return "", ErrSource
	}
	var result struct {
		Archives []struct{ File, Path, User string } `json:"quickrestore_files"`
	}
	if err := r.call(ctx, "list_cparchive_files", nil, &result); err != nil {
		return "", err
	}
	for _, archive := range result.Archives {
		if archive.Path == "/home" && archive.File == archiveName(account) {
			if archive.User != account {
				return "", ErrRemote
			}
			return path.Join(archive.Path, archive.File), nil
		}
	}
	return "", nil
}

func archiveName(account string) string { return "cpmove-" + account + ".tar.gz" }

func (r *Remote) CheckStart(ctx context.Context, account string) error {
	archive, err := r.findArchive(ctx, account)
	if err != nil {
		return err
	}
	if archive != "" {
		return ErrArchiveExists
	}
	return nil
}

func (r *Remote) StartWHM(ctx context.Context, account string, filesLater bool) (string, error) {
	if r.source.Kind != "whm" || !pkgacctUser.MatchString(account) {
		return "", ErrSource
	}
	args := url.Values{"user": {account}, "compressionsetting": {"compress"}, "tarroot": {"/home"}, "skipapitokens": {"1"}}
	if filesLater {
		args.Set("skiphomedir", "1")
	}
	var result struct {
		Session string `json:"session_id"`
	}
	if err := r.call(ctx, "start_background_pkgacct", args, &result); err != nil {
		return "", err
	}
	if !remoteSession.MatchString(result.Session) {
		return "", ErrRemote
	}
	return result.Session, nil
}

func (r *Remote) WaitWHM(ctx context.Context, session string) error {
	if r.source.Kind != "whm" || !remoteSession.MatchString(session) {
		return ErrSource
	}
	for delay := 2 * time.Second; ; delay = min(delay*2, 30*time.Second) {
		var result struct{ State string }
		if err := r.call(ctx, "get_pkgacct_session_state", url.Values{"session_id": {session}}, &result); err != nil {
			return err
		}
		switch result.State {
		case "COMPLETED":
			return nil
		case "FAILED":
			return ErrRemoteBackup
		case "RUNNING":
		default:
			return ErrRemote
		}
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}
}

type ArchiveSSH interface {
	Stream(context.Context, repository.CPanelSource, ssh.Signer, io.Writer) error
}

type RestrictedSSH struct{ hostKey ssh.HostKeyCallback }

func KnownHostSSH(filename string) (RestrictedSSH, error) {
	hostKey, err := knownhosts.New(filename)
	if err != nil {
		return RestrictedSSH{}, ErrSSH
	}
	return RestrictedSSH{hostKey: hostKey}, nil
}

func (s RestrictedSSH) Stream(ctx context.Context, source repository.CPanelSource, signer ssh.Signer, out io.Writer) error {
	if s.hostKey == nil {
		return ErrSSH
	}
	conn, err := dialSource(ctx, source, 22)
	if err != nil {
		return ErrSSH
	}
	defer conn.Close()
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()
	if conn.SetDeadline(time.Now().Add(15*time.Second)) != nil {
		return ErrSSH
	}
	clientConn, chans, requests, err := ssh.NewClientConn(conn, sourceAddress(source.Host, 22), &ssh.ClientConfig{
		User: "root", Auth: []ssh.AuthMethod{ssh.PublicKeys(signer)}, HostKeyCallback: s.hostKey,
	})
	if err != nil {
		return ErrSSH
	}
	client := ssh.NewClient(clientConn, chans, requests)
	defer client.Close()
	if conn.SetDeadline(time.Time{}) != nil {
		return ErrSSH
	}
	session, err := client.NewSession()
	if err != nil {
		return ErrSSH
	}
	defer session.Close()
	session.Stdout = out
	session.Stderr = io.Discard
	// A missing ForceCommand fails closed. No path is sent in the SSH request.
	if session.Run("false") != nil {
		return ErrSSH
	}
	return nil
}

func (r *Remote) Download(ctx context.Context, transport ArchiveSSH, account string, consume func(io.Reader) error) (err error) {
	archive, err := r.findArchive(ctx, account)
	if err != nil {
		return err
	}
	if archive == "" {
		return ErrRemote
	}
	_, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return ErrSSH
	}
	signer, err := ssh.NewSignerFromKey(private)
	if err != nil {
		return ErrSSH
	}
	key := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(signer.PublicKey()))) + " hostkit-" + rand.Text()
	revoke := func() error {
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 45*time.Second)
		defer cancel()
		for range 2 {
			if r.changeKey(cleanup, key, "0", "") == nil {
				return nil
			}
		}
		return ErrRevoke
	}
	defer func() { err = errors.Join(err, revoke()) }()
	options := `command="cat -- ` + archive + `",no-agent-forwarding,no-port-forwarding,no-X11-forwarding,no-pty,no-user-rc,expiry-time="` + time.Now().UTC().Add(2*time.Hour+5*time.Minute).Format("20060102150405Z") + `"`
	if err := r.changeKey(ctx, key, "1", options); err != nil {
		return err
	}

	reader, writer := io.Pipe()
	defer reader.Close()
	stream, cancel := context.WithCancel(ctx)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		err := transport.Stream(stream, r.source, signer, writer)
		_ = writer.CloseWithError(err)
		done <- err
	}()
	err = consume(reader)
	cancel()
	_ = reader.Close()
	return errors.Join(err, <-done)
}

func (r *Remote) changeKey(ctx context.Context, key, authorize, options string) error {
	args := url.Values{"text": {key}, "authorize": {authorize}}
	if options != "" {
		args.Set("options", options)
	}
	var result struct{ Authorized *int }
	if err := r.call(ctx, "authorizesshkey", args, &result); err != nil {
		return err
	}
	if result.Authorized == nil || strconv.Itoa(*result.Authorized) != authorize {
		return ErrRemote
	}
	return nil
}

func ConfiguredArchiveSSH() (RestrictedSSH, error) {
	return KnownHostSSH(os.Getenv("HOSTKIT_CPANEL_KNOWN_HOSTS"))
}
