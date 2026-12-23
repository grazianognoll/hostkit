package actions

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

const resticVersion = "0.20.0"

const (
	ActionBackupRun     = "backup_run"
	ActionBackupList    = "backup_list"
	ActionBackupUsage   = "backup_usage"
	ActionBackupRestore = "backup_restore"
)

var backupHex = regexp.MustCompile(`^[a-f0-9]{64}$`)
var backupBucket = regexp.MustCompile(`^[a-z0-9][a-z0-9.-]{1,61}[a-z0-9]$`)
var backupSegment = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]*$`)

type backupAsset struct {
	Kind       string `json:"kind"`
	Name       string `json:"name"`
	ID         int64  `json:"resource_id,omitempty"`
	AllowEmpty bool   `json:"allow_empty,omitempty"`
}

func (a backupAsset) tag() string { return a.Kind + ":" + a.Name }

func (a backupAsset) validate(tenant string) bool {
	switch a.Kind {
	case "web":
		id, err := strconv.ParseInt(a.Name, 10, 64)
		return err == nil && id > 0 && strconv.FormatInt(id, 10) == a.Name
	case "mysql", "postgres":
		return mysqlDatabasePattern.MatchString(a.Name) && strings.HasPrefix(a.Name, tenant+"_") && len(a.Name) > len(tenant)+1 && (a.Kind != "postgres" || len(a.Name) <= 63)
	case "mail":
		return validateHostname(a.Name) == nil
	default:
		return false
	}
}

type backupInput struct {
	RepositoryPassword string           `json:"repository_password"`
	UID                int              `json:"unix_uid"`
	Assets             []backupAsset    `json:"assets"`
	Manifest           json.RawMessage  `json:"manifest"`
	KeepDaily          int              `json:"keep_daily"`
	KeepWeekly         int              `json:"keep_weekly"`
	KeepMonthly        int              `json:"keep_monthly"`
	Check              bool             `json:"check"`
	Target             string           `json:"target"`
	Snapshot           string           `json:"snapshot"`
	Asset              backupAsset      `json:"asset"`
	Mode               string           `json:"mode"`
	Destination        backupAsset      `json:"destination"`
	MailboxIDs         map[string]int64 `json:"mailbox_ids"`
	Mailboxes          []string         `json:"mailboxes"`
}

type backupSnapshot struct {
	ID       string    `json:"id"`
	Time     time.Time `json:"time"`
	Hostname string    `json:"hostname,omitempty"`
	Tags     []string  `json:"tags"`
}

type resticRepository struct {
	target   string
	env      []string
	setupErr error
}

func trustedBackupDir(path string) error {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return fmt.Errorf("backup directory must be an absolute clean path")
	}
	for dir := path; ; dir = filepath.Dir(dir) {
		info, err := os.Lstat(dir)
		if err != nil {
			return err
		}
		if !info.IsDir() || !trustedOwner(info) {
			return fmt.Errorf("backup directory has an untrusted ancestor")
		}
		if filepath.Dir(dir) == dir {
			return nil
		}
	}
}

func backupRepositories(tenant, passwordFile string, createLocal bool) []resticRepository {
	var repos []resticRepository
	base := []string{"RESTIC_PASSWORD_FILE=" + passwordFile, "RESTIC_PASSWORD=", "RESTIC_PASSWORD_COMMAND=", "RESTIC_REPOSITORY_FILE="}
	applyRuntimeEnv()
	if root := os.Getenv("BACKUP_ROOT"); root != "" {
		location, err := localBackupRepository(root, tenant, createLocal)
		repos = append(repos, resticRepository{target: "local", env: append(slices.Clone(base), "RESTIC_REPOSITORY="+location), setupErr: err})
	}
	if endpoint := os.Getenv("BACKUP_S3_ENDPOINT"); endpoint != "" {
		env, err := s3BackupRepository(endpoint, tenant)
		repos = append(repos, resticRepository{target: "s3", env: append(slices.Clone(base), env...), setupErr: err})
	}
	return repos
}

func localBackupRepository(root, tenant string, create bool) (string, error) {
	if err := trustedBackupDir(root); err != nil {
		return "", fmt.Errorf("invalid backup root: %w", err)
	}
	path := filepath.Join(root, tenant)
	if create {
		if err := os.Mkdir(path, 0700); err != nil && !os.IsExist(err) {
			return "", err
		}
	}
	if err := trustedBackupDir(path); err != nil {
		return "", err
	}
	info, err := os.Lstat(path)
	if err != nil || info.Mode().Perm() != 0700 {
		return "", fmt.Errorf("tenant repository must have mode 0700")
	}
	return path, nil
}

func s3BackupRepository(endpoint, tenant string) ([]string, error) {
	u, err := url.Parse(endpoint)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || (u.Path != "" && u.Path != "/") {
		return nil, fmt.Errorf("backup S3 endpoint must be an HTTPS origin")
	}
	bucket, prefix := os.Getenv("BACKUP_S3_BUCKET"), os.Getenv("BACKUP_S3_PREFIX")
	key, secret, region := os.Getenv("BACKUP_S3_ACCESS_KEY"), os.Getenv("BACKUP_S3_SECRET_KEY"), os.Getenv("BACKUP_S3_REGION")
	if !backupBucket.MatchString(bucket) || strings.Contains(bucket, "..") || key == "" || secret == "" || !backupSegment.MatchString(region) {
		return nil, fmt.Errorf("incomplete backup S3 configuration")
	}
	if prefix != "" {
		for _, part := range strings.Split(prefix, "/") {
			if !backupSegment.MatchString(part) {
				return nil, fmt.Errorf("invalid backup S3 prefix")
			}
		}
		prefix += "/"
	}
	return []string{"RESTIC_REPOSITORY=s3:" + strings.TrimRight(u.String(), "/") + "/" + bucket + "/" + prefix + tenant,
		"AWS_ACCESS_KEY_ID=" + key, "AWS_SECRET_ACCESS_KEY=" + secret, "AWS_DEFAULT_REGION=" + region, "AWS_REGION=" + region, "AWS_SESSION_TOKEN="}, nil
}

func (e *Executor) checkRestic(ctx context.Context) error {
	out, err := e.host.run(ctx, "", nil, nil, "restic", "version")
	if err != nil || !strings.HasPrefix(string(out), "restic "+resticVersion+" ") {
		return fmt.Errorf("restic %s is required", resticVersion)
	}
	return nil
}

func (e *Executor) CheckBackupTools(ctx context.Context) error {
	if os.Getenv("BACKUP_ROOT") == "" && os.Getenv("BACKUP_S3_ENDPOINT") == "" {
		return nil
	}
	return e.checkRestic(ctx)
}

func (e *Executor) executeBackup(ctx context.Context, action, tenant string, raw json.RawMessage) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Hour)
	defer cancel()
	var in backupInput
	if json.Unmarshal(raw, &in) != nil || !backupHex.MatchString(in.RepositoryPassword) {
		return "", fmt.Errorf("invalid backup credentials")
	}
	for _, asset := range in.Assets {
		if !asset.validate(tenant) {
			return "", fmt.Errorf("asset does not match tenant")
		}
	}
	if action == ActionBackupRestore {
		if err := validateBackupRestore(tenant, in); err != nil {
			return "", err
		}
	}

	if action == ActionBackupRun && (in.KeepDaily < 1 || in.KeepDaily > 365 || in.KeepWeekly < 0 || in.KeepWeekly > 365 || in.KeepMonthly < 0 || in.KeepMonthly > 365 || !json.Valid(in.Manifest)) {
		return "", fmt.Errorf("invalid backup policy or manifest")
	}
	if err := e.checkRestic(ctx); err != nil {
		return "", err
	}
	tmp, err := os.MkdirTemp("", "hostkit-restic-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(tmp)
	passwordFile := filepath.Join(tmp, "restic-password")
	if err := os.WriteFile(passwordFile, []byte(in.RepositoryPassword+"\n"), 0600); err != nil {
		return "", err
	}
	repos := backupRepositories(tenant, passwordFile, action != ActionBackupPurge && action != ActionBackupDeletionInventory)
	if len(repos) == 0 {
		return "", fmt.Errorf("backup targets are disabled")
	}
	if action == ActionBackupRun {
		return e.runBackup(ctx, tenant, tmp, in, repos)
	}
	if action == ActionBackupPurge || action == ActionBackupDeletionInventory {
		listed := make(map[string][]string, len(repos))
		for _, repo := range repos {
			listed[repo.target] = []string{}
			if repo.target == "local" && os.IsNotExist(repo.setupErr) {
				// A credential can predate the first successful backup.
				continue
			}
			if repo.setupErr != nil {
				return "", repo.setupErr
			}
			// Repositories are isolated by the validated, signed tenant identity.
			// Refuse mixed repositories and use explicit snapshot IDs.
			out, err := e.restic(ctx, repo, "", nil, "snapshots")
			if exited(err, 10) {
				continue
			}
			if err != nil {
				return "", err
			}
			var snapshots []backupSnapshot
			if err := json.Unmarshal(out, &snapshots); err != nil {
				return "", err
			}
			for _, snapshot := range snapshots {
				if snapshot.Hostname != tenant || !backupHex.MatchString(snapshot.ID) {
					return "", fmt.Errorf("repository contains a snapshot outside the tenant scope")
				}
				listed[repo.target] = append(listed[repo.target], snapshot.ID)
			}
			if action == ActionBackupDeletionInventory {
				continue
			}
			for _, snapshot := range snapshots {
				if _, err := e.restic(ctx, repo, "", nil, "forget", "--", snapshot.ID); err != nil {
					return "", err
				}
			}
			if _, err := e.restic(ctx, repo, "", nil, "prune"); err != nil {
				return "", err
			}
		}
		if action == ActionBackupDeletionInventory {
			raw, err := json.Marshal(listed)
			return string(raw), err
		}
		return "tenant snapshots purged", nil
	}
	if action == ActionBackupUsage {
		var total int64
		for _, repo := range repos {
			if repo.setupErr != nil {
				return "", repo.setupErr
			}
			size, err := e.backupRepositorySize(ctx, repo)
			if exited(err, 10) {
				continue
			} // Repository has not been initialized.
			if err != nil {
				return "", err
			}
			if size > math.MaxInt64-total {
				return "", fmt.Errorf("backup storage size exceeds representable range")
			}
			total += size
		}
		return fmt.Sprintf(`{"backup_bytes":%d}`, total), nil
	}

	for _, repo := range repos {
		if repo.target != in.Target {
			continue
		}
		if repo.setupErr != nil {
			return "", repo.setupErr
		}
		snapshots, err := e.backupSnapshots(ctx, repo, tenant)
		if err != nil {
			return "", err
		}
		if action == ActionBackupList {
			data, err := json.Marshal(snapshots)
			return string(data), err
		}
		for _, snapshot := range snapshots {
			if snapshot.ID == in.Snapshot && slices.Equal(snapshot.Tags, []string{in.Asset.tag()}) {
				return e.restoreBackup(ctx, repo, tenant, tmp, in)
			}
		}
		return "", fmt.Errorf("snapshot does not match the tenant asset")
	}
	return "", fmt.Errorf("backup target is unavailable")
}

func validateBackupRestore(tenant string, in backupInput) error {
	if !in.Asset.validate(tenant) || !backupHex.MatchString(in.Snapshot) || in.UID <= 0 || in.UID >= 1<<31 {
		return fmt.Errorf("invalid restore selection")
	}
	switch in.Mode {
	case "export":
		if len(in.Mailboxes) == 0 || in.Asset.Kind == "mail" && len(in.Mailboxes) == 1 {
			if len(in.Mailboxes) == 0 || validateMailboxAddress(in.Mailboxes[0]+"@"+in.Asset.Name) == nil {
				return nil
			}
		}
	case "replace":
		if in.Asset.Kind == "web" {
			return nil
		}
	case "import":
		switch in.Asset.Kind {
		case "mysql", "postgres":
			if in.Destination.Kind == in.Asset.Kind && in.Destination.Name != in.Asset.Name && in.Destination.validate(tenant) {
				return nil
			}
		case "mail":
			if len(in.Mailboxes) == 0 || len(in.Mailboxes) != len(in.MailboxIDs) || in.Asset.ID <= 0 {
				break
			}
			seen := make(map[int64]bool, len(in.Mailboxes))
			for _, local := range in.Mailboxes {
				id := in.MailboxIDs[local]
				if id <= 0 || seen[id] || validateMailboxAddress(local+"@"+in.Asset.Name) != nil {
					return fmt.Errorf("invalid restore mailbox")
				}
				seen[id] = true
			}
			return nil
		}
	}
	return fmt.Errorf("invalid restore mode or destination")
}

func (e *Executor) restic(ctx context.Context, repo resticRepository, dir string, input io.Reader, args ...string) ([]byte, error) {
	return e.host.run(ctx, dir, input, repo.env, "restic", append([]string{"--no-cache", "--json"}, args...)...)
}

func (e *Executor) backupSnapshots(ctx context.Context, repo resticRepository, tenant string) ([]backupSnapshot, error) {
	out, err := e.restic(ctx, repo, "", nil, "snapshots", "--host", tenant)
	if exited(err, 10) {
		return []backupSnapshot{}, nil
	}
	if err != nil {
		return nil, err
	}
	var raw []backupSnapshot
	if err := json.Unmarshal(out, &raw); err != nil {
		return nil, fmt.Errorf("invalid restic snapshot listing")
	}
	items := make([]backupSnapshot, 0, len(raw))
	for _, item := range raw {
		if item.Hostname == tenant && backupHex.MatchString(item.ID) && len(item.Tags) == 1 {
			item.Hostname = ""
			items = append(items, item)
		}
	}
	return items, nil
}

func (e *Executor) runBackup(ctx context.Context, tenant, tmp string, in backupInput, repos []resticRepository) (string, error) {
	type targetResult struct {
		Target          string `json:"target"`
		Snapshot        string `json:"snapshot"`
		SizeBytes       int64  `json:"size_bytes"`
		RepositoryBytes int64  `json:"repository_bytes"`
	}
	results := make([]targetResult, 0, len(repos))
	var failure error
	for _, repo := range repos {
		result := targetResult{Target: repo.target}
		id, size, stored, err := e.backupTarget(ctx, tenant, tmp, in, repo)
		if err != nil {
			failure = errors.Join(failure, fmt.Errorf("%s backup: %w", repo.target, err))
		}
		if id != "" {
			result.Snapshot, result.SizeBytes, result.RepositoryBytes = id, size, stored
			results = append(results, result)
		}
	}
	detail := struct {
		Targets []targetResult `json:"targets"`
		Error   string         `json:"error,omitempty"`
	}{Targets: results}
	if failure != nil {
		detail.Error = failure.Error()
	}
	raw, err := json.Marshal(detail)
	return string(raw), err
}

func (e *Executor) backupTarget(ctx context.Context, tenant, tmp string, in backupInput, repo resticRepository) (string, int64, int64, error) {
	if repo.setupErr != nil {
		return "", 0, 0, repo.setupErr
	}
	if _, err := e.restic(ctx, repo, "", nil, "cat", "config"); err != nil {
		if !exited(err, 10) {
			return "", 0, 0, err
		}
		if _, err := e.restic(ctx, repo, "", nil, "init"); err != nil {
			return "", 0, 0, err
		}
	}
	var size int64
	snapshots := make(map[string]string)
	for _, asset := range in.Assets {
		id, bytes, err := e.backupOne(ctx, tenant, tmp, repo, asset)
		if err != nil {
			return "", 0, 0, fmt.Errorf("%s backup failed: %w", asset.Kind, err)
		}
		if id != "" {
			snapshots[asset.tag()] = id
			size += bytes
		}
	}
	manifest, err := json.Marshal(struct {
		Panel     json.RawMessage   `json:"panel"`
		Snapshots map[string]string `json:"snapshots"`
	}{in.Manifest, snapshots})
	if err != nil {
		return "", 0, 0, err
	}
	out, err := e.restic(ctx, repo, "", bytes.NewReader(manifest), "backup", "--host", tenant, "--tag", "manifest", "--stdin", "--stdin-filename", "hostkit-manifest.json")
	if err != nil {
		return "", 0, 0, err
	}
	id, count, err := backupSummary(out)
	if err != nil {
		return "", 0, 0, err
	}
	if _, err := e.restic(ctx, repo, "", nil, retentionArgs(tenant, in)...); err != nil {
		return id, size + count, 0, err
	}
	if in.Check {
		if _, err := e.restic(ctx, repo, "", nil, "check", "--read-data-subset=5%"); err != nil {
			return id, size + count, 0, err
		}
	}
	sizeOnDisk, err := e.backupRepositorySize(ctx, repo)
	return id, size + count, sizeOnDisk, err
}

func (e *Executor) backupRepositorySize(ctx context.Context, repo resticRepository) (int64, error) {
	out, err := e.restic(ctx, repo, "", nil, "stats", "--mode", "raw-data")
	if err != nil {
		return 0, err
	}
	var stats struct {
		Bytes *int64 `json:"total_size"`
	}
	if json.Unmarshal(out, &stats) != nil || stats.Bytes == nil || *stats.Bytes < 0 {
		return 0, fmt.Errorf("invalid restic storage statistics")
	}
	return *stats.Bytes, nil
}

func retentionArgs(tenant string, in backupInput) []string {
	return []string{"forget", "--prune", "--host", tenant, "--group-by", "host,tags",
		"--keep-daily", strconv.Itoa(in.KeepDaily), "--keep-weekly", strconv.Itoa(in.KeepWeekly), "--keep-monthly", strconv.Itoa(in.KeepMonthly)}
}

func backupSummary(output []byte) (string, int64, error) {
	for line := range bytes.SplitSeq(output, []byte("\n")) {
		var summary struct {
			Type  string `json:"message_type"`
			ID    string `json:"snapshot_id"`
			Bytes int64  `json:"total_bytes_processed"`
		}
		if json.Unmarshal(line, &summary) == nil && summary.Type == "summary" && backupHex.MatchString(summary.ID) && summary.Bytes >= 0 {
			return summary.ID, summary.Bytes, nil
		}
	}
	return "", 0, fmt.Errorf("restic did not return a snapshot summary")
}

func (e *Executor) backupOne(ctx context.Context, tenant, tmp string, repo resticRepository, asset backupAsset) (string, int64, error) {
	args := []string{"backup", "--host", tenant, "--tag", asset.tag()}
	var dir string
	switch asset.Kind {
	case "web", "mail":
		if dms, ok := e.mailcow.(*dmsBackend); ok && asset.Kind == "mail" {
			paths, err := dms.backupPaths(ctx, tenant, asset)
			if err != nil || len(paths) == 0 {
				return "", 0, err
			}
			dir = dms.data
			args = append(append(args, "--one-file-system", "--"), paths...)
			break
		}
		parent, name, err := e.backupSource(tenant, asset)
		if err != nil {
			return "", 0, err
		}
		if name == "" {
			return "", 0, nil
		}
		dir = parent
		args = append(args, "--one-file-system", "--exclude", "**/.cache", "--exclude", "**/.next/cache", "--", name)
	case "mysql", "postgres":
		filename, command, env, err := databaseDump(tmp, asset)
		if err != nil {
			return "", 0, err
		}
		defer os.Remove(filepath.Join(tmp, "mysql.cnf"))
		repo.env = append(slices.Clone(repo.env), env...)
		args = append(args, "--stdin-filename", filename, "--stdin-from-command", "--")
		args = append(args, command...)
	}
	out, err := e.restic(ctx, repo, dir, nil, args...)
	if err != nil {
		return "", 0, err
	}
	return backupSummary(out)
}

func (e *Executor) backupSource(tenant string, asset backupAsset) (string, string, error) {
	parent := os.Getenv("BACKUP_MAIL_ROOT")
	name := asset.Name
	if asset.Kind == "web" {
		home, err := filepath.Abs(e.clientsRoot)
		if err != nil {
			return "", "", err
		}
		siteID, err := strconv.ParseInt(asset.Name, 10, 64)
		if err != nil || siteID <= 0 || strconv.FormatInt(siteID, 10) != asset.Name {
			return "", "", fmt.Errorf("invalid backup site ID")
		}
		root, err := e.openTenant(tenant, false)
		if err != nil {
			return "", "", err
		}
		defer root.Close()
		public, err := activeSitePublic(root, siteID)
		if err != nil {
			return "", "", err
		}
		parent, name = filepath.Join(home, tenant, filepath.Dir(public)), "public"
	}
	if asset.Kind == "mail" && filepath.IsAbs(parent) && filepath.Clean(parent) == parent && parent != "/" {
		if err := trustedBackupDir(filepath.Dir(parent)); err != nil {
			return "", "", err
		}
		info, err := os.Lstat(parent)
		if err != nil || !info.IsDir() {
			return "", "", fmt.Errorf("invalid Mailcow vmail root")
		}
	} else if err := trustedBackupDir(parent); err != nil {
		return "", "", err
	} else if asset.Kind == "mail" {
		return "", "", fmt.Errorf("invalid Mailcow vmail root")
	}
	info, err := os.Lstat(filepath.Join(parent, name))
	if errors.Is(err, os.ErrNotExist) && asset.Kind == "mail" && asset.AllowEmpty {
		return parent, "", nil
	}
	if err != nil || !info.IsDir() {
		return "", "", fmt.Errorf("backup source is missing or is not a directory")
	}
	return parent, name, nil
}

func backupEnv(name, fallback string) string {
	if value := os.Getenv(name); value != "" {
		return value
	}
	return fallback
}

func pgBackupEnv(password string) ([]string, error) {
	env := []string{"PGPASSWORD=" + password, "PGSSLMODE=disable", "PGSERVICE", "PGHOSTADDR", "PGOPTIONS=-c search_path=pg_catalog"}
	if ca := os.Getenv("HOSTKIT_CUSTOMER_PG_CA"); ca != "" {
		env[1] = "PGSSLMODE=verify-full"
		env = append(env, "PGSSLROOTCERT="+ca)
	} else if !allowUnverifiedDBTLS() {
		return nil, fmt.Errorf("HOSTKIT_CUSTOMER_PG_CA is required for verified PostgreSQL TLS")
	}
	return env, nil
}

func mysqlBackupDefaults(tmp, password string) (string, error) {
	escape := strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`, "\r", `\r`, "\t", `\t`)
	path := filepath.Join(tmp, "mysql.cnf")
	err := os.WriteFile(path, []byte("[client]\npassword=\""+escape.Replace(password)+"\"\n"), 0600)
	return path, err
}

func databaseDump(tmp string, asset backupAsset) (string, []string, []string, error) {
	if asset.Kind == "postgres" {
		password := os.Getenv("HOSTKIT_CUSTOMER_PG_PASSWORD")
		if password == "" {
			return "", nil, nil, fmt.Errorf("customer PostgreSQL credentials are unavailable")
		}
		host, port := backupEnv("HOSTKIT_CUSTOMER_PG_HOST", "customer-postgres"), backupEnv("HOSTKIT_CUSTOMER_PG_PORT", "5432")
		if err := validateDumpEndpoint(host, port); err != nil {
			return "", nil, nil, err
		}
		env, err := pgBackupEnv(password)
		if err != nil {
			return "", nil, nil, err
		}
		return asset.Name + ".dump", []string{"pg_dump", "-Fc", "--no-password", "--host=" + host, "--port=" + port, "--username=hostkit_agent", "--", asset.Name}, env, nil
	}
	host, port := backupEnv("MYSQL_HOST", "mysql"), backupEnv("MYSQL_PORT", "3306")
	if err := validateDumpEndpoint(host, port); err != nil {
		return "", nil, nil, err
	}
	admin := backupEnv("HOSTKIT_MYSQL_ADMIN_USER", "hostkit_agent")
	password := os.Getenv("HOSTKIT_MYSQL_ADMIN_PASSWORD")
	if password == "" || !mysqlUserPattern.MatchString(admin) || admin == "root" || mysqlTenantAccountPattern.MatchString(admin) {
		return "", nil, nil, fmt.Errorf("invalid MySQL backup credentials")
	}
	defaults, err := mysqlBackupDefaults(tmp, password)
	if err != nil {
		return "", nil, nil, err
	}
	args := []string{"mysqldump", "--defaults-file=" + defaults, "--no-login-paths", "--protocol=TCP", "--host=" + host, "--port=" + port, "--user=" + admin,
		"--single-transaction", "--routines", "--triggers", "--no-tablespaces", "--set-gtid-purged=OFF"}
	tlsArgs, err := mysqlTLSArgs()
	if err != nil {
		return "", nil, nil, err
	}
	args = append(args, tlsArgs...)
	return asset.Name + ".sql", append(args, "--", asset.Name), nil, nil
}

func validateDumpEndpoint(host, port string) error {
	if number, err := strconv.ParseUint(port, 10, 16); err != nil || number == 0 || strings.ContainsAny(host, "\r\n\x00,") {
		return fmt.Errorf("invalid database backup endpoint")
	}
	return nil
}

func (e *Executor) restoreBackup(ctx context.Context, repo resticRepository, tenant, tmp string, in backupInput) (string, error) {
	files, err := e.openTenant(tenant, false)
	if err != nil {
		return "", err
	}
	defer files.Close()
	scoped := *e
	scoped.files = files
	if err := scoped.requireAccount(ctx, AccountInput{Tenant: tenant, UID: int64(in.UID)}); err != nil {
		return "", err
	}
	home, err := scoped.trustedTenantPath(tenant)
	if err != nil {
		return "", err
	}

	parent := home
	if in.Mode == "replace" {
		parent = filepath.Join(home, "sites", in.Asset.Name)
	} else if in.Mode == "import" && in.Asset.Kind == "mail" {
		parent = os.Getenv("BACKUP_MAIL_IMPORT_ROOT")
	}
	if err := trustedBackupDir(parent); err != nil {
		return "", err
	}
	stage, err := os.MkdirTemp(parent, ".restore-")
	if err != nil {
		return "", err
	}
	preserve := false
	defer func() {
		if !preserve {
			_ = os.RemoveAll(stage)
		}
	}()
	target := filepath.Join(stage, "data")
	args := []string{"restore", "--target", target, "--exclude-xattr", "*", "--verify"}
	if in.Asset.Kind == "mail" {
		for _, local := range in.Mailboxes {
			args = append(args, "--include", "/"+in.Asset.Name+"/"+local)
		}
	}
	if _, err := e.restic(ctx, repo, "", nil, append(args, "--", in.Snapshot)...); err != nil {
		return "", err
	}
	root, err := os.OpenRoot(stage)
	if err != nil {
		return "", err
	}
	defer root.Close()
	if in.Mode == "export" && in.Asset.Kind == "mail" && len(in.Mailboxes) == 1 {
		info, err := root.Lstat(filepath.Join("data", in.Asset.Name, in.Mailboxes[0]))
		if err != nil || !info.IsDir() {
			return "", fmt.Errorf("requested mailbox is absent from the snapshot")
		}
	}
	if in.Mode == "import" && in.Asset.Kind != "mail" {
		if err := e.importBackupDatabase(ctx, tmp, root, in.Asset, in.Destination); err != nil {
			return "", err
		}
		return in.Destination.Name, nil
	}
	uid := in.UID
	if in.Mode == "import" {
		uid = 5000
	}
	if err := fs.WalkDir(root.FS(), "data", func(name string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		// The private staging parent remains root-owned during this walk.
		if entry.Type()&os.ModeSymlink != 0 {
			if in.Mode == "replace" {
				return fmt.Errorf("live web restore requires a snapshot without symbolic links")
			}
			return root.Remove(name)
		}
		if !entry.IsDir() && !entry.Type().IsRegular() {
			return root.Remove(name)
		}
		if err := e.host.chown(root, name, uid, uid); err != nil {
			return err
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		return root.Chmod(name, info.Mode().Perm()|0600)
	}); err != nil {
		return "", err
	}
	if in.Mode == "replace" {
		return scoped.replaceWebroot(ctx, tenant, home, stage, in.Asset.Name, &preserve)
	}
	if in.Mode == "import" {
		return e.importBackupMail(ctx, tenant, stage, root, files, in)
	}
	dest := "restored-" + filepath.Base(stage)[len(".restore-"):]
	if err := os.Rename(target, filepath.Join(home, dest)); err != nil {
		return "", err
	}
	return dest, nil
}
