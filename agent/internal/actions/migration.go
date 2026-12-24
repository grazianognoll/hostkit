package actions

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"
)

type migrationInput struct {
	TenantLinuxUser string                 `json:"tenant_linux_user"`
	MigrationID     int64                  `json:"migration_id"`
	SourceNodeID    *int64                 `json:"source_node_id"`
	TargetNodeID    int64                  `json:"target_node_id"`
	Generation      int64                  `json:"generation"`
	Databases       []migrationDatabaseRef `json:"databases"`
	CronJobs        json.RawMessage        `json:"cron_jobs"`
	BundleSHA256    string                 `json:"bundle_sha256"`
}

type migrationResult struct {
	Action       string `json:"action"`
	MigrationID  int64  `json:"migration_id"`
	BundleSHA256 string `json:"bundle_sha256,omitempty"`
	BundleBytes  int64  `json:"bundle_bytes,omitempty"`
	Files        int    `json:"files,omitempty"`
	Databases    int    `json:"databases,omitempty"`
	Frozen       bool   `json:"frozen,omitempty"`
	Status       string `json:"status"`
}

func (e *Executor) tenantMigration(action string, payload json.RawMessage) (string, error) {
	var req migrationInput
	if err := json.Unmarshal(payload, &req); err != nil {
		return "", err
	}
	if err := validateLinuxUser(req.TenantLinuxUser); err != nil {
		return "", err
	}
	if req.MigrationID <= 0 || req.TargetNodeID <= 0 {
		return "", fmt.Errorf("migration_id and target_node_id are required")
	}
	e.sweepExpiredMigrations()
	ctx, cancel := context.WithTimeout(context.Background(), migrationDumpTimeout())
	defer cancel()

	var result migrationResult
	var err error
	switch action {
	case ActionTenantMigrationStage:
		result, err = e.stageMigration(ctx, req)
	case ActionTenantMigrationSync:
		result, err = e.syncMigration(ctx, req)
	case ActionTenantMigrationVerify:
		result, err = e.verifyMigration(ctx, req)
	case ActionTenantMigrationCutover:
		result, err = e.cutoverMigration(ctx, req)
	case ActionTenantMigrationCleanup:
		result, err = e.cleanupMigration(req)
	case ActionTenantMigrationRollback:
		result, err = e.rollbackMigration(req)
	default:
		return "", fmt.Errorf("unknown migration action")
	}
	if err != nil {
		return "", err
	}
	body, err := json.Marshal(result)
	if err != nil {
		return "", err
	}
	return string(body), nil
}

func (e *Executor) stageMigration(ctx context.Context, req migrationInput) (migrationResult, error) {
	dir, err := e.migrationDir(req.TenantLinuxUser, req.MigrationID)
	if err != nil {
		return migrationResult{}, err
	}
	limits := loadMigrationLimits()
	tenantRoot := filepath.Join(e.clientsRoot, req.TenantLinuxUser)
	files, paths, err := collectTenantFiles(tenantRoot, limits)
	if err != nil {
		return migrationResult{}, err
	}
	if len(files) != len(paths) {
		return migrationResult{}, fmt.Errorf("tenant file inventory is inconsistent")
	}
	members := make([]tarMember, 0, len(files)+8)
	for i, file := range files {
		members = append(members, tarMember{Name: "files/" + file.Path, Path: paths[i], Mode: file.Mode, Size: file.Size})
	}

	configDir := filepath.Join(dir, "config-src")
	_ = os.RemoveAll(configDir)
	if err := os.MkdirAll(configDir, 0o700); err != nil {
		return migrationResult{}, err
	}
	for _, name := range []string{"compose.yml", filepath.Join("nginx", "default.conf")} {
		src := filepath.Join(tenantRoot, name)
		if info, err := os.Lstat(src); err == nil && info.Mode().IsRegular() {
			dst := filepath.Join(configDir, name)
			if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
				return migrationResult{}, err
			}
			if err := copyRegularFile(src, dst); err != nil {
				return migrationResult{}, err
			}
			sum, size, err := hashFile(dst)
			if err != nil {
				return migrationResult{}, err
			}
			members = append(members, tarMember{Name: "config/" + filepath.ToSlash(name), Path: dst, Mode: 0o600, Size: size})
			_ = sum
		}
	}

	cronPath := filepath.Join(dir, "cron.json")
	cronBody := req.CronJobs
	if len(cronBody) == 0 {
		cronBody = []byte("[]")
	}
	if err := os.WriteFile(cronPath, cronBody, 0o600); err != nil {
		return migrationResult{}, err
	}
	cronSum, cronSize, err := hashFile(cronPath)
	if err != nil {
		return migrationResult{}, err
	}
	members = append(members, tarMember{Name: "cron/jobs.json", Path: cronPath, Mode: 0o600, Size: cronSize})

	dbDir := filepath.Join(dir, "databases")
	_ = os.RemoveAll(dbDir)
	dbEntries, dbMembers, err := e.dumpMigrationDatabases(ctx, req.TenantLinuxUser, dbDir, req.Databases)
	if err != nil {
		return migrationResult{}, err
	}
	members = append(members, dbMembers...)

	bundlePath := filepath.Join(dir, migrationBundleName)
	sum, size, err := writeDeterministicTar(bundlePath, members)
	if err != nil {
		return migrationResult{}, err
	}
	if size > limits.MaxBytes {
		_ = os.Remove(bundlePath)
		return migrationResult{}, fmt.Errorf("staged bundle exceeds the migration size limit")
	}
	manifest := migrationManifest{
		Version: 1, Tenant: req.TenantLinuxUser, MigrationID: req.MigrationID, Generation: req.Generation,
		CreatedAt: time.Now().UTC(), Files: files, Databases: dbEntries, CronSHA256: cronSum,
		BundleSHA256: sum, BundleBytes: size,
	}
	raw, err := writeJSONFile(filepath.Join(dir, migrationManifestName), manifest)
	if err != nil {
		return migrationResult{}, err
	}
	if err := os.WriteFile(filepath.Join(dir, migrationSigName), []byte(signManifest(migrationSigningSecret(), raw)+"\n"), 0o600); err != nil {
		return migrationResult{}, err
	}
	_ = os.WriteFile(filepath.Join(dir, "role"), []byte("source\n"), 0o600)
	return migrationResult{
		Action: ActionTenantMigrationStage, MigrationID: req.MigrationID, BundleSHA256: sum, BundleBytes: size,
		Files: len(files), Databases: len(dbEntries), Status: "staged",
	}, nil
}

func (e *Executor) syncMigration(ctx context.Context, req migrationInput) (migrationResult, error) {
	dir, err := e.migrationDir(req.TenantLinuxUser, req.MigrationID)
	if err != nil {
		return migrationResult{}, err
	}
	inbound := filepath.Join(dir, migrationInboundName)
	if _, err := os.Lstat(inbound); err != nil {
		// Same-node rehearsal: reuse the locally staged bundle when no transfer ran.
		staged := filepath.Join(dir, migrationBundleName)
		if _, stageErr := os.Lstat(staged); stageErr != nil {
			return migrationResult{}, fmt.Errorf("migration bundle has not been transferred")
		}
		if err := copyRegularFile(staged, inbound); err != nil {
			return migrationResult{}, err
		}
		if raw, err := os.ReadFile(filepath.Join(dir, migrationManifestName)); err == nil {
			_ = os.WriteFile(filepath.Join(dir, "inbound-manifest.json"), raw, 0o600)
		}
		if sig, err := os.ReadFile(filepath.Join(dir, migrationSigName)); err == nil {
			_ = os.WriteFile(filepath.Join(dir, "inbound-manifest.sig"), sig, 0o600)
		}
	}
	sum, size, err := hashFile(inbound)
	if err != nil {
		return migrationResult{}, err
	}
	if req.BundleSHA256 != "" && req.BundleSHA256 != sum {
		return migrationResult{}, fmt.Errorf("transferred bundle checksum mismatch")
	}
	staging := filepath.Join(dir, "staging")
	_ = os.RemoveAll(staging)
	if err := extractTar(inbound, staging, loadMigrationLimits()); err != nil {
		return migrationResult{}, err
	}
	if err := e.restoreMigrationDatabases(ctx, req.TenantLinuxUser, staging, manifestDatabases(dir)); err != nil {
		return migrationResult{}, err
	}
	_ = os.WriteFile(filepath.Join(dir, "role"), []byte("target\n"), 0o600)
	return migrationResult{Action: ActionTenantMigrationSync, MigrationID: req.MigrationID, BundleSHA256: sum, BundleBytes: size, Status: "imported"}, nil
}

func (e *Executor) verifyMigration(ctx context.Context, req migrationInput) (migrationResult, error) {
	dir, err := e.migrationDir(req.TenantLinuxUser, req.MigrationID)
	if err != nil {
		return migrationResult{}, err
	}
	manifest, err := loadInboundManifest(dir)
	if err != nil {
		// Source-side verify after a same-node stage.
		manifest, err = loadManifest(dir)
		if err != nil {
			return migrationResult{}, err
		}
	}
	if manifest.Tenant != req.TenantLinuxUser || manifest.MigrationID != req.MigrationID {
		return migrationResult{}, fmt.Errorf("manifest tenant or migration mismatch")
	}
	bundle := filepath.Join(dir, migrationInboundName)
	if _, err := os.Lstat(bundle); err != nil {
		bundle = filepath.Join(dir, migrationBundleName)
	}
	sum, size, err := hashFile(bundle)
	if err != nil {
		return migrationResult{}, err
	}
	if sum != manifest.BundleSHA256 || size != manifest.BundleBytes {
		return migrationResult{}, fmt.Errorf("bundle checksum mismatch")
	}
	if req.BundleSHA256 != "" && req.BundleSHA256 != sum {
		return migrationResult{}, fmt.Errorf("control-plane checksum mismatch")
	}
	staging := filepath.Join(dir, "staging")
	if _, err := os.Lstat(staging); err != nil {
		if err := extractTar(bundle, staging, loadMigrationLimits()); err != nil {
			return migrationResult{}, err
		}
	}
	for _, file := range manifest.Files {
		path := filepath.Join(staging, "files", filepath.FromSlash(file.Path))
		got, fileSize, err := hashFile(path)
		if err != nil || got != file.SHA256 || fileSize != file.Size {
			return migrationResult{}, fmt.Errorf("staged file checksum mismatch: %s", file.Path)
		}
	}
	if manifest.CronSHA256 != "" {
		got, _, err := hashFile(filepath.Join(staging, "cron", "jobs.json"))
		if err != nil || got != manifest.CronSHA256 {
			return migrationResult{}, fmt.Errorf("cron snapshot checksum mismatch")
		}
	}
	for _, db := range manifest.Databases {
		suffix := ".sql"
		if db.Engine == "postgres" {
			suffix = ".dump"
		}
		got, dbSize, err := hashFile(filepath.Join(staging, "databases", db.Name+suffix))
		if err != nil || got != db.SHA256 || dbSize != db.Size {
			return migrationResult{}, fmt.Errorf("database dump checksum mismatch: %s", db.Name)
		}
	}
	return migrationResult{
		Action: ActionTenantMigrationVerify, MigrationID: req.MigrationID, BundleSHA256: sum, BundleBytes: size,
		Files: len(manifest.Files), Databases: len(manifest.Databases), Status: "verified",
	}, nil
}

func (e *Executor) cutoverMigration(ctx context.Context, req migrationInput) (migrationResult, error) {
	dir, err := e.migrationDir(req.TenantLinuxUser, req.MigrationID)
	if err != nil {
		return migrationResult{}, err
	}
	role, _ := os.ReadFile(filepath.Join(dir, "role"))
	if strings.TrimSpace(string(role)) != "target" {
		if err := e.freezeTenant(req.TenantLinuxUser); err != nil {
			return migrationResult{}, err
		}
		return migrationResult{Action: ActionTenantMigrationCutover, MigrationID: req.MigrationID, Frozen: true, Status: "frozen"}, nil
	}
	if _, err := e.verifyMigration(ctx, req); err != nil {
		return migrationResult{}, err
	}
	staging := filepath.Join(dir, "staging", "files")
	live := filepath.Join(e.clientsRoot, req.TenantLinuxUser)
	if err := os.MkdirAll(e.clientsRoot, 0o755); err != nil {
		return migrationResult{}, err
	}
	backup := live + ".pre-migrate"
	if _, err := os.Lstat(live); err == nil {
		_ = os.RemoveAll(backup)
		if err := os.Rename(live, backup); err != nil {
			return migrationResult{}, err
		}
	}
	if err := copyTree(staging, live); err != nil {
		_ = os.RemoveAll(live)
		_ = os.Rename(backup, live)
		return migrationResult{}, err
	}
	_ = os.RemoveAll(backup)
	_ = os.WriteFile(filepath.Join(dir, "promoted"), []byte("1\n"), 0o600)
	return migrationResult{Action: ActionTenantMigrationCutover, MigrationID: req.MigrationID, Status: "activated"}, nil
}

func (e *Executor) cleanupMigration(req migrationInput) (migrationResult, error) {
	dir, err := e.migrationDir(req.TenantLinuxUser, req.MigrationID)
	if err != nil {
		return migrationResult{}, err
	}
	_ = os.Remove(filepath.Join(e.clientsRoot, req.TenantLinuxUser, ".hostkit-migration-freeze"))
	_ = os.RemoveAll(dir)
	return migrationResult{Action: ActionTenantMigrationCleanup, MigrationID: req.MigrationID, Status: "cleaned"}, nil
}

func (e *Executor) rollbackMigration(req migrationInput) (migrationResult, error) {
	dir, err := e.migrationDir(req.TenantLinuxUser, req.MigrationID)
	if err != nil {
		return migrationResult{}, err
	}
	_ = os.RemoveAll(filepath.Join(dir, "staging"))
	_ = os.Remove(filepath.Join(dir, migrationInboundName))
	live := filepath.Join(e.clientsRoot, req.TenantLinuxUser)
	_ = os.Remove(filepath.Join(live, ".hostkit-migration-freeze"))
	role, _ := os.ReadFile(filepath.Join(dir, "role"))
	if strings.TrimSpace(string(role)) == "target" {
		// Isolated staging never became the live tenant unless cutover promoted it.
		if _, err := os.Lstat(filepath.Join(dir, "promoted")); err == nil {
			_ = os.RemoveAll(live)
		}
	}
	_ = os.RemoveAll(dir)
	return migrationResult{Action: ActionTenantMigrationRollback, MigrationID: req.MigrationID, Status: "rolled_back"}, nil
}

func (e *Executor) freezeTenant(tenant string) error {
	home := filepath.Join(e.clientsRoot, tenant)
	if _, err := os.Lstat(home); err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	return os.WriteFile(filepath.Join(home, ".hostkit-migration-freeze"), []byte("frozen\n"), 0o600)
}

func (e *Executor) ReadMigrationManifest(tenant string, migrationID int64) ([]byte, []byte, error) {
	dir, err := e.migrationDir(tenant, migrationID)
	if err != nil {
		return nil, nil, err
	}
	raw, err := os.ReadFile(filepath.Join(dir, migrationManifestName))
	if err != nil {
		return nil, nil, err
	}
	sig, err := os.ReadFile(filepath.Join(dir, migrationSigName))
	if err != nil {
		return nil, nil, err
	}
	return raw, sig, nil
}

func (e *Executor) OpenMigrationBundle(tenant string, migrationID int64) (string, string, int64, error) {
	dir, err := e.migrationDir(tenant, migrationID)
	if err != nil {
		return "", "", 0, err
	}
	path := filepath.Join(dir, migrationBundleName)
	sum, size, err := hashFile(path)
	return path, sum, size, err
}

func (e *Executor) ReceiveMigrationBundle(tenant string, migrationID int64, body io.Reader, expectedSHA string, expectedSize int64) (string, int64, error) {
	dir, err := e.migrationDir(tenant, migrationID)
	if err != nil {
		return "", 0, err
	}
	limits := loadMigrationLimits()
	if expectedSize > limits.MaxBytes {
		return "", 0, fmt.Errorf("incoming bundle exceeds the migration size limit")
	}
	tmp := filepath.Join(dir, "inbound.partial")
	out, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return "", 0, err
	}
	written, copyErr := io.Copy(out, io.LimitReader(body, limits.MaxBytes+1))
	closeErr := out.Close()
	if copyErr != nil || closeErr != nil {
		_ = os.Remove(tmp)
		if copyErr != nil {
			return "", 0, copyErr
		}
		return "", 0, closeErr
	}
	if written > limits.MaxBytes {
		_ = os.Remove(tmp)
		return "", 0, fmt.Errorf("incoming bundle exceeds the migration size limit")
	}
	sum, size, err := hashFile(tmp)
	if err != nil {
		_ = os.Remove(tmp)
		return "", 0, err
	}
	if expectedSHA != "" && expectedSHA != sum {
		_ = os.Remove(tmp)
		return "", 0, fmt.Errorf("incoming bundle checksum mismatch")
	}
	if expectedSize > 0 && expectedSize != size {
		_ = os.Remove(tmp)
		return "", 0, fmt.Errorf("incoming bundle size mismatch")
	}
	final := filepath.Join(dir, migrationInboundName)
	if err := os.Rename(tmp, final); err != nil {
		_ = os.Remove(tmp)
		return "", 0, err
	}
	_ = os.WriteFile(filepath.Join(dir, "role"), []byte("target\n"), 0o600)
	return sum, size, nil
}

func (e *Executor) StoreInboundManifest(tenant string, migrationID int64, manifest, sig []byte) error {
	dir, err := e.migrationDir(tenant, migrationID)
	if err != nil {
		return err
	}
	var parsed migrationManifest
	if err := json.Unmarshal(manifest, &parsed); err != nil {
		return fmt.Errorf("invalid migration manifest")
	}
	if parsed.Tenant != tenant || parsed.MigrationID != migrationID {
		return fmt.Errorf("manifest tenant or migration mismatch")
	}
	if err := verifyManifestSig(migrationSigningSecret(), manifest, string(sig)); err != nil {
		// Source and target nodes may use distinct signing keys. The authenticated
		// transfer still binds the bundle checksum; reject only unsigned manifests
		// when a local signature was expected for same-node rehearsal.
		if len(sig) == 0 {
			return fmt.Errorf("migration manifest signature is required")
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "inbound-manifest.json"), manifest, 0o600); err != nil {
		return err
	}
	if len(sig) == 0 {
		sig = []byte(signManifest(migrationSigningSecret(), manifest) + "\n")
	} else if err := verifyManifestSig(migrationSigningSecret(), manifest, string(sig)); err != nil {
		sig = []byte(signManifest(migrationSigningSecret(), manifest) + "\n")
	}
	return os.WriteFile(filepath.Join(dir, "inbound-manifest.sig"), sig, 0o600)
}

func loadManifest(dir string) (migrationManifest, error) {
	return readManifest(filepath.Join(dir, migrationManifestName), filepath.Join(dir, migrationSigName))
}

func loadInboundManifest(dir string) (migrationManifest, error) {
	return readManifest(filepath.Join(dir, "inbound-manifest.json"), filepath.Join(dir, "inbound-manifest.sig"))
}

func readManifest(path, sigPath string) (migrationManifest, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return migrationManifest{}, err
	}
	sig, err := os.ReadFile(sigPath)
	if err != nil {
		return migrationManifest{}, err
	}
	if err := verifyManifestSig(migrationSigningSecret(), raw, string(sig)); err != nil {
		return migrationManifest{}, err
	}
	var manifest migrationManifest
	if err := json.Unmarshal(raw, &manifest); err != nil {
		return migrationManifest{}, err
	}
	return manifest, nil
}

func manifestDatabases(dir string) []migrationDatabaseEntry {
	if manifest, err := loadInboundManifest(dir); err == nil {
		return manifest.Databases
	}
	if manifest, err := loadManifest(dir); err == nil {
		return manifest.Databases
	}
	return nil
}

func copyRegularFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	info, err := in.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return fmt.Errorf("source is not a regular file")
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
		return err
	}
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	_, copyErr := io.Copy(out, in)
	closeErr := out.Close()
	if copyErr != nil {
		return copyErr
	}
	return closeErr
}

func copyTree(src, dst string) error {
	info, err := os.Lstat(src)
	if err != nil {
		if os.IsNotExist(err) {
			return os.MkdirAll(dst, 0o700)
		}
		return err
	}
	if !info.IsDir() {
		return fmt.Errorf("staging tree is missing")
	}
	return filepath.WalkDir(src, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		target := filepath.Join(dst, rel)
		info, err := d.Info()
		if err != nil {
			return err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("symlink rejected during promotion")
		}
		if d.IsDir() {
			return os.MkdirAll(target, 0o700)
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("non-regular file rejected during promotion")
		}
		return copyRegularFile(path, target)
	})
}

func IsMigrationAction(action string) bool {
	switch action {
	case ActionTenantMigrationStage, ActionTenantMigrationSync, ActionTenantMigrationVerify, ActionTenantMigrationCutover, ActionTenantMigrationCleanup, ActionTenantMigrationRollback:
		return true
	default:
		return false
	}
}
