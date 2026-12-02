package actions

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"gopkg.in/yaml.v3"
)

const siteWebRoot = "/srv/site"
const siteEdgeNetwork = "hostkit-edge"

type siteDeployment struct {
	Staging             bool                     `json:"staging,omitempty"`
	StagingAuthHash     string                   `json:"staging_auth_hash,omitempty"`
	WordPress           bool                     `json:"wordpress,omitempty"`
	PHPSettings         map[string]string        `json:"php_settings,omitempty"`
	ID                  int64                    `json:"id"`
	Runtime             string                   `json:"runtime"`
	Version             string                   `json:"version"`
	Domains             []string                 `json:"domains"`
	Routing             map[string]domainRouting `json:"routing"`
	Environment         map[string]string        `json:"environment,omitempty"`
	EnvironmentRevision string                   `json:"environment_revision,omitempty"`
	WithdrawRoutes      bool                     `json:"withdraw_routes,omitempty"`
}

type siteManifest struct {
	WordPress   bool                   `yaml:"x-hostkit-wordpress,omitempty"`
	PHPSettings map[string]string      `yaml:"x-hostkit-php-settings,omitempty"`
	Services    map[string]siteService `yaml:"services"`
	Networks    map[string]siteNetwork `yaml:"networks"`
}

type siteService struct {
	composeService `yaml:",inline"`
	Restart        string            `yaml:"restart"`
	Entrypoint     []string          `yaml:"entrypoint"`
	Networks       []string          `yaml:"networks,omitempty"`
	NetworkMode    string            `yaml:"network_mode,omitempty"`
	Volumes        []siteBind        `yaml:"volumes"`
	Labels         map[string]string `yaml:"labels,omitempty"`
	DependsOn      []string          `yaml:"depends_on,omitempty"`
	Environment    map[string]string `yaml:"environment,omitempty"`
	EnvFile        []siteEnvFile     `yaml:"env_file,omitempty"`
	PullPolicy     string            `yaml:"pull_policy,omitempty"`
	Init           bool              `yaml:"init,omitempty"`
	Healthcheck    *siteHealthcheck  `yaml:"healthcheck,omitempty"`
}

type siteEnvFile struct {
	Path   string `yaml:"path"`
	Format string `yaml:"format"`
}

type siteHealthcheck struct {
	Test        []string `yaml:"test"`
	Interval    string   `yaml:"interval"`
	Timeout     string   `yaml:"timeout"`
	Retries     int      `yaml:"retries"`
	StartPeriod string   `yaml:"start_period,omitempty"`
}

type siteBind struct {
	Type     string `yaml:"type"`
	Source   string `yaml:"source"`
	Target   string `yaml:"target"`
	ReadOnly bool   `yaml:"read_only"`
	Bind     struct {
		CreateHostPath bool   `yaml:"create_host_path"`
		Propagation    string `yaml:"propagation,omitempty"`
	} `yaml:"bind"`
}

type siteNetwork struct {
	Name     string `yaml:"name,omitempty"`
	External bool   `yaml:"external,omitempty"`
}

func readOnlySiteBind(source, target string) siteBind {
	return siteBind{Type: "bind", Source: "./" + filepath.ToSlash(source), Target: target, ReadOnly: true}
}

func renderSite(tenant string, site siteDeployment, uid string, cpu float64, memory, pids int) (siteManifest, map[string]string, error) {
	if err := validateLinuxUser(tenant); err != nil {
		return siteManifest{}, nil, err
	}
	if site.ID <= 0 || len(site.Domains) > 256 {
		return siteManifest{}, nil, fmt.Errorf("invalid site ID or domain count")
	}
	prefix := fmt.Sprintf("site-%d", site.ID)
	router := tenant + "-" + prefix
	hostnames := slices.Clone(site.Domains)
	slices.Sort(hostnames)
	hostnames = slices.Compact(hostnames)
	for _, host := range hostnames {
		if err := validateHostname(host); err != nil {
			return siteManifest{}, nil, err
		}
		if mailBackendName() == "docker-mailserver" && host == os.Getenv("HOSTKIT_WEBMAIL_HOST") {
			return siteManifest{}, nil, fmt.Errorf("hostname is reserved for webmail")
		}
	}
	bind := readOnlySiteBind(sitePublicPath(site.ID), siteWebRoot)
	web := siteService{
		composeService: limitedService(siteNginxImage, uid, cpu, memory, pids),
		Restart:        "unless-stopped",
		Networks:       []string{prefix + "-edge"}, Volumes: []siteBind{bind},
	}
	if site.WordPress || site.Staging {
		// WordPress is initialized with an HTTPS URL and secure cookies.
		forceHTTPS := true
		site.Routing = maps.Clone(site.Routing)
		if site.Routing == nil {
			site.Routing = make(map[string]domainRouting)
		}
		for _, host := range hostnames {
			routing := site.Routing[host]
			routing.ForceHTTPS = &forceHTTPS
			site.Routing[host] = routing
		}
	}
	if len(hostnames) > 0 {
		web.Labels = map[string]string{
			"hostkit.edge":           siteEdgeNetwork,
			"traefik.enable":         "true",
			"traefik.docker.network": siteNetworkName(tenant, site.ID, "edge"),
			"traefik.http.services." + router + ".loadbalancer.server.port": "8080",
		}
		if err := applyDomainRoutes(web.Labels, router, hostnames, site.Routing, site.Runtime == "node"); err != nil {
			return siteManifest{}, nil, err
		}
		if site.Staging {
			if err := applyStagingRoutes(web.Labels, router, site.StagingAuthHash); err != nil {
				return siteManifest{}, nil, err
			}
		}
	} else if len(site.Routing) > 0 {
		return siteManifest{}, nil, fmt.Errorf("routing without verified domains")
	}
	manifest := siteManifest{
		WordPress: site.WordPress,
		Services:  make(map[string]siteService, 2),
		Networks: map[string]siteNetwork{
			prefix + "-edge": {Name: siteNetworkName(tenant, site.ID, "edge"), External: true},
		},
	}
	config := make(map[string]string, 3)
	mountConfig := func(service *siteService, name, body string) string {
		// A changed config must change the Compose service definition so
		// Docker replaces the container and binds the new file.
		filename := fmt.Sprintf("%s-%x-%s", prefix, sha256.Sum256([]byte(body)), name)
		path := filepath.Join(".hostkit", filename)
		target := "/etc/hostkit/" + name
		config[path] = body
		service.Volumes = append(service.Volumes, readOnlySiteBind(path, target))
		return target
	}
	env, names, err := renderSiteEnv(site)
	if err != nil {
		return siteManifest{}, nil, err
	}
	setEnv := func(service *siteService) {
		if len(names) == 0 {
			return
		}
		service.EnvFile = []siteEnvFile{{Path: "./" + filepath.ToSlash(siteEnvPath(site.ID)), Format: "raw"}}
		if service.Labels == nil {
			service.Labels = make(map[string]string)
		}
		service.Labels["hostkit.environment-revision"] = site.EnvironmentRevision
		config[siteEnvPath(site.ID)] = env
	}
	index, phpHandler := "index.html", siteStaticHandler
	fallback := "=404"
	if site.WordPress && site.Runtime != "php" {
		return siteManifest{}, nil, fmt.Errorf("WordPress requires PHP")
	}
	switch site.Runtime {
	case "static":
		if site.Version != "" {
			return siteManifest{}, nil, fmt.Errorf("static runtime does not accept a version")
		}
	case "php":
		image, ok := sitePHPImages[site.Version]
		if !ok {
			return siteManifest{}, nil, fmt.Errorf("unsupported PHP version")
		}
		if err := validatePHP(site.PHPSettings, memory, pids); err != nil {
			return siteManifest{}, nil, err
		}
		manifest.PHPSettings = site.PHPSettings
		if site.PHPSettings["extensions"] != "" {
			image = extendedPHPImage(site.Version)
		}
		fpmName := prefix + "-fpm"
		fpm := siteService{
			composeService: limitedService(image, uid, cpu, memory, pids),
			Restart:        "unless-stopped",
			Networks:       []string{prefix + "-db"}, Volumes: []siteBind{bind},
		}
		if site.PHPSettings["extensions"] != "" {
			fpm.PullPolicy = "never"
		}
		socket := readOnlySiteBind(siteSocketPath(site.ID), "/run/hostkit-fpm")
		web.Volumes = append(web.Volumes, socket)
		socket.ReadOnly = false
		fpm.Volumes = append(fpm.Volumes, socket)
		iniContent, poolConfig, post, timeout := renderPHP(site.PHPSettings, memory)
		ini := mountConfig(&fpm, "php.ini", iniContent)
		if post > 10 {
			web.Tmpfs = []string{fmt.Sprintf("/tmp:rw,noexec,nosuid,nodev,mode=1777,size=%dm", max(64, post+16))}
			fpm.Tmpfs = []string{fmt.Sprintf("/tmp:rw,noexec,nosuid,nodev,mode=1777,size=%dm", max(64, post+16))}
		}
		for _, name := range names {
			poolConfig += fmt.Sprintf("env[%s] = $%s\n", name, name)
		}
		pool := mountConfig(&fpm, "fpm.conf", poolConfig)
		setEnv(&fpm)
		fpm.Environment = map[string]string{"PHP_INI_SCAN_DIR": ""}
		fpm.Entrypoint = []string{"php-fpm", "-F", "-c", ini, "-y", pool}
		fpm.Healthcheck = &siteHealthcheck{
			Test:     []string{"CMD", "php", "-n", "-r", `exit(@stream_socket_client("unix:///run/hostkit-fpm/site.sock") === false ? 1 : 0);`},
			Interval: "2s", Timeout: "2s", Retries: 10,
		}
		if site.WordPress {
			uploads := readOnlySiteBind(wordpressUploadsPath(site.ID), wordpressUploadsTarget)
			web.Volumes = append(web.Volumes, uploads)
			uploads.ReadOnly = false
			fpm.Volumes = append(fpm.Volumes, uploads)
		}
		manifest.Services[fpmName] = fpm
		web.DependsOn = []string{fpmName}
		index, phpHandler = "index.php index.html", fmt.Sprintf(sitePHPHandler, post, timeout+5)
		if site.WordPress {
			fallback = "/index.php?$args"
			phpHandler = wordpressNginxRules + phpHandler
			phpHandler = strings.Replace(phpHandler, "fastcgi_param HTTP_PROXY", "fastcgi_param HTTPS on;\n            fastcgi_param HTTP_PROXY", 1)
		}
	case "node":
		if site.Version != "22" {
			return siteManifest{}, nil, fmt.Errorf("unsupported Node version")
		}
		web.Image = siteNodeImage
		web.Networks = append(web.Networks, prefix+"-db")
		web.Entrypoint = []string{"node", mountConfig(&web, "bootstrap.js", siteNodeBootstrap)}
		if web.Labels[nodeRedirectPortLabel(router)] != "" {
			type nodeRedirect struct {
				Host string `json:"host"`
				domainRedirect
			}
			var redirects []nodeRedirect
			for _, host := range hostnames {
				for _, redirect := range site.Routing[host].Redirects {
					redirects = append(redirects, nodeRedirect{Host: host, domainRedirect: redirect})
				}
			}
			data, err := json.Marshal(redirects)
			if err != nil {
				return siteManifest{}, nil, err
			}
			path := mountConfig(&web, "redirects.json", string(data))
			web.Entrypoint = append(web.Entrypoint, path)
		}
		setEnv(&web)
		web.Init = true
		web.Environment = map[string]string{
			"PORT": "8080", "HOST": "0.0.0.0", "HOME": "/tmp", "NODE_ENV": "production",
		}
		// npm may need to execute locally installed binaries. Keep the
		// application scratch mount writable with nodev/nosuid.
		web.Tmpfs = append(web.Tmpfs, "/app:rw,nosuid,nodev,mode=0700,uid="+uid+",gid="+uid+",size=256m")
		web.Healthcheck = &siteHealthcheck{
			Test:     []string{"CMD", "node", "-e", siteNodeHealth},
			Interval: "3s", Timeout: "2s", Retries: 5, StartPeriod: "75s",
		}
	default:
		return siteManifest{}, nil, fmt.Errorf("unsupported site runtime")
	}
	if site.Runtime == "php" || site.Runtime == "node" {
		manifest.Networks[prefix+"-db"] = siteNetwork{Name: siteNetworkName(tenant, site.ID, "db"), External: true}
	}
	if site.Runtime != "node" {
		maps, handler := nginxSiteRedirects(hostnames, site.Routing)
		nginxConfig := fmt.Sprintf(siteNginxConfig, maps, index, handler, fallback, phpHandler)
		web.Entrypoint = []string{"nginx", "-g", "daemon off;", "-c", mountConfig(&web, "nginx.conf", nginxConfig)}
	}
	if site.Runtime == "static" {
		setEnv(&web)
	}
	manifest.Services[prefix+"-web"] = web
	return manifest, config, nil
}

func sitePublicPath(id int64) string {
	return filepath.Join("sites", strconv.FormatInt(id, 10), "public")
}

func (e *Executor) prepareSiteRoot(id, uid int64) error {
	public := sitePublicPath(id)
	// Docker resolves bind sources outside os.Root. Only root-controlled
	// parents may hold the directory entry Docker opens.
	for _, dir := range []string{"sites", filepath.Dir(public)} {
		if err := e.files.Mkdir(dir, 0755); err != nil && !os.IsExist(err) {
			return err
		}
		info, err := e.files.Lstat(dir)
		if err != nil {
			return err
		}
		if !info.IsDir() || !trustedOwner(info) {
			return fmt.Errorf("invalid agent-controlled site directory: %s", dir)
		}
		if err := e.files.Chmod(dir, 0755); err != nil {
			return err
		}
	}
	if err := e.files.Mkdir(public, 0750); err != nil && !os.IsExist(err) {
		return err
	}
	info, err := e.files.Lstat(public)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return fmt.Errorf("site webroot must be a real directory")
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return fmt.Errorf("cannot determine site webroot ownership")
	}
	if stat.Uid == uint32(uid) && stat.Gid == uint32(uid) {
		return nil
	}
	if !trustedOwner(info) {
		return fmt.Errorf("site webroot belongs to a different user")
	}
	if err := e.files.Chmod(public, 0750); err != nil {
		return err
	}
	return e.host.chown(e.files, public, int(uid), int(uid))
}

func (e *Executor) siteComposeFiles(policy []byte, req containerInput) ([]string, error) {
	if len(req.Sites) == 0 {
		return []string{"compose.yml"}, nil
	}
	if len(req.Sites) > 256 {
		return nil, fmt.Errorf("too many sites in tenant project")
	}
	uid, err := req.uid()
	if err != nil {
		return nil, err
	}
	var defaults composeManifest
	if err := yaml.Unmarshal(policy, &defaults); err != nil {
		return nil, err
	}
	cpu, memory, pids := req.CPU, req.Memory, req.PIDs
	for _, service := range defaults.Services {
		var mb int
		if _, err := fmt.Sscanf(service.Memory, "%dm", &mb); err != nil {
			return nil, err
		}
		cpu, memory, pids = min(cpu, service.CPU), min(memory, mb), min(pids, service.PIDs)
	}
	if req.allocated != nil {
		cpu = min(cpu, req.allocated.cpu)
		memory = min(memory, req.allocated.memory)
		pids = min(pids, req.allocated.pids)
	}
	sites := slices.Clone(req.Sites)
	slices.SortFunc(sites, func(a, b siteDeployment) int { return cmp.Compare(a.ID, b.ID) })
	type renderedSite struct {
		manifest siteManifest
		config   map[string]string
	}
	rendered := make([]renderedSite, 0, len(sites))
	useSharedMount := e.tenantHasLoopImage(req.Tenant)
	for i, site := range sites {
		if i > 0 && sites[i-1].ID == site.ID {
			return nil, fmt.Errorf("duplicate tenant site ID")
		}
		if req.adjustPHPBudget && site.Runtime == "php" {
			site.PHPSettings = phpSettingsForBudget(site.PHPSettings, memory, pids)
		}
		manifest, config, err := renderSite(req.Tenant, site, uid, cpu, memory, pids)
		if err != nil {
			return nil, err
		}
		if useSharedMount {
			for name, service := range manifest.Services {
				for i := range service.Volumes {
					service.Volumes[i].Bind.Propagation = "rslave"
				}
				manifest.Services[name] = service
			}
		}
		rendered = append(rendered, renderedSite{manifest, config})
	}
	files := make([]string, 0, len(sites))
	for i, site := range sites {
		if err := e.prepareSiteRoot(site.ID, req.UID); err != nil {
			return nil, err
		}
		if site.WordPress {
			if err := e.prepareWordPressUploads(site.ID, req.UID); err != nil {
				return nil, err
			}
		}
		if site.Runtime == "php" {
			if err := e.prepareSiteSocket(site.ID, req.UID); err != nil {
				return nil, err
			}
		}
		for path, content := range rendered[i].config {
			mode := os.FileMode(0644)
			if path == siteEnvPath(site.ID) {
				mode = 0600
			}
			if err := atomicWrite(e.files, path, []byte(content), mode); err != nil {
				return nil, err
			}
			if path == siteEnvPath(site.ID) {
				if err := e.host.chown(e.files, path, int(req.UID), int(req.UID)); err != nil {
					return nil, err
				}
			}
		}
		public, err := activeSitePublic(e.files, site.ID)
		if err != nil {
			return nil, err
		}
		if site.WordPress {
			if public != sitePublicPath(site.ID) {
				return nil, fmt.Errorf("WordPress requires active release zero")
			}
			for _, rel := range []string{"wp-content", "wp-content/uploads"} {
				info, err := e.files.Lstat(filepath.Join(public, rel))
				if err != nil || !info.IsDir() {
					return nil, fmt.Errorf("invalid WordPress uploads mount target")
				}
			}
		}
		bindSitePublic(&rendered[i].manifest, public)
		if site.Runtime == "php" && (len(site.PHPSettings) > 0 || req.validatePHP) {
			ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
			home, err := e.trustedTenantPath(req.Tenant)
			if err == nil {
				err = e.checkPHPConfig(ctx, home, rendered[i].manifest.Services[fmt.Sprintf("site-%d-fpm", site.ID)], rendered[i].manifest.PHPSettings["extensions"])
			}
			cancel()
			if err != nil {
				return nil, err
			}
		}
		content, err := yaml.Marshal(rendered[i].manifest)
		if err != nil {
			return nil, err
		}
		path := siteManifestPath(site.ID)
		if err := atomicWrite(e.files, path, content, 0600); err != nil {
			return nil, err
		}
		if _, keep := rendered[i].config[siteEnvPath(site.ID)]; !keep {
			if err := e.files.Remove(siteEnvPath(site.ID)); err != nil && !os.IsNotExist(err) {
				return nil, err
			}
		}
		files = append(files, path)
	}
	return files, nil
}

func siteSocketPath(id int64) string {
	return filepath.Join(".hostkit", fmt.Sprintf("site-%d.socket", id))
}

func (e *Executor) prepareSiteSocket(id, uid int64) error {
	path := siteSocketPath(id)
	if err := e.files.Mkdir(path, 0700); err != nil && !os.IsExist(err) {
		return err
	}
	info, err := e.files.Lstat(path)
	if err != nil {
		return err
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !info.IsDir() || !ok || info.Mode().Perm() != 0700 {
		return fmt.Errorf("invalid FastCGI socket directory")
	}
	if stat.Uid == uint32(uid) && stat.Gid == uint32(uid) {
		return nil
	}
	if !trustedOwner(info) {
		return fmt.Errorf("FastCGI socket directory belongs to a different user")
	}
	return e.host.chown(e.files, path, int(uid), int(uid))
}
