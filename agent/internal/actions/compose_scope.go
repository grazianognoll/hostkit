package actions

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
)

// External tools open normal paths, so their control files and the directories
// containing them must be writable only by the agent or root.
func (e *Executor) trustedTenantPath(tenant string) (string, error) {
	root, err := filepath.Abs(e.clientsRoot)
	if err != nil {
		return "", err
	}
	path := filepath.Join(root, tenant)
	for _, directory := range []string{root, path} {
		info, err := os.Lstat(directory)
		if err != nil {
			return "", err
		}
		if !info.IsDir() || !trustedOwner(info) {
			return "", fmt.Errorf("external commands require an agent-controlled directory: %s", directory)
		}
		if directory == path {
			opened, err := e.files.Stat(".")
			if err != nil || !os.SameFile(opened, info) {
				return "", fmt.Errorf("tenant directory changed before running external command")
			}
		}
	}
	return path, nil
}

func (e *Executor) checkComposeFile() error {
	info, err := e.files.Lstat("compose.yml")
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() || !trustedOwner(info) {
		return fmt.Errorf("compose.yml must be an agent-controlled regular file")
	}
	return nil
}

func trustedOwner(info os.FileInfo) bool {
	stat, ok := info.Sys().(*syscall.Stat_t)
	return ok && (stat.Uid == 0 || stat.Uid == uint32(os.Geteuid())) && info.Mode().Perm()&0o022 == 0
}

func composeProject(tenant string) string { return tenant }

func (e *Executor) checkComposeProject(ctx context.Context, project, tenantDir string) error {
	output, err := e.host.run(ctx, "", nil, nil, "docker", "ps", "-a",
		"--filter", "label=com.docker.compose.project="+project,
		"--format", "{{json (.Label \"com.docker.compose.project.working_dir\")}}")
	if err != nil {
		return fmt.Errorf("check Docker Compose project ownership: %w", err)
	}
	for line := range bytes.SplitSeq(bytes.TrimSpace(output), []byte("\n")) {
		if len(line) == 0 {
			continue
		}
		var path string
		if json.Unmarshal(line, &path) != nil || path != tenantDir {
			return fmt.Errorf("Docker Compose project %q is already in use outside the tenant directory", project)
		}
	}
	return nil
}

func (e *Executor) listContainers(ctx context.Context, tenant, tenantDir string, options ...string) ([]byte, error) {
	args := []string{"ps", "--filter", "label=com.docker.compose.project=" + composeProject(tenant),
		"--filter", "label=com.docker.compose.project.working_dir=" + tenantDir}
	return e.host.run(ctx, "", nil, nil, "docker", append(args, options...)...)
}
