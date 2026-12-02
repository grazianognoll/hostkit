package actions

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"github.com/emanuele/hostkit/agent/internal/wordpress"
)

//go:embed wordpress_metadata.php
var wordpressMetadataHook []byte

func (e *Executor) wordpressExtensionCounts(ctx context.Context, req wordpressInstallInput, home, public string, site siteDeployment, manifest siteManifest, status *wordpress.CoreStatus) error {
	return e.withWordPressMetadata(ctx, req, home, public, site, manifest, false, func(run wordpressCLI, relay *wordpress.MetadataRelay) error {
		for _, check := range []struct {
			kind string
			dest **int
		}{
			{"plugin", &status.PluginUpdates},
			{"theme", &status.ThemeUpdates},
		} {
			output := wordpressListOutput{}
			if err := run(8*time.Second, nil, &output, check.kind, "list", "--update=available", "--format=json"); err != nil {
				return err
			}
			count, err := wordpressUpdateCount(output.Bytes())
			if err != nil || relay.Failed() {
				return errors.New("WordPress extension check failed")
			}
			*check.dest = &count
		}
		return nil
	})
}

//go:embed wordpress_update.php
var wordpressUpdateHook []byte

func (e *Executor) withWordPressMetadata(ctx context.Context, req wordpressInstallInput, home, public string, site siteDeployment, manifest siteManifest, writable bool, use func(wordpressCLI, *wordpress.MetadataRelay) error) error {
	// .hostkit is the same agent-controlled directory used for Compose files.
	if err := trustedReleaseDirectory(e.files, ".hostkit"); err != nil {
		return err
	}
	parent, err := e.files.Open(".hostkit")
	if err != nil {
		return err
	}
	defer parent.Close()
	dir, err := os.MkdirTemp(filepath.Join(home, ".hostkit"), "wp-meta-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	// Keep the Unix address short regardless of the tenant's home path.
	path := fmt.Sprintf("/proc/self/fd/%d/%s/metadata.sock", parent.Fd(), filepath.Base(dir))
	socket, err := net.Listen("unix", path)
	if err != nil {
		return err
	}
	defer socket.Close()
	uid, err := req.uid()
	if err != nil {
		return err
	}
	owner, err := strconv.Atoi(uid)
	if err != nil {
		return err
	}
	relativeSocket := filepath.Join(".hostkit", filepath.Base(dir), "metadata.sock")
	if err := e.files.Chmod(relativeSocket, 0600); err != nil {
		return err
	}
	if err := e.host.chown(e.files, relativeSocket, owner, owner); err != nil {
		return err
	}
	hook := wordpressMetadataHook
	if writable {
		hook = wordpressUpdateHook
	}
	if err := os.WriteFile(filepath.Join(dir, "metadata.php"), hook, 0444); err != nil {
		return err
	}
	if err := os.Chmod(dir, 0755); err != nil {
		return err
	}
	newRelay := wordpress.NewMetadataRelay
	if writable {
		newRelay = wordpress.NewUpdateRelay
	}
	relay, closeClient, err := newRelay(os.Getenv("HOSTKIT_GIT_DENY_CIDRS"))
	if err != nil {
		return err
	}
	defer closeClient()
	writeTimeout := 8 * time.Second
	if writable {
		writeTimeout = 75 * time.Second
	}
	server := &http.Server{Handler: relay, ReadHeaderTimeout: 2 * time.Second, ReadTimeout: 4 * time.Second, WriteTimeout: writeTimeout,
		BaseContext: func(net.Listener) context.Context { return ctx }}
	defer server.Close()
	go server.Serve(socket)

	bind := readOnlySiteBind(filepath.Join(".hostkit", filepath.Base(dir)), "/run/hostkit")
	return e.runWordPressCLI(ctx, req, home, public, site, manifest, writable, &bind, func(run wordpressCLI) error {
		return use(run, relay)
	})
}

type wordpressListOutput struct{ bytes.Buffer }

func (out *wordpressListOutput) Write(data []byte) (int, error) {
	if len(data) > (256<<10)-out.Len() {
		return 0, errors.New("WordPress extension list exceeded limit")
	}
	return out.Buffer.Write(data)
}

func wordpressUpdateCount(raw []byte) (int, error) {
	var rows []struct{ Update string }
	if err := json.Unmarshal(raw, &rows); err != nil || rows == nil {
		return 0, errors.New("invalid WordPress extension list")
	}
	for _, row := range rows {
		if row.Update != "available" {
			return 0, errors.New("invalid WordPress extension update status")
		}
	}
	return len(rows), nil
}
