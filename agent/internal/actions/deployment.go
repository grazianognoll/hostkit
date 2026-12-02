package actions

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"time"

	"github.com/emanuele/hostkit/agent/internal/deployarchive"
	"github.com/emanuele/hostkit/agent/internal/gitdeploy"
)

const (
	ActionDeployRelease   = "deploy_release"
	ActionRollbackRelease = "rollback_release"
)

type deploymentArtifactKey struct{}
type deploymentArtifact struct {
	file     *os.File
	commit   func() bool
	progress func(string)
}

// ExecuteDeployment is called only after the agent server verifies the signed
// metadata and checks the streamed artifact against its signed digest.
func (e *Executor) ExecuteDeployment(ctx context.Context, tenant string, payload json.RawMessage, archive *os.File, commit func() bool, progress func(string)) (string, error) {
	return e.ExecuteContext(context.WithValue(ctx, deploymentArtifactKey{}, deploymentArtifact{archive, commit, progress}), ActionDeployRelease, tenant, payload)
}

func (e *Executor) deployment(ctx context.Context, action string, payload json.RawMessage) (string, error) {
	var req struct {
		siteCommandInput
		Number         int64              `json:"number"`
		Format         string             `json:"format"`
		Keep           int                `json:"keep"`
		Build          releaseBuild       `json:"build"`
		Git            *gitdeploy.Request `json:"git,omitempty"`
		ExpectedActive *int64             `json:"expected_active"`
	}
	if json.Unmarshal(payload, &req) != nil || req.SiteID <= 0 || req.Number < 0 || req.Keep < 1 || req.Keep > 20 {
		return "", fmt.Errorf("invalid deployment metadata")
	}
	if err := e.requireAccount(ctx, req.AccountInput); err != nil {
		return "", fmt.Errorf("deployment account unavailable")
	}
	home, err := e.trustedTenantPath(req.Tenant)
	if err != nil {
		return "", fmt.Errorf("deployment home unavailable")
	}
	if exists, err := e.siteManifestExists(req.SiteID); err != nil {
		return "", err
	} else if exists {
		manifest, err := e.readSiteManifest(req.SiteID)
		if err != nil {
			return "", err
		}
		if manifest.WordPress {
			return "", fmt.Errorf("release deployments are unavailable for managed WordPress sites")
		}
	}
	if err := e.prepareSiteRoot(req.SiteID, req.UID); err != nil {
		return "", fmt.Errorf("deployment site unavailable")
	}
	prior, err := activeSitePublic(e.files, req.SiteID)
	if err != nil {
		return "", fmt.Errorf("active release unavailable")
	}
	previous, err := filepath.Rel(siteReleaseBase(req.SiteID), prior)
	if err != nil {
		return "", fmt.Errorf("invalid prior release")
	}
	previousNumber, ok := parseReleaseTarget(previous)
	if !ok {
		return "", fmt.Errorf("invalid prior release")
	}
	if req.ExpectedActive == nil || previousNumber != *req.ExpectedActive {
		return "", fmt.Errorf("active release does not match deployment metadata")
	}
	var size int64
	var gitCommit string
	var progress func(string)
	if action == ActionDeployRelease {
		artifact, _ := ctx.Value(deploymentArtifactKey{}).(deploymentArtifact)
		if artifact.commit == nil || artifact.progress == nil || (artifact.file == nil) != (req.Format == "git") || (req.Git != nil) != (req.Format == "git") {
			return "", fmt.Errorf("artifact upload required")
		}
		progress = artifact.progress
		if req.Build.Preset != "" && req.Build.Preset != "none" && !e.buildQuotaReady(ctx, req.AccountInput) {
			return "", fmt.Errorf("build requires an enforced tenant disk quota")
		}
		if req.Git != nil {
			progress("clone")
			artifact.file, gitCommit, err = e.fetchGitRelease(ctx, req.UID, *req.Git, req.Build)
			if err != nil {
				return "", fmt.Errorf("isolated Git fetch failed")
			}
			defer artifact.file.Close()
			req.Format = "tar.gz"
		}
		progress("extract")
		build := func() {
			if req.Build.Preset != "" && req.Build.Preset != "none" {
				progress("build")
			}
		}
		size, err = e.stageSiteRelease(ctx, req.SiteID, req.Number, req.UID, artifact.file, req.Format, deployarchive.Limits{
			CompressedBytes: DeploymentUploadLimit(), UncompressedBytes: 1 << 30, Entries: 20000, ExpansionRatio: 200,
		}, req.Build, build)
		if err != nil {
			return "", fmt.Errorf("artifact extraction or build failed")
		}
		if !artifact.commit() {
			_ = e.files.RemoveAll(filepath.Join(siteReleaseBase(req.SiteID), "releases", strconv.FormatInt(req.Number, 10)))
			return "", context.Canceled
		}
		// Commit and cancellation are serialized. Once activation starts,
		// recover service state even if the transport disconnects.
		activation, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Minute)
		defer cancel()
		ctx = activation
	}
	if err := e.activateSiteRelease(ctx, req.Tenant, home, req.SiteID, req.Number, progress); err != nil {
		return "", err
	}
	pruned := e.pruneSiteReleases(req.SiteID, req.Number, previousNumber, req.Keep)
	result, err := json.Marshal(map[string]any{"number": req.Number, "previous": previousNumber, "size": size, "pruned": pruned, "git_commit": gitCommit})
	return string(result), err
}

func DeploymentUploadLimit() int64 {
	const defaultLimit = 256 << 20
	raw := os.Getenv("HOSTKIT_DEPLOY_UPLOAD_BYTES")
	if raw == "" {
		return defaultLimit
	}
	limit, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || limit <= 0 || limit > 1<<30 {
		return 0
	}
	return limit
}

// Keep the previous release even when a rollback changes the numeric ordering.
func (e *Executor) pruneSiteReleases(siteID, active, previous int64, keep int) []int64 {
	parent := filepath.Join(siteReleaseBase(siteID), "releases")
	if trustedReleaseDirectory(e.files, parent) != nil {
		return nil
	}
	dir, err := e.files.Open(parent)
	if err != nil {
		return nil
	}
	defer dir.Close()
	entries, err := dir.ReadDir(-1)
	if err != nil {
		return nil
	}
	var historical []int64
	for _, entry := range entries {
		number, err := strconv.ParseInt(entry.Name(), 10, 64)
		if err == nil && number > 0 && strconv.FormatInt(number, 10) == entry.Name() &&
			number != active && number != previous && trustedReleaseDirectory(e.files, filepath.Join(parent, entry.Name())) == nil {
			historical = append(historical, number)
		}
	}
	slices.Sort(historical)
	if previous > 0 {
		keep--
	}
	var pruned []int64
	for _, number := range historical[:max(0, len(historical)-keep)] {
		if e.files.RemoveAll(filepath.Join(parent, strconv.FormatInt(number, 10))) == nil {
			pruned = append(pruned, number)
		}
	}
	return pruned
}

func (e *Executor) buildQuotaReady(ctx context.Context, account AccountInput) bool {
	if containerMode() {
		return e.tenantHasLoopImage(account.Tenant) && e.checkTenantVolume(ctx, account.Tenant) == nil
	}
	uid, err := account.uid()
	if err != nil || ensureClientDir(e.files) != nil {
		return false
	}
	marker, err := e.files.ReadFile(".hostkit/quota-uid")
	return err == nil && string(marker) == uid && e.checkQuotaMount(ctx) == "ok"
}
