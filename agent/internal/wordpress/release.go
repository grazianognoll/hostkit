// Package wordpress prepares verified WordPress release artifacts for the agent.
package wordpress

import (
	"context"
	"crypto/sha1"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/emanuele/hostkit/agent/internal/deployarchive"
	"github.com/emanuele/hostkit/agent/internal/gitdeploy"
)

const releaseOrigin = "https://downloads.wordpress.org/release/"
const maxArchiveBytes = 128 << 20

var localePattern = regexp.MustCompile(`^[a-z]{2,3}(_[A-Z]{2})?(_[a-z]{2,12})?$`)

var versionPattern = regexp.MustCompile(`^[1-9][0-9]{0,2}\.[0-9]{1,3}(\.[0-9]{1,3})?$`)

func ValidVersion(version string) bool { return versionPattern.MatchString(version) }

func guardedClient(host, deniedCIDRs string) (*http.Client, func(), error) {
	blocked, err := gitdeploy.LocalDenials(deniedCIDRs)
	if err != nil {
		return nil, nil, err
	}
	dialer := &net.Dialer{Timeout: 10 * time.Second}
	transport := &http.Transport{
		DisableCompression:    true,
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: 15 * time.Second,
		DialContext: func(ctx context.Context, network, address string) (net.Conn, error) {
			if address != host+":443" {
				return nil, errors.New("WordPress download destination denied")
			}
			ip, err := gitdeploy.Pin(ctx, net.DefaultResolver, host, blocked)
			if err != nil {
				return nil, err
			}
			return dialer.DialContext(ctx, network, net.JoinHostPort(ip.String(), "443"))
		},
	}
	client := &http.Client{Transport: transport, CheckRedirect: func(req *http.Request, via []*http.Request) error {
		if host == "downloads.wordpress.org" {
			return checkRedirect(req, via)
		}
		if len(via) >= 5 || req.URL.Scheme != "https" || req.URL.Host != host || req.URL.User != nil {
			return errors.New("WordPress redirect denied")
		}
		return nil
	}}
	return client, transport.CloseIdleConnections, nil
}

func allowedURL(u *url.URL) bool {
	return u.Scheme == "https" && u.Host == "downloads.wordpress.org" && u.User == nil
}

func checkRedirect(req *http.Request, via []*http.Request) error {
	if len(via) >= 5 || !allowedURL(req.URL) {
		return errors.New("WordPress download redirect denied")
	}
	return nil
}

// StageRelease extracts an official release beneath parent, an agent-controlled
// directory. The caller owns the top-level staging directory on success. A
// mirror supplies only the archive. The digest still comes from WordPress.org.
func StageRelease(ctx context.Context, parent, version, mirror, deniedCIDRs string) (string, error) {
	return StageLocaleRelease(ctx, parent, version, "", mirror, deniedCIDRs)
}

func StageLocaleRelease(ctx context.Context, parent, version, locale, mirror, deniedCIDRs string) (string, error) {
	if !versionPattern.MatchString(version) || (locale != "" && !localePattern.MatchString(locale)) {
		return "", errors.New("invalid WordPress release version")
	}
	ctx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	client, closeClient, err := guardedClient("downloads.wordpress.org", deniedCIDRs)
	if err != nil {
		return "", err
	}
	defer closeClient()
	name := "wordpress-" + version + ".zip"
	resource := name
	if locale != "" && locale != "en_US" {
		resource = locale + "/" + name
	}
	checksum, err := fetch(ctx, client, resource+".sha1")
	if err != nil {
		return "", err
	}
	digest, err := io.ReadAll(io.LimitReader(checksum, 129))
	checksum.Close()
	if err != nil || len(digest) > 128 {
		return "", errors.New("invalid WordPress release checksum response")
	}

	var archive io.ReadCloser
	if mirror == "" {
		archive, err = fetch(ctx, client, resource)
	} else {
		archive, err = openMirror(mirror, resource)
	}
	if err != nil {
		return "", err
	}
	defer archive.Close()
	return verifyAndExtract(ctx, parent, archive, strings.TrimSpace(string(digest)))
}

func fetch(ctx context.Context, client *http.Client, resource string) (io.ReadCloser, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, releaseOrigin+resource, nil)
	if err != nil {
		return nil, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		resp.Body.Close()
		return nil, fmt.Errorf("WordPress download returned HTTP %d", resp.StatusCode)
	}
	return resp.Body, nil
}

func openMirror(mirror, name string) (*os.File, error) {
	root, err := os.OpenRoot(mirror)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	info, err := root.Lstat(name)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, errors.New("WordPress mirror archive must be a regular file")
	}
	file, err := root.Open(name)
	if err != nil {
		return nil, err
	}
	opened, err := file.Stat()
	if err != nil || !os.SameFile(info, opened) {
		file.Close()
		return nil, errors.New("WordPress mirror archive changed while opening")
	}
	return file, nil
}

func verifyAndExtract(ctx context.Context, parent string, input io.Reader, digest string) (string, error) {
	expected, err := hex.DecodeString(digest)
	if err != nil || len(expected) != sha1.Size {
		return "", errors.New("invalid WordPress release checksum")
	}
	archive, err := os.CreateTemp(parent, ".wordpress-*.zip")
	if err != nil {
		return "", err
	}
	defer os.Remove(archive.Name())
	defer archive.Close()
	hash := sha1.New() // The official release archive publishes a SHA-1 digest.
	n, err := io.Copy(io.MultiWriter(archive, hash), io.LimitReader(contextReader{ctx: ctx, input: input}, maxArchiveBytes+1))
	if err != nil {
		return "", err
	}
	if n > maxArchiveBytes {
		return "", deployarchive.ErrLimit
	}
	if !strings.EqualFold(hex.EncodeToString(hash.Sum(nil)), digest) {
		return "", errors.New("WordPress release checksum mismatch")
	}
	stage, _, err := deployarchive.Stage(ctx, parent, archive, "zip", deployarchive.Limits{
		CompressedBytes: maxArchiveBytes, UncompressedBytes: 512 << 20, Entries: 20000, ExpansionRatio: 100,
	})
	if err != nil {
		return "", err
	}
	for _, name := range []string{"index.php", "wp-settings.php", "wp-includes/version.php"} {
		info, err := os.Lstat(filepath.Join(stage, "wordpress", name))
		if err != nil || !info.Mode().IsRegular() {
			_ = os.RemoveAll(stage)
			return "", errors.New("invalid WordPress release layout")
		}
	}
	return stage, nil
}

type contextReader struct {
	ctx   context.Context
	input io.Reader
}

func (r contextReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.input.Read(p)
}
