package actions

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"sort"
	"strconv"
	"syscall"

	"golang.org/x/sys/unix"
)

func (linuxHost) runSiteFiles(ctx context.Context, root *os.File, uid uint32, input siteFileRequest) (string, error) {
	body, err := json.Marshal(input)
	if err != nil {
		return "", err
	}
	cmd := exec.CommandContext(ctx, "/proc/self/exe", "site-files-worker")
	cmd.ExtraFiles = []*os.File{root}
	cmd.Env = []string{}
	cmd.Stdin = bytes.NewReader(body)
	cmd.SysProcAttr = &syscall.SysProcAttr{Credential: &syscall.Credential{Uid: uid, Gid: uid, Groups: []uint32{}}}
	response, err := cmd.Output()
	if err != nil || !json.Valid(response) {
		return "", fmt.Errorf("site file worker failed")
	}
	return string(response), nil
}

// SiteFilesWorker runs after exec has dropped privileges and supplementary groups.
// FD 3 is the webroot already opened and checked by the agent.
func SiteFilesWorker() int {
	var in siteFileRequest
	if os.Geteuid() < 1000 || os.Geteuid() != os.Getegid() ||
		json.NewDecoder(io.LimitReader(os.Stdin, 14<<20)).Decode(&in) != nil ||
		in.UID != int64(os.Geteuid()) || in.validate() != nil {
		return 1
	}
	root := os.NewFile(3, "webroot")
	defer root.Close()
	info, err := root.Stat()
	if err != nil || !info.IsDir() || info.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid()) {
		return 1
	}
	unix.Umask(0027)
	result, err := operateSiteFiles(int(root.Fd()), in)
	if err != nil {
		// Filesystem errors may contain host paths. Return a fixed message.
		result = map[string]string{"error": "operation refused or file unavailable"}
	}
	if json.NewEncoder(os.Stdout).Encode(result) != nil {
		return 1
	}
	return 0
}

func siteFileOpen(dir int, name string, flags int) (int, error) {
	return unix.Openat2(dir, name, &unix.OpenHow{
		Flags:   uint64(flags | unix.O_CLOEXEC),
		Resolve: unix.RESOLVE_BENEATH | unix.RESOLVE_NO_SYMLINKS | unix.RESOLVE_NO_XDEV,
	})
}

func siteFileStat(fd int) (unix.Stat_t, error) {
	var info unix.Stat_t
	err := unix.Fstat(fd, &info)
	if err == nil {
		switch info.Mode & unix.S_IFMT {
		case unix.S_IFDIR:
		case unix.S_IFREG:
			if info.Nlink != 1 {
				err = unix.EINVAL
			}
		default:
			err = unix.EINVAL
		}
	}
	return info, err
}

func operateSiteFiles(root int, in siteFileRequest) (any, error) {
	if err := in.validate(); err != nil {
		return nil, err
	}
	if in.Operation == "list" {
		return listSiteFiles(root, in.Path)
	}
	parent, err := siteFileOpen(root, path.Dir(in.Path), unix.O_PATH|unix.O_DIRECTORY)
	if err != nil {
		return nil, err
	}
	defer unix.Close(parent)
	name := path.Base(in.Path)
	switch in.Operation {
	case "mkdir":
		return struct{}{}, unix.Mkdirat(parent, name, 0750)
	case "create", "upload":
		body, _ := base64.StdEncoding.DecodeString(in.Data)
		return struct{}{}, writeSiteFile(parent, name, body, 0640, false)
	}

	source, err := siteFileOpen(parent, name, unix.O_PATH)
	if err != nil {
		return nil, err
	}
	defer unix.Close(source)
	info, err := siteFileStat(source)
	if err != nil {
		return nil, err
	}
	switch in.Operation {
	case "chmod":
		return struct{}{}, chmodSiteFile(source, in.Mode)
	case "delete":
		flags := 0
		if info.Mode&unix.S_IFMT == unix.S_IFDIR {
			flags = unix.AT_REMOVEDIR
		}
		return struct{}{}, unix.Unlinkat(parent, name, flags)
	case "move":
		target, err := siteFileOpen(root, path.Dir(in.Destination), unix.O_PATH|unix.O_DIRECTORY)
		if err != nil {
			return nil, err
		}
		defer unix.Close(target)
		return struct{}{}, unix.Renameat2(parent, name, target, path.Base(in.Destination), unix.RENAME_NOREPLACE)
	case "edit":
		if _, err := readSiteFile(source, info, true); err != nil {
			return nil, err
		}
		body, _ := base64.StdEncoding.DecodeString(in.Data)
		return struct{}{}, writeSiteFile(parent, name, body, info.Mode&0755, true)
	case "read", "download", "copy":
		body, err := readSiteFile(source, info, in.Operation == "read")
		if err != nil {
			return nil, err
		}
		if in.Operation != "copy" {
			return map[string]string{"data": base64.StdEncoding.EncodeToString(body)}, nil
		}
		target, err := siteFileOpen(root, path.Dir(in.Destination), unix.O_PATH|unix.O_DIRECTORY)
		if err != nil {
			return nil, err
		}
		defer unix.Close(target)
		return struct{}{}, writeSiteFile(target, path.Base(in.Destination), body, 0640, false)
	}
	return nil, unix.EINVAL
}

func chmodSiteFile(source int, permission string) error {
	mode, err := strconv.ParseUint(permission, 8, 32)
	if err != nil {
		return err
	}
	file, err := os.Open("/proc/self/fd/" + strconv.Itoa(source))
	if err != nil {
		return err
	}
	defer file.Close()
	info, err := siteFileStat(int(file.Fd()))
	if err != nil {
		return err
	}
	if info.Mode&unix.S_IFMT == unix.S_IFDIR && mode&0100 == 0 {
		return unix.EINVAL
	}
	return file.Chmod(os.FileMode(mode))
}

func readSiteFile(fd int, info unix.Stat_t, text bool) ([]byte, error) {
	if info.Mode&unix.S_IFMT != unix.S_IFREG || info.Size > fileBytes {
		return nil, unix.EINVAL
	}
	file, err := os.Open("/proc/self/fd/" + strconv.Itoa(fd))
	if err != nil {
		return nil, err
	}
	defer file.Close()
	body, err := io.ReadAll(io.LimitReader(file, fileBytes+1))
	if err == nil && (len(body) > fileBytes || (text && !validFileText(string(body)))) {
		err = unix.EINVAL
	}
	return body, err
}

func listSiteFiles(root int, name string) (any, error) {
	fd, err := siteFileOpen(root, name, unix.O_RDONLY|unix.O_DIRECTORY)
	if err != nil {
		return nil, err
	}
	dir := os.NewFile(uintptr(fd), "directory")
	defer dir.Close()
	const maxEntries = 1000
	names, err := dir.Readdirnames(maxEntries + 1)
	if err != nil && err != io.EOF {
		return nil, err
	}
	type entry struct {
		Name      string `json:"name"`
		Directory bool   `json:"directory"`
		Size      int64  `json:"size"`
	}
	items := make([]entry, 0, len(names))
	listed := names[:min(len(names), maxEntries)]
	sort.Strings(listed)
	for _, item := range listed {
		if !validFilePath(item, false) {
			continue
		}
		child, err := siteFileOpen(fd, item, unix.O_PATH)
		if err != nil {
			continue
		}
		info, err := siteFileStat(child)
		unix.Close(child)
		if err == nil {
			items = append(items, entry{item, info.Mode&unix.S_IFMT == unix.S_IFDIR, info.Size})
		}
	}
	return map[string]any{"entries": items, "truncated": len(names) > maxEntries}, nil
}

func writeSiteFile(dir int, name string, body []byte, mode uint32, replace bool) error {
	var nonce [16]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return err
	}
	temp := ".hostkit-file-" + hex.EncodeToString(nonce[:])
	fd, err := unix.Openat(dir, temp, unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL|unix.O_NOFOLLOW|unix.O_CLOEXEC, mode)
	if err != nil {
		return err
	}
	defer unix.Unlinkat(dir, temp, 0)
	file := os.NewFile(uintptr(fd), "pending file")
	_, writeErr := file.Write(body)
	if writeErr == nil {
		writeErr = file.Sync()
	}
	closeErr := file.Close()
	if writeErr != nil {
		return writeErr
	}
	if closeErr != nil {
		return closeErr
	}
	if replace {
		return unix.Renameat(dir, temp, dir, name)
	}
	return unix.Renameat2(dir, temp, dir, name, unix.RENAME_NOREPLACE)
}
