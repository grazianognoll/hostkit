package actions

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/mail"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/emanuele/hostkit/agent/internal/wordpress"
	"gopkg.in/yaml.v3"
)

const wordpressService = "hostkit-wordpress"
const wordpressUploadsTarget = siteWebRoot + "/wp-content/uploads"

var wordpressAdmin = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.@-]{0,59}$`)
var wordpressPassword = regexp.MustCompile(`^[A-Za-z0-9!]{20,128}$`)

type wordpressInstallInput struct {
	siteCommandInput
	JobID            int64  `json:"job_id"`
	Version          string `json:"version"`
	Locale           string `json:"locale"`
	Hostname         string `json:"hostname"`
	Title            string `json:"title"`
	AdminUser        string `json:"admin_user"`
	AdminEmail       string `json:"admin_email"`
	AdminPassword    string `json:"admin_password"`
	DBName           string `json:"db_name"`
	DBUser           string `json:"username"`
	DBPassword       string `json:"db_password"`
	Core             string `json:"core"`
	Plugins          bool   `json:"plugins"`
	Themes           bool   `json:"themes"`
	IncludeUploads   bool   `json:"include_uploads"`
	ConfirmOverwrite bool   `json:"confirm_overwrite"`
}

func (req wordpressInstallInput) validate(payload json.RawMessage) error {
	if err := validateDatabaseScope(ActionMysqlGrant, req.Tenant, payload); err != nil {
		return err
	}
	email, err := mail.ParseAddress(req.AdminEmail)
	if req.JobID <= 0 || validateHostname(req.Hostname) != nil ||
		validateDBName(req.DBName) != nil || !mysqlUserPattern.MatchString(req.DBUser) ||
		!wordpressPassword.MatchString(req.DBPassword) || !wordpressPassword.MatchString(req.AdminPassword) ||
		!wordpressAdmin.MatchString(req.AdminUser) || err != nil || email.Address != req.AdminEmail ||
		strings.HasPrefix(req.AdminEmail, "-") || len(req.AdminEmail) > 100 || strings.ContainsFunc(req.AdminEmail, unicode.IsControl) ||
		strings.TrimSpace(req.Title) == "" || len(req.Title) > 240 || !utf8.ValidString(req.Title) ||
		strings.ContainsFunc(req.Title, unicode.IsControl) {
		return errors.New("invalid WordPress install fields")
	}
	return nil
}

func wordpressUploadsPath(siteID int64) string {
	return filepath.Join(siteReleaseBase(siteID), "wordpress-uploads")
}

func (e *Executor) installWordPress(ctx context.Context, action string, payload json.RawMessage) (string, error) {
	var req wordpressInstallInput
	if json.Unmarshal(payload, &req) != nil || req.SiteID <= 0 {
		return "", errors.New("invalid WordPress site")
	}
	if action == ActionWordPressInstall {
		if err := req.validate(payload); err != nil {
			return "", err
		}
	}
	home, err := e.trustedTenantPath(req.Tenant)
	if err != nil {
		return "", err
	}
	if err := e.requireAccount(ctx, req.AccountInput); err != nil {
		return "", err
	}
	exists, err := e.siteManifestExists(req.SiteID)
	if err != nil || !exists {
		return "", errors.New("WordPress site has no trusted manifest")
	}
	if _, err := e.files.Lstat(siteStopPath(req.SiteID)); !os.IsNotExist(err) {
		return "", errors.New("WordPress requires a started site")
	}
	manifest, err := e.readSiteManifest(req.SiteID)
	if err != nil {
		return "", err
	}
	site := siteDeployment{ID: req.SiteID}
	if err := site.useDeployedRuntime(manifest); err != nil || site.Runtime != "php" {
		return "", errors.New("WordPress requires a PHP site")
	}
	base := siteReleaseBase(req.SiteID)
	for _, path := range []string{"sites", base} {
		if err := trustedReleaseDirectory(e.files, path); err != nil {
			return "", err
		}
	}
	public := sitePublicPath(req.SiteID)
	if target, err := e.files.Readlink(filepath.Join(base, "current")); err == nil && target != "public" || err != nil && !os.IsNotExist(err) {
		return "", errors.New("WordPress requires active release zero")
	}
	if action == ActionWordPressStagingHealth {
		if !manifest.WordPress || validateHostname(req.Hostname) != nil || validateStagingDatabase(req) != nil {
			return "", errors.New("invalid staging health scope")
		}
		if _, err := checkedSitePublic(e.files, req.SiteID, 0); err != nil {
			return "", err
		}
		return e.healthWordPress(ctx, req, home, public, site, manifest)
	}
	if IsWordPressUpdateAction(action) {
		return e.manageWordPressUpdate(ctx, action, payload, req, home, public, site, manifest)
	}
	if action == ActionWordPressCoreVersion {
		if !manifest.WordPress {
			return "", errors.New("WordPress site has no managed runtime")
		}
		if err := validateHostname(req.Hostname); err != nil {
			return "", err
		}
		if _, err := checkedSitePublic(e.files, req.SiteID, 0); err != nil {
			return "", err
		}
		var output wordpressVersionOutput
		err := e.withWordPressCLI(ctx, req, home, public, site, manifest, false, func(run wordpressCLI) error {
			return run(10*time.Second, nil, &output, "core", "version")
		})
		if err != nil {
			return "", err
		}
		version := strings.TrimSpace(output.String())
		if !wordpress.ValidVersion(version) {
			return "", errors.New("invalid installed WordPress version")
		}
		type coreResult struct {
			available string
			err       error
		}
		core := make(chan coreResult, 1)
		go func() {
			available, err := wordpress.AvailableVersion(ctx, version, os.Getenv("HOSTKIT_GIT_DENY_CIDRS"))
			core <- coreResult{available, err}
		}()
		status := wordpress.CoreStatus{InstalledVersion: version}
		status.ExtensionCheckFailed = e.wordpressExtensionCounts(ctx, req, home, public, site, manifest, &status) != nil
		result := <-core
		status.AvailableVersion, status.LatestVersion, status.CheckFailed = result.available, result.available, result.err != nil
		body, marshalErr := json.Marshal(status)
		return string(body), marshalErr
	}
	checkEmpty := func() (bool, error) {
		if _, err := checkedSitePublic(e.files, req.SiteID, 0); err != nil {
			return false, err
		}
		return emptyWordPressDirectory(e.files, public)
	}

	if action == ActionWordPressPreflight {
		empty, err := checkEmpty()
		if err != nil {
			return "", err
		}
		if !empty && !req.ConfirmOverwrite {
			return "not_empty", nil
		}
		return "ready", nil
	}

	ctx, stop := context.WithTimeout(ctx, 150*time.Second)
	defer stop()
	work := filepath.Join(base, fmt.Sprintf(".wordpress-%d", req.JobID))
	if err := e.files.Mkdir(work, 0700); err != nil && !os.IsExist(err) {
		return "", err
	}
	if err := trustedReleaseDirectory(e.files, work); err != nil {
		return "", err
	}
	published := filepath.Join(work, "published")
	if _, err := e.files.Lstat(published); err == nil {
		return "installed", nil
	} else if !os.IsNotExist(err) {
		return "", err
	}
	app := filepath.Join(work, "app")
	old := filepath.Join(work, "previous-public")
	ready := filepath.Join(work, "ready")
	if _, err := e.files.Lstat(ready); os.IsNotExist(err) {
		if err := e.files.RemoveAll(app); err != nil {
			return "", err
		}
		empty, err := checkEmpty()
		if err != nil {
			return "", err
		}
		if !empty && !req.ConfirmOverwrite {
			return "", errors.New("webroot became non-empty")
		}
		if err := e.stageWordPress(ctx, req, work, app); err != nil {
			return "", err
		}
		if err := e.prepareWordPressUploads(req.SiteID, req.UID); err != nil {
			return "", err
		}
		if err := e.runWordPress(ctx, req, home, app, site, manifest); err != nil {
			return "", err
		}
		if err := atomicWrite(e.files, ready, nil, 0600); err != nil {
			return "", err
		}
	} else if err != nil {
		return "", err
	}
	if _, err := e.files.Lstat(old); os.IsNotExist(err) {
		empty, err := checkEmpty()
		if err != nil {
			return "", err
		}
		if !empty && !req.ConfirmOverwrite {
			return "", errors.New("webroot became non-empty")
		}
		if err := e.files.Rename(public, old); err != nil {
			return "", err
		}
	} else if err != nil {
		return "", err
	}
	// Check the moved directory before publishing, including after a crash
	// between the two renames. A tenant file added during the swap is preserved.
	if !req.ConfirmOverwrite {
		empty, err := emptyWordPressDirectory(e.files, old)
		if err != nil || !empty {
			if _, existsErr := e.files.Lstat(app); existsErr == nil {
				if restoreErr := e.files.Rename(old, public); restoreErr != nil {
					return "", restoreErr
				}
				return "", errors.New("webroot became non-empty")
			}
			if err != nil {
				return "", err
			}
		}
	}
	if _, err := e.files.Lstat(app); err == nil {
		if err := e.files.Rename(app, public); err != nil {
			return "", err
		}
	} else if !os.IsNotExist(err) {
		return "", err
	}
	if _, err := checkedSitePublic(e.files, req.SiteID, 0); err != nil {
		return "", err
	}
	return "installed", atomicWrite(e.files, published, nil, 0600)
}

func emptyWordPressDirectory(root *os.Root, path string) (bool, error) {
	dir, err := root.Open(path)
	if err != nil {
		return false, err
	}
	defer dir.Close()
	_, err = dir.Readdirnames(1)
	if errors.Is(err, io.EOF) {
		return true, nil
	}
	return false, err
}

func (e *Executor) stageWordPress(ctx context.Context, req wordpressInstallInput, work, app string) error {
	workspace := filepath.Join(e.files.Name(), work)
	stage, err := wordpress.StageLocaleRelease(ctx, workspace, req.Version, req.Locale,
		os.Getenv("HOSTKIT_WORDPRESS_MIRROR"), os.Getenv("HOSTKIT_GIT_DENY_CIDRS"))
	if err != nil {
		return err
	}
	defer os.RemoveAll(stage)
	if err := os.Rename(filepath.Join(stage, "wordpress"), filepath.Join(e.files.Name(), app)); err != nil {
		return err
	}
	root, err := e.files.OpenRoot(app)
	if err != nil {
		return err
	}
	defer root.Close()
	if err := root.MkdirAll("wp-content/uploads", 0750); err != nil {
		return err
	}
	if err := atomicWrite(root, "wp-config.php", wordpress.Config(wordpress.DatabaseConfig{
		Name: req.DBName, User: req.DBUser, Password: req.DBPassword, Host: "mysql",
	}), 0640); err != nil {
		return err
	}
	return ownReleaseFiles(ctx, e.host, root, int(req.UID))
}

func (e *Executor) runWordPress(ctx context.Context, req wordpressInstallInput, home, app string, site siteDeployment, manifest siteManifest) error {
	return e.withWordPressCLI(ctx, req, home, app, site, manifest, true, func(run wordpressCLI) error {
		locale := req.Locale
		if locale == "" {
			locale = "en_US"
		}

		if err := run(40*time.Second, strings.NewReader(req.AdminPassword+"\n"), io.Discard, "core", "install",
			"--title="+req.Title, "--admin_user="+req.AdminUser, "--admin_email="+req.AdminEmail,
			"--locale="+locale, "--skip-email", "--prompt=admin_password"); err != nil {
			return errors.New("WordPress CLI install did not complete")
		}
		// A crash after MySQL committed may leave the site already installed on
		// retry. Verify that the intended credentials actually work in either case.
		credentials, err := json.Marshal([2]string{req.AdminUser, req.AdminPassword})
		if err != nil {
			return err
		}
		const verify = `[$name,$password]=json_decode(stream_get_contents(STDIN),true);
$user=get_user_by('login',$name);
exit($user && user_can($user,'manage_options') && wp_check_password($password,$user->user_pass,$user->ID) ? 0 : 1);`
		if err := run(15*time.Second, strings.NewReader(string(credentials)), io.Discard, "eval", verify); err != nil {
			return errors.New("WordPress CLI could not verify administrator credentials")
		}
		return nil
	})
}

type wordpressVersionOutput struct {
	data []byte
}

func (w *wordpressVersionOutput) Write(p []byte) (int, error) {
	if len(p) > 64-len(w.data) {
		return 0, errors.New("WordPress version output exceeded limit")
	}
	w.data = append(w.data, p...)
	return len(p), nil
}

func (w *wordpressVersionOutput) String() string { return string(w.data) }

type wordpressCLI func(time.Duration, io.Reader, io.Writer, ...string) error

func (e *Executor) withWordPressCLI(ctx context.Context, req wordpressInstallInput, home, app string, site siteDeployment, manifest siteManifest, writable bool, use func(wordpressCLI) error) error {
	return e.runWordPressCLI(ctx, req, home, app, site, manifest, writable, nil, use)
}

func (e *Executor) runWordPressCLI(ctx context.Context, req wordpressInstallInput, home, app string, site siteDeployment, manifest siteManifest, writable bool, metadata *siteBind, use func(wordpressCLI) error) error {
	return e.runWordPressCLIPhase(ctx, req, home, app, site, manifest, writable, metadata, true, use)
}

func (e *Executor) runWordPressCLIPhase(ctx context.Context, req wordpressInstallInput, home, app string, site siteDeployment, manifest siteManifest, writable bool, metadata *siteBind, restart bool, use func(wordpressCLI) error) error {
	if err := e.checkComposeProject(ctx, composeProject(req.Tenant), home); err != nil {
		return err
	}
	prefix := fmt.Sprintf("site-%d-", req.SiteID)
	source := manifest.Services[prefix+"fpm"]
	uid, err := req.uid()
	if err != nil {
		return err
	}
	container, err := e.cronContainer(ctx, home, req.Tenant, prefix+"fpm", false)
	if err != nil || container.Config.User != uid+":"+uid ||
		!strings.HasPrefix(container.Image, "sha256:") || !dockerContainerID.MatchString(strings.TrimPrefix(container.Image, "sha256:")) ||
		source.Image != extendedPHPImage(site.Version) {
		return errors.New("WordPress requires a deployed extended PHP image")
	}
	serviceName, path := wordpressService, ".hostkit/wordpress-run.yml"
	if !writable {
		serviceName, path = "hostkit-wordpress-version", ".hostkit/wordpress-version.yml"
	}
	cleanup := func(ctx context.Context) error {
		return e.removeWordPressRunner(ctx, req, home, serviceName)
	}
	if err := cleanup(ctx); err != nil {
		return err
	}
	share, err := deployedRuntimeShare(manifest)
	if err != nil {
		return err
	}
	webroot := readOnlySiteBind(app, siteWebRoot)
	if writable && metadata != nil {
		webroot.ReadOnly = false
	}
	loopImage := e.tenantHasLoopImage(req.Tenant)
	if loopImage {
		webroot.Bind.Propagation = "rslave"
	}
	if !writable {
		share.cpu = min(share.cpu, 0.25)
		share.memory = min(share.memory, 64)
		share.pids = min(share.pids, 16)
	}
	service := siteService{
		composeService: limitedService(container.Image, uid, share.cpu, share.memory, share.pids),
		Restart:        "no", Init: true,
		Labels:      map[string]string{"traefik.enable": "false"},
		Volumes:     []siteBind{webroot},
		Environment: map[string]string{"HOME": "/tmp", "WP_CLI_CONFIG_PATH": "/dev/null", "PHP_INI_SCAN_DIR": ""},
	}
	var networks map[string]siteNetwork
	if writable || metadata != nil {
		network := prefix + "db"
		networkConfig := manifest.Networks[network]
		if networkConfig.Name != siteNetworkName(req.Tenant, req.SiteID, "db") || !networkConfig.External {
			return errors.New("invalid WordPress database network")
		}
		bridge, err := e.inspectSiteBridge(ctx, networkConfig.Name, true)
		if err != nil || bridge.ID == "" {
			return errors.New("WordPress database network unavailable")
		}
		networks = map[string]siteNetwork{network: networkConfig}
		service.Networks = []string{network}
	}
	if metadata != nil {
		service.Volumes = append(service.Volumes, *metadata)
		if writable {
			service.Tmpfs = []string{"/tmp:rw,noexec,nosuid,nodev,mode=1777,size=136m"}
		}
	}
	if writable && metadata == nil {
		uploads := readOnlySiteBind(wordpressUploadsPath(req.SiteID), wordpressUploadsTarget)
		uploads.ReadOnly = false
		if loopImage {
			uploads.Bind.Propagation = "rslave"
		}
		service.Volumes = append(service.Volumes, uploads)
	}
	if writable {
		fpm := append(siteComposeArgs(req.Tenant, home, req.SiteID), "stop", "--", prefix+"fpm")
		if _, err := e.host.run(ctx, home, nil, nil, "docker", fpm...); err != nil {
			return err
		}
	} else if metadata == nil {
		service.NetworkMode = "none"
	}
	defer func() {
		recoverCtx, done := context.WithTimeout(context.WithoutCancel(ctx), 25*time.Second)
		defer done()
		if cleanup(recoverCtx) == nil && writable && metadata == nil && restart {
			args := append(siteComposeArgs(req.Tenant, home, req.SiteID), "start", "--", prefix+"fpm")
			_, _ = e.host.run(recoverCtx, home, nil, nil, "docker", args...)
		}
	}()

	service.Logging = composeLogging{Driver: "none"}
	defer e.files.Remove(path)
	run := func(timeout time.Duration, input io.Reader, output io.Writer, args ...string) error {
		service.Entrypoint = []string{"php", "-d", "extension=mysqli"}
		if writable && metadata != nil {
			service.Entrypoint = append(service.Entrypoint, "-d", "extension=zip")
		}
		service.Entrypoint = append(service.Entrypoint, "/usr/local/lib/wp-cli.phar",
			"--path="+siteWebRoot, "--skip-plugins", "--skip-themes", "--skip-packages",
			"--url=https://"+req.Hostname)
		if metadata != nil {
			service.Entrypoint = append(service.Entrypoint, "--require=/run/hostkit/metadata.php")
		}
		service.Entrypoint = append(service.Entrypoint, args...)
		for i, arg := range service.Entrypoint {
			// Compose interpolates dollars in YAML strings before Docker sees argv.
			service.Entrypoint[i] = strings.ReplaceAll(arg, "$", "$$")
		}
		body, err := yaml.Marshal(siteManifest{Services: map[string]siteService{serviceName: service},
			Networks: networks})
		if err != nil {
			return err
		}
		if err := atomicWrite(e.files, path, body, 0600); err != nil {
			return err
		}
		call, cancel := context.WithTimeout(ctx, timeout)
		defer cancel()
		// The install caller discards stdout because WP-CLI can echo prompts.
		return e.host.runStream(call, input, output, "docker", "compose",
			"--project-name", composeProject(req.Tenant), "--env-file", os.DevNull, "--project-directory", home,
			"-f", filepath.Join(home, path), "run", "--rm", "--no-deps", "--pull", "never", "-T", "--", serviceName)
	}
	return use(run)
}

func (e *Executor) prepareWordPressUploads(siteID, uid int64) error {
	path := wordpressUploadsPath(siteID)
	if err := e.files.Mkdir(path, 0750); err != nil && !errors.Is(err, fs.ErrExist) {
		return err
	}
	info, err := e.files.Lstat(path)
	if err != nil || !info.IsDir() {
		return errors.New("invalid WordPress uploads directory")
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return errors.New("cannot determine WordPress uploads ownership")
	}
	if stat.Uid == uint32(uid) && stat.Gid == uint32(uid) {
		return nil
	}
	if !trustedOwner(info) {
		return errors.New("WordPress uploads belong to a different user")
	}
	return e.host.chown(e.files, path, int(uid), int(uid))
}
