package actions

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/netip"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/emanuele/hostkit/agent/internal/wordpress"
)

const wordpressSnapshotLimit = 2 << 30
const wordpressSnapshotEntries = 150000

func IsWordPressUpdateAction(action string) bool {
	switch action {
	case ActionWordPressSnapshot, ActionWordPressUpdate, ActionWordPressHealth, ActionWordPressRestore:
		return true
	default:
		return false
	}
}

func wordpressUpdateCommands(req wordpressInstallInput) ([][]string, error) {
	var commands [][]string
	switch req.Core {
	case "minor":
		commands = append(commands, []string{"core", "update", "--minor"})
	case "major":
		commands = append(commands, []string{"core", "update"})
	case "none":
	default:
		return nil, errors.New("invalid WordPress core update mode")
	}
	if req.Plugins {
		commands = append(commands, []string{"plugin", "update", "--all"})
	}
	if req.Themes {
		commands = append(commands, []string{"theme", "update", "--all"})
	}
	if len(commands) == 0 {
		return nil, errors.New("select at least one WordPress update")
	}
	return append(commands, []string{"core", "update-db"}), nil
}

func (e *Executor) manageWordPressUpdate(ctx context.Context, action string, payload json.RawMessage, req wordpressInstallInput, home, public string, site siteDeployment, manifest siteManifest) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if err := validateDatabaseScope(ActionMysqlGrant, req.Tenant, payload); err != nil {
		return "", err
	}
	if !manifest.WordPress || req.JobID <= 0 || validateHostname(req.Hostname) != nil ||
		validateDBName(req.DBName) != nil || !mysqlUserPattern.MatchString(req.DBUser) {
		return "", errors.New("invalid managed WordPress update scope")
	}
	commands, err := wordpressUpdateCommands(req)
	if err != nil {
		return "", err
	}
	if _, err := checkedSitePublic(e.files, req.SiteID, 0); err != nil {
		return "", err
	}
	if err := e.checkComposeProject(ctx, composeProject(req.Tenant), home); err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(ctx, 155*time.Second)
	defer cancel()

	parent := filepath.Join(siteReleaseBase(req.SiteID), ".wordpress-snapshots")
	if err := e.files.Mkdir(parent, 0700); err != nil && !errors.Is(err, os.ErrExist) {
		return "", err
	}
	if err := trustedReleaseDirectory(e.files, parent); err != nil {
		return "", err
	}
	snapshot := filepath.Join(parent, strconv.FormatInt(req.JobID, 10))
	identity := req.DBName + "\n" + req.DBUser + "\n"
	if action == ActionWordPressSnapshot {
		if !e.buildQuotaReady(ctx, req.AccountInput) {
			return "", errors.New("WordPress snapshots require an enforced tenant disk quota")
		}
		if err := e.snapshotWordPress(ctx, req, home, public, parent, snapshot, identity); err != nil {
			return "", err
		}
		return "snapshot", nil
	}
	if err := trustedReleaseDirectory(e.files, snapshot); err != nil {
		return "", errors.New("WordPress update snapshot unavailable")
	}

	binding, err := e.files.ReadFile(filepath.Join(snapshot, "database"))
	if err != nil || string(binding) != identity {
		return "", errors.New("WordPress snapshot database scope changed")
	}

	switch action {
	case ActionWordPressUpdate:
		if _, err := e.files.Lstat(filepath.Join(snapshot, "restored")); !errors.Is(err, os.ErrNotExist) {
			return "", errors.New("WordPress rollback already completed")
		}
		if _, err := e.files.Lstat(filepath.Join(snapshot, "updated")); err == nil {
			return "updated", nil
		} else if !errors.Is(err, os.ErrNotExist) {
			return "", err
		}
		if _, err := e.files.Lstat(filepath.Join(snapshot, "updating")); !errors.Is(err, os.ErrNotExist) {
			return "", errors.New("interrupted WordPress update requires rollback")
		}
		saved, err := e.readWordPressConfig(filepath.Join(snapshot, "public"))
		if err != nil {
			return "", err
		}
		current, err := e.readWordPressConfig(public)
		if err != nil || !bytes.Equal(saved, current) {
			return "", errors.New("WordPress configuration changed since the snapshot")
		}
		if err := atomicWrite(e.files, filepath.Join(snapshot, "updating"), nil, 0600); err != nil {
			return "", err
		}
		err = e.withWordPressMetadata(ctx, req, home, public, site, manifest, true, func(run wordpressCLI, relay *wordpress.MetadataRelay) error {
			for _, args := range commands {
				if err := run(110*time.Second, nil, io.Discard, args...); err != nil || relay.Failed() {
					return errors.New("WordPress CLI " + strings.Join(args[:2], " ") + " failed")
				}
			}
			return nil
		})
		if err != nil {
			return "", err
		}
		return "updated", atomicWrite(e.files, filepath.Join(snapshot, "updated"), nil, 0600)
	case ActionWordPressHealth:
		return e.healthWordPress(ctx, req, home, public, site, manifest)
	case ActionWordPressRestore:
		if err := e.restoreWordPress(ctx, req, home, public, snapshot); err != nil {
			return "", err
		}
		return "restored", nil
	default:
		return "", errors.New("unknown WordPress update phase")
	}
}

func (e *Executor) wordpressFPM(ctx context.Context, req wordpressInstallInput, home, operation string) error {
	args := append(siteComposeArgs(req.Tenant, home, req.SiteID), operation, "--", fmt.Sprintf("site-%d-fpm", req.SiteID))
	_, err := e.host.run(ctx, home, nil, nil, "docker", args...)
	return err
}

func (e *Executor) snapshotWordPress(ctx context.Context, req wordpressInstallInput, home, public, parent, snapshot, identity string) (err error) {
	if err := trustedReleaseDirectory(e.files, snapshot); err == nil {
		if err := e.pruneWordPressSnapshots(parent, 2); err != nil {
			return err
		}
		return syncWordPressDirectory(e.files, parent)
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := e.pruneWordPressSnapshots(parent, 2); err != nil {
		return err
	}
	stage := filepath.Join(parent, ".snapshot-"+strconv.FormatInt(req.JobID, 10))
	if err := e.files.RemoveAll(stage); err != nil {
		return err
	}
	if err := e.files.Mkdir(stage, 0700); err != nil {
		return err
	}
	defer e.files.RemoveAll(stage)
	defer func() {
		if err != nil {
			startCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 25*time.Second)
			defer cancel()
			err = errors.Join(err, e.wordpressFPM(startCtx, req, home, "start"))
		}
	}()
	if err := e.wordpressFPM(ctx, req, home, "stop"); err != nil {
		return err
	}
	budget := &wordpressCopyBudget{bytes: wordpressSnapshotLimit}
	app := filepath.Join(stage, "public")
	if err := e.copyWordPressWebroot(ctx, public, app, int(req.UID), budget); err != nil {
		return err
	}
	if req.IncludeUploads {
		if err := e.copyWordPressWebroot(ctx, wordpressUploadsPath(req.SiteID), filepath.Join(stage, "uploads"), int(req.UID), budget); err != nil {
			return err
		}
	}
	config, err := e.readWordPressConfig(app)
	if err != nil || !managedWordPressConfig(config, req) {
		return errors.New("WordPress configuration must use its managed database")
	}
	if err := atomicWrite(e.files, filepath.Join(stage, "database"), []byte(identity), 0600); err != nil {
		return err
	}
	dump, err := e.files.OpenFile(filepath.Join(stage, "database.sql"), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	if err := e.host.chown(e.files, filepath.Join(stage, "database.sql"), int(req.UID), int(req.UID)); err != nil {
		dump.Close()
		return err
	}
	dumpErr := e.wordPressDatabase(ctx, req, nil, &wordpressBoundedWriter{dst: dump, budget: budget})
	if err := errors.Join(dumpErr, dump.Sync(), dump.Close()); err != nil {
		return err
	}
	if err := syncWordPressDirectory(e.files, stage); err != nil {
		return err
	}
	if err := e.files.Rename(stage, snapshot); err != nil {
		return err
	}
	if err := e.pruneWordPressSnapshots(parent, 2); err != nil {
		// Without a checkpoint, a retry can finish pruning the published copy.
		return err
	}
	return syncWordPressDirectory(e.files, parent)
}

func (e *Executor) readWordPressConfig(app string) ([]byte, error) {
	root, err := e.files.OpenRoot(app)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	file, err := root.OpenFile("wp-config.php", os.O_RDONLY|syscall.O_NONBLOCK|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() > 64<<10 {
		return nil, errors.New("invalid managed WordPress configuration")
	}
	return io.ReadAll(io.LimitReader(file, 64<<10))
}

func managedWordPressConfig(config []byte, req wordpressInstallInput) bool {
	fields := map[string]string{}
	for line := range strings.SplitSeq(string(config), "\n") {
		key, value, ok := strings.Cut(line, "', '")
		key, define := strings.CutPrefix(key, "define('")
		value, literal := strings.CutSuffix(value, "');")
		switch key {
		case "DB_NAME", "DB_USER", "DB_HOST":
			if _, duplicate := fields[key]; duplicate || !ok || !define || !literal {
				return false
			}
			fields[key] = value
		}
	}
	return fields["DB_NAME"] == req.DBName && fields["DB_USER"] == req.DBUser && fields["DB_HOST"] == "mysql"
}

func (e *Executor) pruneWordPressSnapshots(parent string, keep int) error {
	dir, err := e.files.Open(parent)
	if err != nil {
		return err
	}
	defer dir.Close()
	entries, err := dir.Readdirnames(-1)
	if err != nil {
		return err
	}
	var ids []int64
	for _, name := range entries {
		if id, err := strconv.ParseInt(name, 10, 64); err == nil && id > 0 && name == strconv.FormatInt(id, 10) {
			ids = append(ids, id)
		}
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] > ids[j] })
	for _, id := range ids[min(keep, len(ids)):] {
		if err := e.files.RemoveAll(filepath.Join(parent, strconv.FormatInt(id, 10))); err != nil {
			return err
		}
	}
	return nil
}

func (e *Executor) restoreWordPress(ctx context.Context, req wordpressInstallInput, home, public, snapshot string) error {
	restored := filepath.Join(snapshot, "restored")
	if _, err := e.files.Lstat(restored); !errors.Is(err, os.ErrNotExist) {
		return err
	}
	services, err := e.webRestoreServices(ctx, req.Tenant, home, req.SiteID)
	if err != nil || len(services) != 2 {
		return errors.New("WordPress restore services unavailable")
	}
	app := filepath.Join(snapshot, "public")
	dump, err := e.files.Open(filepath.Join(snapshot, "database.sql"))
	if err != nil {
		return err
	}
	defer dump.Close()
	stage := filepath.Join(snapshot, "restore-public")
	if err := e.files.RemoveAll(stage); err != nil {
		return err
	}
	defer e.files.RemoveAll(stage)
	budget := &wordpressCopyBudget{bytes: wordpressSnapshotLimit}
	if err := e.copyWordPressWebroot(ctx, app, stage, int(req.UID), budget); err != nil {
		return err
	}
	savedUploads := filepath.Join(snapshot, "uploads")
	var stagedUploads string
	if _, err := e.files.Lstat(savedUploads); err == nil {
		stagedUploads = filepath.Join(snapshot, "restore-uploads")
		if err := e.files.RemoveAll(stagedUploads); err != nil {
			return err
		}
		defer e.files.RemoveAll(stagedUploads)
		if err := e.copyWordPressWebroot(ctx, savedUploads, stagedUploads, int(req.UID), budget); err != nil {
			return err
		}
	} else if req.IncludeUploads || !errors.Is(err, os.ErrNotExist) {
		return err
	}
	host, ok := e.host.(interface{ exchange(string, string) error })
	if !ok {
		return errors.New("atomic WordPress file restore is unavailable")
	}
	if err := e.wordpressFPM(ctx, req, home, "stop"); err != nil {
		return err
	}
	if err := e.removeWordPressRunner(ctx, req, home, wordpressService); err != nil {
		return err
	}
	if err := e.wordPressDatabase(ctx, req, dump, nil); err != nil {
		return err
	}
	if err := host.exchange(filepath.Join(home, public), filepath.Join(home, stage)); err != nil {
		return err
	}
	if stagedUploads != "" {
		if err := host.exchange(filepath.Join(home, wordpressUploadsPath(req.SiteID)), filepath.Join(home, stagedUploads)); err != nil {
			return err
		}
	}
	if err := e.recreateSite(ctx, req.Tenant, home, req.SiteID, services); err != nil {
		return err
	}
	return atomicWrite(e.files, restored, nil, 0600)
}

func (e *Executor) healthWordPress(ctx context.Context, req wordpressInstallInput, home, public string, site siteDeployment, manifest siteManifest) (string, error) {
	if err := e.wordpressFPM(ctx, req, home, "start"); err != nil {
		return "", err
	}
	var output wordpressVersionOutput
	err := e.withWordPressMetadata(ctx, req, home, public, site, manifest, false, func(run wordpressCLI, _ *wordpress.MetadataRelay) error {
		if err := run(15*time.Second, nil, io.Discard, "core", "is-installed"); err != nil {
			return err
		}
		return run(10*time.Second, nil, &output, "core", "version")
	})
	if err != nil {
		return "", err
	}
	version := strings.TrimSpace(output.String())
	if !wordpress.ValidVersion(version) {
		return "", errors.New("invalid WordPress version after update")
	}
	web, err := e.cronContainer(ctx, home, req.Tenant, fmt.Sprintf("site-%d-web", req.SiteID), false)
	if err != nil {
		return "", err
	}
	probe, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	// BusyBox nc (the nginx-unprivileged Alpine image) exits as soon as its
	// stdin reaches EOF, which closes the connection before nginx answers and
	// makes every probe look failed. curl reads the status without stdin.
	var response wordpressHTTPStatus
	err = e.host.runStream(probe, nil, &response, "docker", "exec", "--", web.ID,
		"curl", "-sS", "-o", "/dev/null", "-D", "-", "--max-time", "8",
		"-H", "Host: "+req.Hostname, "http://127.0.0.1:8080/")
	if (err != nil && !response.complete) || response.code < 200 || response.code >= 500 {
		return "", errors.New("WordPress home page health check failed")
	}
	return version, nil
}

type wordpressHTTPStatus struct {
	line     []byte
	code     int
	complete bool
}

func (w *wordpressHTTPStatus) Write(data []byte) (int, error) {
	for _, c := range data {
		if c == '\n' {
			fields := strings.Fields(string(w.line))
			if len(fields) >= 2 && (fields[0] == "HTTP/1.0" || fields[0] == "HTTP/1.1") && len(fields[1]) == 3 {
				w.code, _ = strconv.Atoi(fields[1])
			}
			w.complete = true
			return 0, io.EOF
		}
		if len(w.line) == 512 {
			return 0, errors.New("invalid HTTP status line")
		}
		w.line = append(w.line, c)
	}
	return len(data), nil
}

func (e *Executor) wordPressDatabase(ctx context.Context, req wordpressInstallInput, restore io.Reader, output io.Writer) (err error) {
	return e.wordPressDatabaseMode(ctx, req, restore, output, false)
}

func (e *Executor) wordPressDatabaseMode(ctx context.Context, req wordpressInstallInput, restore io.Reader, output io.Writer, portable bool) (err error) {
	// Use the existing admin connection to authorize a short-lived account
	// with privileges on this schema alone. Never feed dump SQL to the admin.
	source, err := e.mysqlExecContext(ctx, "SELECT SUBSTRING_INDEX(CURRENT_USER(), '@', -1);")
	source = strings.TrimSpace(source)
	ip, parseErr := netip.ParseAddr(source)
	if err != nil || (parseErr != nil || ip.Zone() != "") && source != "localhost" {
		return errors.New("WordPress snapshot requires a fixed MySQL admin source address")
	}
	if restore == nil {
		// A restricted importer cannot restore objects with arbitrary DEFINERs.
		schema := "'" + req.DBName + "'"
		query := "SELECT EXISTS(SELECT 1 FROM information_schema.TABLES WHERE TABLE_SCHEMA=" + schema +
			" AND TABLE_TYPE <> 'BASE TABLE' UNION ALL SELECT 1 FROM information_schema.TRIGGERS WHERE TRIGGER_SCHEMA=" + schema +
			" UNION ALL SELECT 1 FROM information_schema.ROUTINES WHERE ROUTINE_SCHEMA=" + schema +
			" UNION ALL SELECT 1 FROM information_schema.EVENTS WHERE EVENT_SCHEMA=" + schema + ");"
		result, err := e.mysqlExecContext(ctx, query)
		if err != nil || strings.TrimSpace(result) != "0" {
			return errors.New("WordPress snapshot requires a database without views, triggers, routines or events")
		}
	}
	var suffix [10]byte
	rand.Read(suffix[:])
	user := "hostkit_wp_" + hex.EncodeToString(suffix[:])
	account := "'" + user + "'@'" + source + "'"
	password := rand.Text() + "a!"
	if _, err := e.mysqlExecContext(ctx, "CREATE USER "+account+" IDENTIFIED BY '"+password+"' REQUIRE SSL;"); err != nil {
		return err
	}
	defer func() {
		_, cleanup := e.mysqlExecContext(context.WithoutCancel(ctx), "DROP USER IF EXISTS "+account+";")
		err = errors.Join(err, cleanup)
	}()
	if _, err := e.mysqlExecContext(ctx, "GRANT ALL ON `"+mysqlGrantDatabase(req.DBName)+"`.* TO "+account+";"); err != nil {
		return err
	}
	dir, err := os.MkdirTemp("", "hostkit-wordpress-db-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	defaults, err := mysqlBackupDefaults(dir, password)
	if err != nil {
		return err
	}
	host, port := backupEnv("MYSQL_HOST", "mysql"), backupEnv("MYSQL_PORT", "3306")
	if err := validateDumpEndpoint(host, port); err != nil {
		return err
	}
	tls, err := mysqlTLSArgs()
	if err != nil {
		return err
	}
	args := append([]string{"--defaults-file=" + defaults, "--no-login-paths", "--protocol=TCP",
		"--host=" + host, "--port=" + port, "--user=" + user}, tls...)
	if restore == nil {
		args = append(args, "--single-transaction", "--quick", "--skip-triggers",
			"--no-tablespaces", "--set-gtid-purged=OFF", "--hex-blob")
		if !portable {
			args = append(args, "--add-drop-database", "--databases")
		}
		args = append(args, "--", req.DBName)
		return e.host.runStream(ctx, nil, output, "mysqldump", args...)
	}
	args = append(args, "--batch", "--binary-mode", "--skip-force", "--local-infile=0", "--default-character-set=utf8mb4")
	return e.host.runDiscard(ctx, restore, []string{"MYSQL_PWD"}, "mysql", args...)
}

type wordpressCopyBudget struct {
	bytes   int64
	entries int
}

type wordpressBoundedWriter struct {
	dst    io.Writer
	budget *wordpressCopyBudget
}

func (w *wordpressBoundedWriter) Write(data []byte) (int, error) {
	if int64(len(data)) > w.budget.bytes {
		return 0, errors.New("WordPress snapshot exceeds its size limit")
	}
	n, err := w.dst.Write(data)
	w.budget.bytes -= int64(n)
	return n, err
}

func (e *Executor) copyWordPressWebroot(ctx context.Context, source, destination string, uid int, budget *wordpressCopyBudget) error {
	root, err := e.files.OpenRoot(source)
	if err != nil {
		return err
	}
	defer root.Close()
	var dirs []string
	err = fs.WalkDir(root.FS(), ".", func(name string, _ fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		budget.entries++
		if budget.entries > wordpressSnapshotEntries {
			return errors.New("WordPress snapshot has too many files")
		}
		dest := filepath.Join(destination, name)
		info, err := root.Lstat(name)
		if err != nil {
			return err
		}
		if info.IsDir() {
			dirs = append(dirs, dest)
			if err := e.files.Mkdir(dest, info.Mode().Perm()|0700); err != nil {
				return err
			}
		} else {
			if err := copyWordPressFile(e.host, root, e.files, name, dest, info, uid, budget); err != nil {
				return err
			}
			return nil
		}
		return e.host.chown(e.files, dest, uid, uid)
	})
	if err != nil {
		return err
	}
	for i := len(dirs) - 1; i >= 0; i-- {
		if err := syncWordPressDirectory(e.files, dirs[i]); err != nil {
			return err
		}
	}
	return nil
}

func syncWordPressDirectory(root *os.Root, path string) error {
	dir, err := root.Open(path)
	if err != nil {
		return err
	}
	defer dir.Close()
	return dir.Sync()
}

func copyWordPressFile(host hostCommand, source, dest *os.Root, name, path string, info os.FileInfo, uid int, budget *wordpressCopyBudget) error {
	if !info.Mode().IsRegular() {
		return errors.New("WordPress snapshots require regular files and directories")
	}
	in, err := source.OpenFile(name, os.O_RDONLY|syscall.O_NONBLOCK|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return err
	}
	defer in.Close()
	actual, err := in.Stat()
	if err != nil || !os.SameFile(info, actual) {
		return errors.New("WordPress file changed during snapshot")
	}
	stat, ok := actual.Sys().(*syscall.Stat_t)
	if !ok || stat.Nlink != 1 || stat.Uid != uint32(uid) {
		return errors.New("WordPress snapshot file must belong exclusively to its tenant")
	}
	out, err := dest.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, info.Mode().Perm())
	if err != nil {
		return err
	}
	if err := host.chown(dest, path, uid, uid); err != nil {
		out.Close()
		return err
	}
	_, err = io.Copy(&wordpressBoundedWriter{dst: out, budget: budget}, in)
	return errors.Join(err, out.Sync(), out.Close())
}

func (e *Executor) removeWordPressRunner(ctx context.Context, req wordpressInstallInput, home, service string) error {
	old, err := e.cronContainer(ctx, home, req.Tenant, service, true)
	if err != nil || old.ID == "" {
		return err
	}
	_, err = e.host.run(ctx, "", nil, nil, "docker", "container", "rm", "--force", "--", old.ID)
	return err
}
