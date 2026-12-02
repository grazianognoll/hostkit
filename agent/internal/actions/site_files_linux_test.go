package actions

import (
	"encoding/base64"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"golang.org/x/sys/unix"
)

func TestSiteFilesOnDisk(t *testing.T) {
	jail, outside := t.TempDir(), t.TempDir()
	const original = "private outside contents"
	if err := os.WriteFile(filepath.Join(outside, "private"), []byte(original), 0600); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"symlink", "next"} {
		if err := os.Symlink(outside, filepath.Join(jail, name)); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Link(filepath.Join(outside, "private"), filepath.Join(jail, "hardlink")); err != nil {
		t.Fatal(err)
	}
	if err := unix.Mkfifo(filepath.Join(jail, "pipe"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(jail, "moving"), 0750); err != nil {
		t.Fatal(err)
	}
	root, err := unix.Open(jail, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer unix.Close(root)

	run := func(in siteFileRequest) any {
		t.Helper()
		value, err := operateSiteFiles(root, in)
		if err != nil {
			t.Fatal(err)
		}
		return value
	}
	for _, name := range []string{"symlink/private", "hardlink", "pipe", "../private", outside} {
		if _, err := operateSiteFiles(root, siteFileRequest{Operation: "download", Path: name}); err == nil {
			t.Fatalf("opened %q", name)
		}
	}
	var exchange sync.WaitGroup
	done := make(chan struct{})
	exchange.Go(func() {
		for {
			select {
			case <-done:
				return
			default:
				_ = unix.Renameat2(root, "moving", root, "next", unix.RENAME_EXCHANGE)
			}
		}
	})
	for range 500 {
		if _, err := operateSiteFiles(root, siteFileRequest{Operation: "read", Path: "moving/private"}); err == nil {
			t.Error("read outside webroot while exchanging entries")
			break
		}
		_, _ = operateSiteFiles(root, siteFileRequest{Operation: "create", Path: "moving/new"})
	}
	close(done)
	exchange.Wait()
	if _, err := os.Lstat(filepath.Join(outside, "new")); !os.IsNotExist(err) {
		t.Fatalf("outside directory changed: %v", err)
	}

	text := base64.StdEncoding.EncodeToString([]byte("héllo\n"))
	run(siteFileRequest{Operation: "mkdir", Path: "folder"})
	run(siteFileRequest{Operation: "create", Path: "folder/doc"})
	run(siteFileRequest{Operation: "edit", Path: "folder/doc", Data: text})
	run(siteFileRequest{Operation: "copy", Path: "folder/doc", Destination: "copy"})
	run(siteFileRequest{Operation: "move", Path: "copy", Destination: "moved"})
	if output := run(siteFileRequest{Operation: "read", Path: "moved"}).(map[string]string); output["data"] != text {
		t.Fatalf("read returned %v", output)
	}
	run(siteFileRequest{Operation: "upload", Path: "binary", Data: "AA=="})
	if _, err := operateSiteFiles(root, siteFileRequest{Operation: "read", Path: "binary"}); err == nil {
		t.Fatal("binary file accepted for text editing")
	}
	run(siteFileRequest{Operation: "chmod", Path: "moved", Mode: "0644"})
	mode, err := os.Stat(filepath.Join(jail, "moved"))
	if err != nil || mode.Mode().Perm() != 0644 {
		t.Fatalf("chmod did not apply the requested safe permissions: %v", err)
	}
	run(siteFileRequest{Operation: "delete", Path: "moved", Confirm: true})
	body, err := os.ReadFile(filepath.Join(outside, "private"))
	if err != nil || string(body) != original {
		t.Fatal("outside file changed")
	}
}

func TestMain(m *testing.M) {
	if len(os.Args) == 2 && os.Args[1] == "site-files-worker" {
		os.Exit(SiteFilesWorker())
	}
	os.Exit(m.Run())
}

func TestSiteFilesWorkerDropsPrivileges(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("requires Unix credential switching")
	}
	const uid = 20000
	jail := t.TempDir()
	if err := os.Chown(jail, uid, uid); err != nil {
		t.Fatal(err)
	}
	root, err := os.Open(jail)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	input := siteFileRequest{UID: uid, Path: "test.txt", Operation: "upload", Data: "aGVsbG8="}
	out, err := (linuxHost{}).runSiteFiles(t.Context(), root, uid, input)
	if err != nil || out != "{}\n" {
		t.Fatalf("file worker returned %q: %v", out, err)
	}
	var info unix.Stat_t
	if err := unix.Stat(filepath.Join(jail, "test.txt"), &info); err != nil || info.Uid != uid || info.Gid != uid || info.Mode&0777 != 0640 {
		t.Fatalf("result file has unexpected credentials or mode: %+v, %v", info, err)
	}
}
