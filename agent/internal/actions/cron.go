package actions

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"gopkg.in/yaml.v3"
)

const cronOutputLimit = 64 << 10
const cronService = "hostkit-cron"

// The tenant command is read literally from stdin. The host never interprets
// it, and neither Docker configuration nor the host command line contains it.
const cronEntrypoint = `cd /srv/site && IFS= read -r job && exec timeout -s KILL "$1" /bin/sh -c "$job" </dev/null 2>&1`

// The operation lock serializes filesystem and Docker changes. This tracker
// lets deletion cancel a run before trying to acquire that lock.
type cronRuns struct {
	mu      sync.Mutex
	tenants map[string]*cronActivity
}

type cronActivity struct {
	cancel    context.CancelFunc
	deletions int
}

func (r *cronRuns) activity(tenant string) *cronActivity {
	a := r.tenants[tenant]
	if a == nil {
		a = &cronActivity{}
		r.tenants[tenant] = a
	}
	return a
}

func (r *cronRuns) suspend(tenant string) func() {
	r.mu.Lock()
	a := r.activity(tenant)
	a.deletions++
	if a.cancel != nil {
		a.cancel()
	}
	r.mu.Unlock()
	return func() {
		r.mu.Lock()
		defer r.mu.Unlock()
		a.deletions--
		if a.deletions == 0 && a.cancel == nil {
			delete(r.tenants, tenant)
		}
	}
}

func (r *cronRuns) start(ctx context.Context, tenant string) (context.Context, func(), error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	a := r.activity(tenant)
	if a.deletions != 0 || a.cancel != nil {
		return nil, nil, fmt.Errorf("tenant operation in progress")
	}
	ctx, cancel := context.WithCancel(ctx)
	a.cancel = cancel
	return ctx, func() {
		cancel()
		r.mu.Lock()
		defer r.mu.Unlock()
		a.cancel = nil
		if a.deletions == 0 {
			delete(r.tenants, tenant)
		}
	}, nil
}

type cronInput struct {
	siteCommandInput
	Command     string `json:"command"`
	Timeout     int    `json:"timeout_seconds"`
	TotalCPU    int    `json:"total_cpu_cores"`
	TotalMemory int    `json:"total_memory_mb"`
	TotalPIDs   int    `json:"total_pids"`
	Slots       int    `json:"runtime_slots"`
}

type cronContainer struct {
	runtimeContainer
	Image  string
	Config struct {
		User   string
		Env    []string
		Labels map[string]string
	}
}

func (e *Executor) cronContainer(ctx context.Context, home, tenant, service string, oneOff bool) (cronContainer, error) {
	var container cronContainer
	raw, err := e.listContainers(ctx, tenant, home, "--all", "--no-trunc", "--quiet",
		"--filter", "label=com.docker.compose.service="+service)
	if err != nil {
		return container, err
	}
	ids := strings.Fields(string(raw))
	if len(ids) == 0 {
		return container, nil
	}
	if len(ids) != 1 || !dockerContainerID.MatchString(ids[0]) {
		return container, fmt.Errorf("unexpected cron container identity")
	}
	raw, err = e.host.run(ctx, "", nil, nil, "docker", "container", "inspect", "--", ids[0])
	var items []cronContainer
	if err != nil || json.Unmarshal(raw, &items) != nil || len(items) != 1 {
		return container, fmt.Errorf("cannot inspect cron container")
	}
	container = items[0]
	labels := container.Config.Labels
	if container.ID != ids[0] || labels["com.docker.compose.project"] != composeProject(tenant) ||
		labels["com.docker.compose.project.working_dir"] != home || labels["com.docker.compose.service"] != service ||
		!strings.EqualFold(labels["com.docker.compose.oneoff"], strconv.FormatBool(oneOff)) {
		return cronContainer{}, fmt.Errorf("%w: container ownership mismatch", ErrScope)
	}
	return container, nil
}

func (e *Executor) removeCronContainer(ctx context.Context, home, tenant string) error {
	container, err := e.cronContainer(ctx, home, tenant, cronService, true)
	if err != nil || container.ID == "" {
		return err
	}
	_, err = e.host.run(ctx, "", nil, nil, "docker", "container", "rm", "--force", "--", container.ID)
	return err
}

func (e *Executor) runCron(ctx context.Context, payload json.RawMessage) (string, error) {
	var req cronInput
	if json.Unmarshal(payload, &req) != nil || req.SiteID <= 0 || req.Timeout < 1 || req.Timeout > 3600 ||
		len(req.Command) > 8192 || strings.TrimSpace(req.Command) == "" || strings.ContainsAny(req.Command, "\x00\r\n") {
		return "", fmt.Errorf("invalid cron request")
	}
	home, err := e.trustedTenantPath(req.Tenant)
	if err != nil {
		return "", err
	}
	preflight, stop := context.WithTimeout(ctx, 20*time.Second)
	defer stop()
	if err := e.requireAccount(preflight, req.AccountInput); err != nil {
		return "", err
	}
	if err := e.checkComposeProject(preflight, composeProject(req.Tenant), home); err != nil {
		return "", err
	}
	exists, err := e.siteManifestExists(req.SiteID)
	if err != nil || !exists {
		return "", fmt.Errorf("cron site has no trusted manifest")
	}
	if _, err := e.files.Lstat(siteStopPath(req.SiteID)); !os.IsNotExist(err) {
		return "", fmt.Errorf("cron site is stopped")
	}
	manifest, err := e.readSiteManifest(req.SiteID)
	if err != nil {
		return "", err
	}
	deployment := siteDeployment{ID: req.SiteID}
	if err := deployment.useDeployedRuntime(manifest); err != nil {
		return "", err
	}
	sourceName := fmt.Sprintf("site-%d-web", req.SiteID)
	switch deployment.Runtime {
	case "php":
		sourceName = fmt.Sprintf("site-%d-fpm", req.SiteID)
	case "node":
	default:
		return "", fmt.Errorf("cron requires a PHP or Node runtime")
	}
	source := manifest.Services[sourceName]
	uid, err := req.uid()
	if err != nil {
		return "", err
	}
	container, err := e.cronContainer(preflight, home, req.Tenant, sourceName, false)
	if err != nil {
		return "", err
	}
	if !container.State.Running || container.Config.User != uid+":"+uid ||
		!dockerContainerID.MatchString(strings.TrimPrefix(container.Image, "sha256:")) || !strings.HasPrefix(container.Image, "sha256:") {
		return "", fmt.Errorf("cron requires a running tenant site container")
	}
	if err := e.removeCronContainer(preflight, home, req.Tenant); err != nil {
		return "", fmt.Errorf("could not clean up the previous cron container")
	}
	budget := containerInput{AccountInput: req.AccountInput, TotalCPU: req.TotalCPU,
		TotalMemory: req.TotalMemory, TotalPIDs: req.TotalPIDs, RuntimeSlots: req.Slots, RuntimeServices: 1}
	share, _, err := e.allocateRuntime(preflight, home, budget, map[string]bool{cronService: true}, nil, 0)
	if err != nil {
		return "", err
	}
	network := fmt.Sprintf("site-%d-db", req.SiteID)
	networkConfig := manifest.Networks[network]
	if networkConfig.Name != siteNetworkName(req.Tenant, req.SiteID, "db") || !networkConfig.External {
		return "", fmt.Errorf("invalid cron site network")
	}
	bridge, err := e.inspectSiteBridge(preflight, networkConfig.Name, true)
	if err != nil || bridge.ID == "" {
		return "", fmt.Errorf("cron site database network is unavailable")
	}
	var webroot siteBind
	for _, volume := range source.Volumes {
		if volume.Target != siteWebRoot {
			continue
		}
		bind := filepath.Clean(volume.Source)
		rel, err := filepath.Rel(siteReleaseBase(req.SiteID), bind)
		number, valid := parseReleaseTarget(rel)
		expected := readOnlySiteBind(bind, siteWebRoot)
		expectedRslave := expected
		expectedRslave.Bind.Propagation = "rslave"
		if err != nil || !valid || (volume != expected && volume != expectedRslave) || webroot.Source != "" {
			return "", fmt.Errorf("invalid cron webroot")
		}
		for _, path := range []string{"sites", siteReleaseBase(req.SiteID)} {
			if err := trustedReleaseDirectory(e.files, path); err != nil {
				return "", err
			}
		}
		if _, err := checkedSitePublic(e.files, req.SiteID, number); err != nil {
			return "", err
		}
		webroot = volume
	}
	if webroot.Source == "" {
		return "", fmt.Errorf("missing cron webroot")
	}
	secrets := []string{}
	for _, setting := range container.Config.Env {
		_, value, _ := strings.Cut(setting, "=")
		if value != "" {
			secrets = append(secrets, value)
		}
	}
	if len(source.EnvFile) > 0 {
		path := siteEnvPath(req.SiteID)
		if !slices.Equal(source.EnvFile, []siteEnvFile{{Path: "./" + filepath.ToSlash(path), Format: "raw"}}) {
			return "", fmt.Errorf("invalid cron env file")
		}
		info, err := e.files.Lstat(path)
		if err != nil || !info.Mode().IsRegular() || !trustedOwner(info) || info.Mode().Perm() != 0600 {
			return "", fmt.Errorf("untrusted cron env file")
		}
		raw, err := e.files.ReadFile(path)
		if err != nil {
			return "", fmt.Errorf("could not read cron environment")
		}
		for line := range strings.SplitSeq(string(raw), "\n") {
			_, value, _ := strings.Cut(line, "=")
			if value != "" {
				secrets = append(secrets, value)
			}
		}
	}
	for _, value := range source.Environment {
		if value != "" {
			secrets = append(secrets, value)
		}
	}
	service := siteService{
		composeService: limitedService(container.Image, uid, share.cpu, share.memory, share.pids),
		Restart:        "no", Init: true, Labels: map[string]string{"traefik.enable": "false"}, Networks: []string{network}, Volumes: []siteBind{webroot},
		Environment: source.Environment, EnvFile: source.EnvFile,
		Entrypoint: []string{"/bin/sh", "-c", cronEntrypoint, "hostkit-cron", strconv.Itoa(req.Timeout)},
	}
	service.Logging = composeLogging{Driver: "none"}
	// Compose interprets dollar signs in YAML scalar values.
	service.Entrypoint[2] = strings.ReplaceAll(service.Entrypoint[2], "$", "$$")
	data, err := yaml.Marshal(siteManifest{Services: map[string]siteService{cronService: service},
		Networks: map[string]siteNetwork{network: manifest.Networks[network]}})
	if err != nil {
		return "", err
	}
	const manifestPath = ".hostkit/cron-run.yml"
	if err := atomicWrite(e.files, manifestPath, data, 0600); err != nil {
		return "", err
	}
	defer e.files.Remove(manifestPath)
	stop()

	run, cancel := context.WithTimeout(ctx, time.Duration(req.Timeout)*time.Second+5*time.Second)
	defer cancel()
	var output cronOutput
	err = e.host.runStream(run, strings.NewReader(req.Command+"\n"), &output, "docker", "compose",
		"--project-name", composeProject(req.Tenant), "--env-file", os.DevNull,
		"--project-directory", home, "-f", filepath.Join(home, manifestPath),
		"run", "--no-deps", "--pull", "never", "-T", "--", cronService)
	cleanup, done := context.WithTimeout(context.WithoutCancel(ctx), 20*time.Second)
	defer done()
	if err := e.removeCronContainer(cleanup, home, req.Tenant); err != nil {
		return "", fmt.Errorf("cron container cleanup failed")
	}
	status, code := "succeeded", 0
	var commandErr commandError
	switch {
	case run.Err() != nil || exited(err, 137):
		status, code = "timed_out", 137
	case errors.As(err, &commandErr) && commandErr.code >= 0:
		status, code = "failed", commandErr.code
	case err != nil:
		return "", fmt.Errorf("cron container failed to start")
	}
	raw, err := json.Marshal(struct {
		Status   string `json:"status"`
		ExitCode int    `json:"exit_code"`
		Output   string `json:"output"`
	}{status, code, output.mask(secrets)})
	return string(raw), err
}

type cronOutput struct {
	text strings.Builder
	cut  bool
}

func (o *cronOutput) Write(p []byte) (int, error) {
	n := min(len(p), cronOutputLimit-o.text.Len())
	o.text.Write(p[:n])
	o.cut = o.cut || n < len(p)
	return len(p), nil
}

func (o *cronOutput) mask(secrets []string) string {
	slices.SortFunc(secrets, func(a, b string) int { return cmp.Compare(len(b), len(a)) })
	raw := o.text.String()
	if o.cut {
		trim := 0
		for _, secret := range secrets {
			for n := min(len(secret)-1, len(raw)); n > trim; n-- {
				if strings.HasSuffix(raw, secret[:n]) {
					trim = n
					break
				}
			}
		}
		raw = raw[:len(raw)-trim]
	}
	replacements := make([]string, 0, 2*len(secrets))
	for _, secret := range secrets {
		replacements = append(replacements, secret, "[REDACTED]")
	}
	raw = strings.ToValidUTF8(strings.NewReplacer(replacements...).Replace(raw), "")
	raw = strings.ReplaceAll(raw, "\x00", "")
	if len(raw) > cronOutputLimit {
		raw = raw[:cronOutputLimit]
		for !utf8.ValidString(raw) {
			raw = raw[:len(raw)-1]
		}
	}
	return raw
}
