package deployments

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
)

func UploadLimit() int64 {
	raw := os.Getenv("HOSTKIT_DEPLOY_UPLOAD_BYTES")
	if raw == "" {
		return 256 << 20
	}
	limit, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || limit <= 0 || limit > 1<<30 {
		return 0
	}
	return limit
}

var artifactName = regexp.MustCompile(`^artifact-[0-9]{1,20}$`)

func OpenSpool() (*os.Root, error) {
	path := os.Getenv("HOSTKIT_DEPLOY_SPOOL")
	if !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return nil, fmt.Errorf("absolute deployment spool path required")
	}
	root, err := os.OpenRoot(path)
	if err != nil {
		return nil, err
	}
	info, err := root.Stat(".")
	if err == nil {
		if stat, ok := info.Sys().(*syscall.Stat_t); ok && stat.Uid == uint32(os.Geteuid()) && info.Mode().Perm() == 0700 {
			return root, nil
		}
	}
	root.Close()
	return nil, fmt.Errorf("deployment spool must be private and owned by the API user")
}

func OpenArtifact(root *os.Root, name string) (*os.File, error) {
	if !artifactName.MatchString(name) {
		return nil, fmt.Errorf("invalid artifact reference")
	}
	info, err := root.Lstat(name)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Mode().Perm() != 0600 {
		return nil, fmt.Errorf("invalid staged artifact")
	}
	file, err := root.Open(name)
	if err != nil {
		return nil, err
	}
	opened, err := file.Stat()
	if err != nil || !os.SameFile(info, opened) {
		file.Close()
		return nil, fmt.Errorf("artifact changed while opening")
	}
	return file, nil
}

func ValidBuildPath(path string) bool {
	return path == "" || (len(path) <= 256 && fs.ValidPath(path) && !strings.ContainsAny(path, "\\:\r\n\x00"))
}
