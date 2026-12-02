package actions

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/emanuele/hostkit/agent/internal/wordpress"
)

const (
	ActionWordPressStagingTransfer = "wordpress_staging_transfer"
	ActionWordPressStagingHealth   = "wordpress_staging_health"
	ActionWordPressStagingDelete   = "wordpress_staging_delete"
)

func IsWordPressStagingAction(action string) bool {
	switch action {
	case ActionWordPressStagingTransfer, ActionWordPressStagingHealth, ActionWordPressStagingDelete:
		return true
	}
	return false
}

type wordpressStagingTransfer struct {
	wordpressInstallInput
	SourceID   int64  `json:"source_site_id"`
	SourceHost string `json:"source_hostname"`
	SourceDB   string `json:"source_db_name"`
	SourceUser string `json:"source_username"`
	Scope      string `json:"scope"`
	Operation  string `json:"operation"`
}

func stagingSearchReplace(oldHost, newHost string) ([]string, error) {
	if validateHostname(oldHost) != nil || validateHostname(newHost) != nil || oldHost == newHost {
		return nil, errors.New("invalid WordPress staging hostnames")
	}
	return []string{"search-replace", "https://" + oldHost, "https://" + newHost, "--all-tables", "--skip-columns=guid"}, nil
}

func (e *Executor) stagingWordPress(ctx context.Context, action string, payload json.RawMessage) (string, error) {
	switch action {
	case ActionWordPressStagingDelete:
		var req siteCommandInput
		if json.Unmarshal(payload, &req) != nil || req.SiteID <= 0 {
			return "", errors.New("invalid staging site")
		}
		if err := e.requireAccount(ctx, req.AccountInput); err != nil {
			return "", err
		}
		if _, err := e.files.Lstat(".hostkit"); errors.Is(err, os.ErrNotExist) {
			if _, err := e.files.Lstat(siteReleaseBase(req.SiteID)); errors.Is(err, os.ErrNotExist) {
				return "no staging site on this host", nil
			}
			return "", errors.New("staging site lacks trusted host metadata")
		}
		e.deleteSiteFiles = true
		return e.siteCommand(ActionSiteDelete, payload)
	case ActionWordPressStagingHealth:
		return e.installWordPress(ctx, ActionWordPressStagingHealth, payload)
	}
	var req wordpressStagingTransfer
	if json.Unmarshal(payload, &req) != nil || req.JobID <= 0 || req.SiteID <= 0 || req.SourceID <= 0 || req.SiteID == req.SourceID ||
		(req.Operation != "create" && req.Operation != "push") || (req.Scope != "files" && req.Scope != "database" && req.Scope != "both") {
		return "", errors.New("invalid staging transfer")
	}
	clone := req.Operation == "create"
	if clone && (req.Scope != "both" || !wordpressPassword.MatchString(req.DBPassword)) || !clone && req.DBPassword != "" {
		return "", errors.New("invalid staging transfer credentials")
	}
	args, err := stagingSearchReplace(req.SourceHost, req.Hostname)
	if err != nil {
		return "", err
	}
	source := req.wordpressInstallInput
	source.SiteID, source.Hostname, source.DBName, source.DBUser = req.SourceID, req.SourceHost, req.SourceDB, req.SourceUser
	if validateStagingDatabase(req.wordpressInstallInput) != nil || validateStagingDatabase(source) != nil ||
		source.DBName == req.DBName || source.DBUser == req.DBUser {
		return "", ErrScope
	}
	home, err := e.trustedTenantPath(req.Tenant)
	if err != nil {
		return "", err
	}
	if err := e.requireAccount(ctx, req.AccountInput); err != nil {
		return "", err
	}
	if !e.buildQuotaReady(ctx, req.AccountInput) {
		return "", errors.New("WordPress staging requires an enforced tenant disk quota")
	}
	if err := e.checkComposeProject(ctx, composeProject(req.Tenant), home); err != nil {
		return "", err
	}
	_, srcManifest, err := e.stagingRuntime(source.SiteID)
	if err != nil || !srcManifest.WordPress {
		return "", errors.New("source is not active managed WordPress")
	}
	dst, dstManifest, err := e.stagingRuntime(req.SiteID)
	if err != nil || !clone && !dstManifest.WordPress {
		return "", errors.New("destination WordPress runtime is unavailable")
	}
	srcPublic, dstPublic := sitePublicPath(source.SiteID), sitePublicPath(req.SiteID)
	work := filepath.Join(siteReleaseBase(req.SiteID), fmt.Sprintf(".wordpress-staging-%d", req.JobID))
	if !clone {
		work = filepath.Join(siteReleaseBase(req.SiteID), ".wordpress-snapshots", fmt.Sprint(req.JobID))
		if err := trustedReleaseDirectory(e.files, work); err != nil {
			return "", err
		}
		binding, err := e.files.ReadFile(filepath.Join(work, "database"))
		if err != nil || string(binding) != req.DBName+"\n"+req.DBUser+"\n" {
			return "", errors.New("live snapshot is unavailable")
		}
	} else if err := e.files.Mkdir(work, 0700); err != nil && !errors.Is(err, os.ErrExist) {
		return "", err
	}
	if err := trustedReleaseDirectory(e.files, work); err != nil {
		return "", err
	}
	complete := filepath.Join(work, "staging-copied")
	if _, err := e.files.Lstat(complete); err == nil {
		return "copied", nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	started := filepath.Join(work, "staging-applying")
	if !clone {
		if _, err := e.files.Lstat(started); !errors.Is(err, os.ErrNotExist) {
			return "", errors.New("interrupted staging push requires restore")
		}
	}
	ctx, cancel := context.WithTimeout(ctx, 155*time.Second)
	defer cancel()
	sourceConfig, err := e.readWordPressConfig(srcPublic)
	if err != nil || !managedWordPressConfig(sourceConfig, source) || !standardWordPressPrefix(sourceConfig) {
		return "", errors.New("source requires its managed database and standard table prefix")
	}
	var config []byte
	if clone {
		config = wordpress.StagingConfig(wordpress.DatabaseConfig{Name: req.DBName, User: req.DBUser, Password: req.DBPassword, Host: "mysql"})
	} else {
		config, err = e.readWordPressConfig(dstPublic)
		if err != nil || !managedWordPressConfig(config, req.wordpressInstallInput) || !standardWordPressPrefix(config) {
			return "", errors.New("live WordPress configuration changed")
		}
	}
	if err := e.wordpressFPM(ctx, req.wordpressInstallInput, home, "stop"); err != nil {
		return "", err
	}
	files, db := req.Scope != "database", req.Scope != "files"
	option := "0"
	cli := func(use func(wordpressCLI) error) error {
		return e.runWordPressCLIPhase(ctx, req.wordpressInstallInput, home, dstPublic, dst, dstManifest, true, nil, false, use)
	}
	if db && !clone {
		var output wordpressVersionOutput
		if err := cli(func(run wordpressCLI) error {
			return run(15*time.Second, nil, &output, "option", "get", "blog_public")
		}); err != nil {
			return "", err
		}
		option = strings.TrimSpace(output.String())
		if option != "0" && option != "1" {
			return "", errors.New("invalid live blog_public")
		}
	}
	if !clone {
		if err := atomicWrite(e.files, started, nil, 0600); err != nil {
			return "", err
		}
	}
	budget := &wordpressCopyBudget{bytes: wordpressSnapshotLimit}
	if files {
		if err := e.copyStagingFiles(ctx, req, home, work, srcPublic, dstPublic, config, budget); err != nil {
			return "", err
		}
	}
	if db {
		if err := e.copyStagingDatabase(ctx, source, req.wordpressInstallInput, work, budget); err != nil {
			return "", err
		}
		if err := cli(func(run wordpressCLI) error {
			if err := run(80*time.Second, nil, io.Discard, args...); err != nil {
				return err
			}
			return run(15*time.Second, nil, io.Discard, "option", "update", "blog_public", option)
		}); err != nil {
			return "", err
		}
	}
	if files && !clone {
		services, err := e.webRestoreServices(ctx, req.Tenant, home, req.SiteID)
		if err != nil || len(services) != 2 {
			return "", errors.New("live WordPress services unavailable")
		}
		if err := e.recreateSite(ctx, req.Tenant, home, req.SiteID, services); err != nil {
			return "", err
		}
	}
	if err := atomicWrite(e.files, complete, nil, 0600); err != nil {
		return "", err
	}
	return "copied", nil
}

func validateStagingDatabase(req wordpressInstallInput) error {
	if validateDBName(req.DBName) != nil || !mysqlUserPattern.MatchString(req.DBUser) ||
		!strings.HasPrefix(req.DBName, req.Tenant+"_") || !strings.HasPrefix(req.DBUser, req.Tenant+"_") {
		return ErrScope
	}
	return nil
}

func standardWordPressPrefix(config []byte) bool {
	body := string(config)
	return strings.Count(body, "$table_prefix") == 1 && strings.Contains(body, "\n$table_prefix = 'wp_';\n") &&
		!strings.Contains(body, "'MULTISITE'") && !strings.Contains(body, `"MULTISITE"`)
}

func (e *Executor) stagingRuntime(id int64) (siteDeployment, siteManifest, error) {
	site := siteDeployment{ID: id}
	exists, err := e.siteManifestExists(id)
	if err != nil || !exists {
		return site, siteManifest{}, errors.New("site manifest unavailable")
	}
	manifest, err := e.readSiteManifest(id)
	if err != nil {
		return site, manifest, err
	}
	if _, err := e.files.Lstat(siteStopPath(id)); !errors.Is(err, os.ErrNotExist) {
		return site, manifest, errors.New("site is stopped")
	}
	if err := site.useDeployedRuntime(manifest); err != nil || site.Runtime != "php" {
		return site, manifest, errors.New("site is not PHP")
	}
	public, err := activeSitePublic(e.files, id)
	if err != nil || public != sitePublicPath(id) {
		return site, manifest, errors.New("WordPress staging requires active release zero")
	}
	return site, manifest, nil
}

func (e *Executor) copyStagingFiles(ctx context.Context, req wordpressStagingTransfer, home, work, source, dest string, config []byte, budget *wordpressCopyBudget) error {
	if err := e.prepareWordPressUploads(req.SiteID, req.UID); err != nil {
		return err
	}
	app, uploads := filepath.Join(work, "transfer-public"), filepath.Join(work, "transfer-uploads")
	for _, path := range []string{app, uploads} {
		if err := e.files.RemoveAll(path); err != nil {
			return err
		}
		defer e.files.RemoveAll(path)
	}
	if err := e.copyWordPressWebroot(ctx, source, app, int(req.UID), budget); err != nil {
		return err
	}
	if err := e.copyWordPressWebroot(ctx, wordpressUploadsPath(req.SourceID), uploads, int(req.UID), budget); err != nil {
		return err
	}
	path := filepath.Join(app, "wp-config.php")
	if err := atomicWrite(e.files, path, config, 0640); err != nil {
		return err
	}
	if err := e.host.chown(e.files, path, int(req.UID), int(req.UID)); err != nil {
		return err
	}
	host, ok := e.host.(interface{ exchange(string, string) error })
	if !ok {
		return errors.New("atomic WordPress file transfer is unavailable")
	}
	if err := host.exchange(filepath.Join(home, dest), filepath.Join(home, app)); err != nil {
		return err
	}
	return host.exchange(filepath.Join(home, wordpressUploadsPath(req.SiteID)), filepath.Join(home, uploads))
}

func (e *Executor) copyStagingDatabase(ctx context.Context, source, dest wordpressInstallInput, work string, budget *wordpressCopyBudget) error {
	path := filepath.Join(work, "transfer.sql")
	if err := e.files.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	file, err := e.files.OpenFile(path, os.O_RDWR|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	defer e.files.Remove(path)
	defer file.Close()
	if err := e.wordPressDatabaseMode(ctx, source, nil, &wordpressBoundedWriter{dst: file, budget: budget}, true); err != nil {
		return err
	}
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		return err
	}
	schema := "`" + dest.DBName + "`"
	reset := strings.NewReader("DROP DATABASE IF EXISTS " + schema + ";\nCREATE DATABASE " + schema + " CHARACTER SET utf8mb4;\nUSE " + schema + ";\n")
	return e.wordPressDatabase(ctx, dest, io.MultiReader(reset, file), nil)
}
