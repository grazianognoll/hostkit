package actions

import (
	"archive/tar"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

const (
	migrationManifestName = "manifest.json"
	migrationBundleName   = "bundle.tar"
	migrationSigName      = "manifest.sig"
	migrationInboundName  = "inbound.tar"
	defaultMigrationMax   = int64(8 << 30)
	defaultMigrationFiles = 200000
)

type migrationFileEntry struct {
	Path   string `json:"path"`
	SHA256 string `json:"sha256"`
	Size   int64  `json:"size"`
	Mode   uint32 `json:"mode"`
}

type migrationDatabaseEntry struct {
	Engine string `json:"engine"`
	Name   string `json:"name"`
	SHA256 string `json:"sha256"`
	Size   int64  `json:"size"`
}

type migrationManifest struct {
	Version      int                      `json:"version"`
	Tenant       string                   `json:"tenant"`
	MigrationID  int64                    `json:"migration_id"`
	Generation   int64                    `json:"generation"`
	CreatedAt    time.Time                `json:"created_at"`
	Files        []migrationFileEntry     `json:"files"`
	Databases    []migrationDatabaseEntry `json:"databases"`
	CronSHA256   string                   `json:"cron_sha256,omitempty"`
	BundleSHA256 string                   `json:"bundle_sha256"`
	BundleBytes  int64                    `json:"bundle_bytes"`
}

type migrationLimits struct {
	MaxBytes int64
	MaxFiles int
}

func loadMigrationLimits() migrationLimits {
	limits := migrationLimits{MaxBytes: defaultMigrationMax, MaxFiles: defaultMigrationFiles}
	if raw := os.Getenv("HOSTKIT_MIGRATION_MAX_BYTES"); raw != "" {
		if n, err := strconv.ParseInt(raw, 10, 64); err == nil && n > 0 {
			limits.MaxBytes = n
		}
	}
	if raw := os.Getenv("HOSTKIT_MIGRATION_MAX_FILES"); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n > 0 {
			limits.MaxFiles = n
		}
	}
	return limits
}

func stagingTTL() time.Duration {
	if raw := os.Getenv("HOSTKIT_MIGRATION_STAGING_TTL"); raw != "" {
		if parsed, err := time.ParseDuration(raw); err == nil && parsed > 0 {
			return parsed
		}
	}
	return 24 * time.Hour
}

func (e *Executor) migrationRoot() (string, error) {
	root, err := filepath.Abs(e.clientsRoot)
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(root, 0o755); err != nil {
		return "", err
	}
	info, err := os.Lstat(root)
	if err != nil {
		return "", err
	}
	if !info.IsDir() || !trustedOwner(info) {
		return "", fmt.Errorf("clients root must be an agent-controlled directory")
	}
	dir := filepath.Join(root, ".hostkit-migrations")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	return dir, nil
}

func (e *Executor) migrationDir(tenant string, migrationID int64) (string, error) {
	if err := validateLinuxUser(tenant); err != nil {
		return "", err
	}
	if migrationID <= 0 {
		return "", fmt.Errorf("migration_id is required")
	}
	root, err := e.migrationRoot()
	if err != nil {
		return "", err
	}
	dir := filepath.Join(root, tenant, strconv.FormatInt(migrationID, 10))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	return dir, nil
}

func (e *Executor) sweepExpiredMigrations() {
	root, err := e.migrationRoot()
	if err != nil {
		return
	}
	cutoff := time.Now().Add(-stagingTTL())
	_ = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil || path == root {
			return nil
		}
		info, statErr := d.Info()
		if statErr != nil {
			return nil
		}
		if info.ModTime().Before(cutoff) && d.IsDir() && strings.Count(strings.TrimPrefix(path, root), string(os.PathSeparator)) >= 2 {
			_ = os.RemoveAll(path)
			return fs.SkipDir
		}
		return nil
	})
}

func safeArchivePath(name string) (string, error) {
	cleaned := path.Clean("/" + strings.ReplaceAll(name, "\\", "/"))
	cleaned = strings.TrimPrefix(cleaned, "/")
	if cleaned == "" || cleaned == "." || strings.HasPrefix(cleaned, "../") || strings.Contains(cleaned, "/../") {
		return "", fmt.Errorf("archive path escapes the tenant boundary")
	}
	if path.IsAbs(name) || strings.Contains(name, "..") {
		return "", fmt.Errorf("archive path escapes the tenant boundary")
	}
	return cleaned, nil
}

func hashFile(path string) (string, int64, error) {
	file, err := os.Open(path)
	if err != nil {
		return "", 0, err
	}
	defer file.Close()
	sum := sha256.New()
	n, err := io.Copy(sum, file)
	if err != nil {
		return "", 0, err
	}
	return hex.EncodeToString(sum.Sum(nil)), n, nil
}

func signManifest(secret string, raw []byte) string {
	key := hmac.New(sha256.New, []byte(secret))
	key.Write([]byte("hostkit-migration-manifest-v1"))
	mac := hmac.New(sha256.New, key.Sum(nil))
	mac.Write(raw)
	return hex.EncodeToString(mac.Sum(nil))
}

func verifyManifestSig(secret string, raw []byte, sig string) error {
	want, err := hex.DecodeString(signManifest(secret, raw))
	if err != nil {
		return err
	}
	got, err := hex.DecodeString(strings.TrimSpace(sig))
	if err != nil || !hmac.Equal(want, got) {
		return fmt.Errorf("migration manifest signature is invalid")
	}
	return nil
}

func collectTenantFiles(tenantRoot string, limits migrationLimits) ([]migrationFileEntry, []string, error) {
	info, err := os.Lstat(tenantRoot)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil, nil
		}
		return nil, nil, err
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return nil, nil, fmt.Errorf("tenant path must be a real directory")
	}
	type collected struct {
		entry migrationFileEntry
		path  string
	}
	var items []collected
	var total int64
	err = filepath.WalkDir(tenantRoot, func(full string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		rel, err := filepath.Rel(tenantRoot, full)
		if err != nil {
			return err
		}
		if rel == "." {
			return nil
		}
		if _, err := safeArchivePath(filepath.ToSlash(rel)); err != nil {
			return err
		}
		info, err := os.Lstat(full)
		if err != nil {
			return err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("symlink rejected in tenant tree: %s", rel)
		}
		if d.IsDir() {
			return nil
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("non-regular file rejected in tenant tree: %s", rel)
		}
		base := filepath.Base(rel)
		if base == ".hostkit-migration.json" || base == ".hostkit-migration-freeze" {
			return nil
		}
		if len(items) >= limits.MaxFiles {
			return fmt.Errorf("tenant tree exceeds the migration file limit")
		}
		sum, size, err := hashFile(full)
		if err != nil {
			return err
		}
		total += size
		if total > limits.MaxBytes {
			return fmt.Errorf("tenant tree exceeds the migration size limit")
		}
		items = append(items, collected{
			entry: migrationFileEntry{Path: filepath.ToSlash(rel), SHA256: sum, Size: size, Mode: uint32(info.Mode().Perm())},
			path:  full,
		})
		return nil
	})
	if err != nil {
		return nil, nil, err
	}
	sort.Slice(items, func(i, j int) bool { return items[i].entry.Path < items[j].entry.Path })
	files := make([]migrationFileEntry, len(items))
	paths := make([]string, len(items))
	for i, item := range items {
		files[i] = item.entry
		paths[i] = item.path
	}
	return files, paths, nil
}

func writeDeterministicTar(dest string, members []tarMember) (string, int64, error) {
	file, err := os.OpenFile(dest, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return "", 0, err
	}
	defer file.Close()
	tw := tar.NewWriter(file)
	sort.Slice(members, func(i, j int) bool { return members[i].Name < members[j].Name })
	for _, member := range members {
		name, err := safeArchivePath(member.Name)
		if err != nil {
			_ = tw.Close()
			return "", 0, err
		}
		header := &tar.Header{
			Name: name, Mode: int64(member.Mode), Size: member.Size, ModTime: time.Unix(0, 0).UTC(),
			Typeflag: tar.TypeReg, Format: tar.FormatPAX,
		}
		if err := tw.WriteHeader(header); err != nil {
			_ = tw.Close()
			return "", 0, err
		}
		src, err := os.Open(member.Path)
		if err != nil {
			_ = tw.Close()
			return "", 0, err
		}
		written, copyErr := io.Copy(tw, src)
		_ = src.Close()
		if copyErr != nil {
			_ = tw.Close()
			return "", 0, copyErr
		}
		if written != member.Size {
			_ = tw.Close()
			return "", 0, fmt.Errorf("archive member changed while packing")
		}
	}
	if err := tw.Close(); err != nil {
		return "", 0, err
	}
	if err := file.Sync(); err != nil {
		return "", 0, err
	}
	return hashFile(dest)
}

type tarMember struct {
	Name string
	Path string
	Mode uint32
	Size int64
}

func extractTar(archive, dest string, limits migrationLimits) error {
	if err := os.MkdirAll(dest, 0o700); err != nil {
		return err
	}
	file, err := os.Open(archive)
	if err != nil {
		return err
	}
	defer file.Close()
	tr := tar.NewReader(file)
	var total int64
	var count int
	for {
		header, err := tr.Next()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		if header.Typeflag != tar.TypeReg {
			return fmt.Errorf("archive contains a non-regular member")
		}
		name, err := safeArchivePath(header.Name)
		if err != nil {
			return err
		}
		count++
		if count > limits.MaxFiles+64 {
			return fmt.Errorf("archive exceeds the migration file limit")
		}
		total += header.Size
		if header.Size < 0 || total > limits.MaxBytes {
			return fmt.Errorf("archive exceeds the migration size limit")
		}
		target := filepath.Join(dest, filepath.FromSlash(name))
		if !strings.HasPrefix(target, dest+string(os.PathSeparator)) && target != dest {
			return fmt.Errorf("archive path escapes the staging directory")
		}
		if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
			return err
		}
		out, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, fs.FileMode(header.Mode)&0o700)
		if err != nil {
			return err
		}
		written, copyErr := io.Copy(out, io.LimitReader(tr, header.Size+1))
		closeErr := out.Close()
		if copyErr != nil {
			return copyErr
		}
		if closeErr != nil {
			return closeErr
		}
		if written != header.Size {
			return fmt.Errorf("archive member size mismatch")
		}
	}
}

func writeJSONFile(path string, value any) ([]byte, error) {
	raw, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return nil, err
	}
	raw = append(raw, '\n')
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		return nil, err
	}
	return raw, nil
}
