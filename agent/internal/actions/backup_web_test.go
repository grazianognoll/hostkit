package actions

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

type fakeWebRestoreHost struct {
	fakeHost
	exchanges    int
	failRollback bool
}

func (h *fakeWebRestoreHost) exchange(current, staged string) error {
	h.exchanges++
	if h.exchanges == 2 && h.failRollback {
		return errors.New("exchange failed")
	}
	// Emulate the Linux exchange for these single-threaded tests.
	tmp := staged + ".exchange"
	for _, paths := range [][2]string{{current, tmp}, {staged, current}, {tmp, staged}} {
		if err := os.Rename(paths[0], paths[1]); err != nil {
			return err
		}
	}
	return nil
}

func TestReplaceWebroot(t *testing.T) {
	for _, tc := range []struct {
		name, mode, message, failure string
		restarts, exchanges          int
		keep                         bool
	}{
		{name: "running", restarts: 1, exchanges: 1, message: "verified running"},
		{name: "retain", restarts: 1, exchanges: 1, keep: true, message: "Previous files were kept"},
		{name: "restart fails", mode: "restart failure", restarts: 2, exchanges: 2, failure: "restore was rolled back"},
		{name: "rollback restart fails", mode: "recovery failure", restarts: 2, exchanges: 2, failure: "original site also failed"},
		{name: "rollback exchange fails", mode: "exchange failure", restarts: 1, exchanges: 2, failure: "rollback exchange failed"},
		{name: "FPM exits", mode: "unhealthy", restarts: 2, exchanges: 2, failure: "restore was rolled back"},
		{name: "canceled during recreation", mode: "cancel", restarts: 2, exchanges: 2, failure: "restore was rolled back"},
		{name: "stopped", mode: "stopped", exchanges: 1, message: "when next started"},
		{name: "suspended", mode: "suspended", exchanges: 1, message: "when next started"},
		{name: "undeployed", mode: "undeployed", exchanges: 1, message: "when next started"},
		{name: "foreign project", mode: "foreign project", failure: "outside the tenant directory"},
		{name: "foreign service", mode: "foreign service", failure: "unexpected services"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("HOSTKIT_RESTORE_KEEP_PREVIOUS", "0")
			if tc.keep {
				t.Setenv("HOSTKIT_RESTORE_KEEP_PREVIOUS", "1")
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			home := filepath.Join(t.TempDir(), backupTestTenant)
			live := filepath.Join(home, sitePublicPath(12))
			stage := filepath.Join(filepath.Dir(live), ".restore-test")
			staged := filepath.Join(stage, "data", "public")
			write := func(path, content string) {
				t.Helper()
				if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte(content), 0600); err != nil {
					t.Fatal(err)
				}
			}
			read := func(dir string) string {
				t.Helper()
				data, err := os.ReadFile(filepath.Join(dir, "index.html"))
				if err != nil {
					t.Fatal(err)
				}
				return string(data)
			}
			write(filepath.Join(live, "index.html"), "original")
			write(filepath.Join(staged, "index.html"), "restored")
			if tc.mode != "undeployed" {
				manifest := "services:\n  site-12-web: {image: nginx}\n  site-12-fpm: {image: php}\n"
				if tc.mode == "foreign service" {
					manifest += "  site-99-web: {image: nginx}\n"
				}
				write(filepath.Join(home, siteManifestPath(12)), manifest)
			}
			if tc.mode == "stopped" {
				write(filepath.Join(home, siteStopPath(12)), "stopped\n")
			}
			if tc.mode == "suspended" {
				write(filepath.Join(home, suspensionPath), `{"JobID":1,"Blocked":true,"Containers":{},"MySQLUsers":{}}`)
			}
			files, err := os.OpenRoot(home)
			if err != nil {
				t.Fatal(err)
			}
			defer files.Close()
			var restarts int
			host := &fakeWebRestoreHost{failRollback: tc.mode == "exchange failure", fakeHost: func(ctx context.Context, dir string, _ io.Reader, _ []string, name string, args ...string) ([]byte, error) {
				if name != "docker" || tc.exchanges == 1 && tc.restarts == 0 {
					t.Fatalf("unexpected command: %s %v", name, args)
				}
				if args[0] == "ps" {
					if !slices.Contains(args, "label=com.docker.compose.project="+backupTestTenant) {
						t.Fatalf("wrong project check: %v", args)
					}
					if tc.mode == "foreign project" {
						return fmt.Appendf(nil, "%q", filepath.Join(filepath.Dir(home), backupOtherTenant)), nil
					}
					return fmt.Appendf(nil, "%q", home), nil
				}
				prefix := siteComposeArgs(backupTestTenant, home, 12)
				if dir != home || len(args) <= len(prefix) || !slices.Equal(args[:len(prefix)], prefix) {
					t.Fatalf("unexpected site scope: %s %v", dir, args)
				}
				switch args[len(prefix)] {
				case "up":
					restarts++
					want := []string{"up", "-d", "--force-recreate", "--wait", "--wait-timeout", "100", "--", "site-12-web", "site-12-fpm"}
					if !slices.Equal(args[len(prefix):], want) {
						t.Fatalf("unexpected Compose args: %v", args)
					}
					if restarts == 1 {
						if read(live) != "restored" || read(staged) != "original" {
							t.Fatal("recreated before exchange")
						}
						if tc.mode == "restart failure" || tc.mode == "recovery failure" || tc.mode == "exchange failure" {
							return nil, errors.New("recreation failed")
						}
						if tc.mode == "cancel" {
							cancel()
							return nil, ctx.Err()
						}
					} else if ctx.Err() != nil || read(live) != "original" || read(staged) != "restored" {
						t.Fatal("recovery did not use the original tree and a live context")
					} else if tc.mode == "recovery failure" {
						return nil, errors.New("original recreation failed")
					}
					return nil, nil
				case "ps":
					fpm := "running"
					if restarts == 1 && tc.mode == "unhealthy" {
						fpm = "exited"
					}
					return fmt.Appendf(nil, `[{"Service":"site-12-web","State":"running"},{"Service":"site-12-fpm","State":%q}]`, fpm), nil
				default:
					t.Fatalf("unexpected Docker command: %v", args)
					return nil, nil
				}
			}}
			executor := Executor{files: files, host: host}
			var preserve bool
			out, err := executor.replaceWebroot(ctx, backupTestTenant, home, stage, "12", &preserve)
			if tc.failure != "" {
				wantLive, wantStaged := "original", "restored"
				if tc.mode == "exchange failure" {
					wantLive, wantStaged = wantStaged, wantLive
				}
				wantPreserve := tc.mode == "exchange failure" || tc.mode == "recovery failure"
				if err == nil || !strings.Contains(err.Error(), tc.failure) || preserve != wantPreserve || read(live) != wantLive || read(staged) != wantStaged {
					t.Fatalf("restore failure result = %q, %v, preserve=%t", out, err, preserve)
				}
			} else {
				var result struct{ Destination, Message string }
				if err != nil || json.Unmarshal([]byte(out), &result) != nil || result.Destination != sitePublicPath(12) ||
					!strings.Contains(result.Message, tc.message) || read(live) != "restored" {
					t.Fatalf("restore result = %q, %v", out, err)
				}
				if _, err := os.Stat(stage); !os.IsNotExist(err) {
					t.Fatalf("stage still exists: %v", err)
				}
				retained, err := filepath.Glob(filepath.Join(filepath.Dir(live), "restored-previous-*"))
				if err != nil || tc.keep != (len(retained) == 1) {
					t.Fatalf("unexpected retained files: %v, %v", retained, err)
				}
				if tc.keep && read(filepath.Join(retained[0], "data", "public")) != "original" {
					t.Fatal("retention did not keep the original webroot")
				}
			}
			if restarts != tc.restarts || host.exchanges != tc.exchanges {
				t.Fatalf("got %d restarts and %d exchanges, want %d and %d", restarts, host.exchanges, tc.restarts, tc.exchanges)
			}
		})
	}
}
