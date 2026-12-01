package actions

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"
)

func TestDockerSiteNetworkIsolation(t *testing.T) {
	if os.Getenv("HOSTKIT_DOCKER_NETWORK_SMOKE") != "1" {
		t.Skip("set HOSTKIT_DOCKER_NETWORK_SMOKE=1 to use a local Docker daemon")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Minute)
	defer cancel()
	run := func(ctx context.Context, dir string, _ io.Reader, _ []string, name string, args ...string) ([]byte, error) {
		cmd := exec.CommandContext(ctx, name, args...)
		cmd.Dir = dir
		raw, err := cmd.CombinedOutput()
		if err != nil {
			return nil, fmt.Errorf("%s %v: %w: %s", name, args, err, raw)
		}
		return raw, nil
	}
	docker := func(args ...string) string {
		t.Helper()
		out, err := run(ctx, "", nil, nil, "docker", args...)
		if err != nil {
			t.Fatal(err)
		}
		return strings.TrimSpace(string(out))
	}
	cleanup := func(args ...string) {
		t.Helper()
		t.Cleanup(func() {
			cleanupContext, stop := context.WithTimeout(context.Background(), 25*time.Second)
			defer stop()
			if _, err := run(cleanupContext, "", nil, nil, "docker", args...); err != nil {
				t.Error(err)
			}
		})
	}

	suffix := fmt.Sprintf("%x", time.Now().UnixNano())
	edge, mysql, pg := "smoke-edge-"+suffix, "smoke-mysql-"+suffix, "smoke-pg-"+suffix
	t.Setenv("HOSTKIT_SITE_TRAEFIK_CONTAINER", edge)
	t.Setenv("HOSTKIT_SITE_MYSQL_CONTAINER", mysql)
	t.Setenv("HOSTKIT_SITE_PG_CONTAINER", pg)
	base := "smoke-base-" + suffix
	docker("network", "create", "--", base)
	cleanup("network", "rm", "--", base)
	dynamicConfig, err := filepath.Abs("../../../deploy/traefik/dynamic.yml")
	if err != nil {
		t.Fatal(err)
	}
	proxyConfig, err := filepath.Abs("../../../deploy/traefik/docker-api.cfg")
	if err != nil {
		t.Fatal(err)
	}
	proxy := "smoke-proxy-" + suffix
	docker("run", "-d", "--name", proxy, "--network", base, "--network-alias", "docker-api",
		"--user", "0:0", "-v", "/var/run/docker.sock:/var/run/docker.sock:ro",
		"-v", proxyConfig+":/usr/local/etc/haproxy/haproxy.cfg:ro", "haproxy:3.2-alpine",
		"haproxy", "-W", "-db", "-f", "/usr/local/etc/haproxy/haproxy.cfg")
	cleanup("rm", "-f", "--", proxy)
	docker("run", "-d", "--name", edge, "--network", base, "-p", "127.0.0.1::80",
		"-v", dynamicConfig+":/etc/traefik/dynamic.yml:ro", "traefik:v3.6",
		"--providers.file.filename=/etc/traefik/dynamic.yml",
		"--entrypoints.web.address=:80", "--entrypoints.websecure.address=:443",
		"--providers.docker=true", "--providers.docker.endpoint=tcp://docker-api:2375", "--providers.docker.exposedbydefault=false",
		"--providers.docker.network=hostkit-edge", "--providers.docker.constraints=Label(`hostkit.edge`, `hostkit-edge`)")
	cleanup("rm", "-f", "--", edge)
	t.Setenv("MYSQL_ALLOW_EMPTY_PASSWORD", "yes")
	t.Setenv("MYSQL_ROOT_HOST", "%")
	docker("run", "-d", "--name", mysql, "--network", base, "--env", "MYSQL_ALLOW_EMPTY_PASSWORD", "--env", "MYSQL_ROOT_HOST", "mysql:8.4")
	cleanup("rm", "-fv", "--", mysql)
	t.Setenv("POSTGRES_HOST_AUTH_METHOD", "trust")
	docker("run", "-d", "--name", pg, "--network", base, "--env", "POSTGRES_HOST_AUTH_METHOD", "postgres:16")
	cleanup("rm", "-fv", "--", pg)

	e := &Executor{host: fakeHost(run)}
	deploy := func(id int64, runtime, version, hostname, content string) (tenant string, container string) {
		t.Helper()
		tenant = fmt.Sprintf("t%016x", time.Now().UnixNano())
		dir := t.TempDir()
		forceHTTPS := false
		site := siteDeployment{ID: id, Runtime: runtime, Version: version, Domains: []string{hostname}, Routing: map[string]domainRouting{
			hostname: {ForceHTTPS: &forceHTTPS},
		}}
		manifest, configs, err := renderSite(tenant, site, "20000", 1, 192, 64)
		if err != nil {
			t.Fatal(err)
		}
		write := func(path, data string) {
			t.Helper()
			path = filepath.Join(dir, path)
			if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte(data), 0644); err != nil {
				t.Fatal(err)
			}
		}
		for path, data := range configs {
			write(path, data)
		}
		if runtime == "php" {
			write(filepath.Join(sitePublicPath(id), "index.php"), content)
			// Docker Desktop's bind filesystem maps the host owner. The test uses
			// a disposable writable bind while production uses a 0700 socket dir.
			path := filepath.Join(dir, siteSocketPath(id))
			if err := os.Mkdir(path, 0777); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(path, 0777); err != nil {
				t.Fatal(err)
			}
		} else {
			write(filepath.Join(sitePublicPath(id), "package.json"), `{"name":"smoke","version":"1.0.0","scripts":{"start":"node index.js"}}`)
			write(filepath.Join(sitePublicPath(id), "package-lock.json"), `{"name":"smoke","version":"1.0.0","lockfileVersion":3,"packages":{"":{"name":"smoke","version":"1.0.0"}}}`)
			write(filepath.Join(sitePublicPath(id), "index.js"), content)
		}
		data, err := yaml.Marshal(manifest)
		if err != nil {
			t.Fatal(err)
		}
		write(siteManifestPath(id), string(data))
		t.Cleanup(func() {
			cleanupContext, stop := context.WithTimeout(context.Background(), 25*time.Second)
			defer stop()
			if err := e.removeSiteNetworks(cleanupContext, tenant, id); err != nil {
				t.Error(err)
			}
		})
		if err := e.ensureSiteNetworks(ctx, tenant, site); err != nil {
			t.Fatal(err)
		}
		compose := siteComposeArgs(tenant, dir, id)
		compose[6] = filepath.Join(dir, siteManifestPath(id))
		cleanup(append(append([]string{}, compose...), "down")...)
		docker(append(append([]string{}, compose...), "up", "-d", "--wait", "--wait-timeout", "100")...)
		container = docker(append(compose, "ps", "-q", "--", fmt.Sprintf("site-%d-web", id))...)
		return tenant, container
	}

	tenantA, node := deploy(1, "node", "22", "one.example.test", `require("node:http").createServer((_, res) => res.end("tenant A")).listen(8080, "0.0.0.0");`)
	tenantB, web := deploy(2, "php", "8.4", "two.example.test", `<?php echo "tenant B";`)
	fpm := docker("ps", "-q", "--filter", "label=com.docker.compose.project="+tenantB,
		"--filter", "label=com.docker.compose.service=site-2-fpm")

	wait := func(description string, check func() bool) {
		t.Helper()
		deadline := time.Now().Add(30 * time.Second)
		for time.Now().Before(deadline) {
			if check() {
				return
			}
			time.Sleep(300 * time.Millisecond)
		}
		t.Fatalf("timed out waiting for %s", description)
	}
	port := docker("port", edge, "80/tcp")
	for hostname, expected := range map[string]string{"one.example.test": "tenant A", "two.example.test": "tenant B"} {
		wait(hostname+" through Traefik", func() bool {
			req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+port+"/", nil)
			if err != nil {
				t.Fatal(err)
			}
			req.Host = hostname
			resp, err := (&http.Client{Timeout: 2 * time.Second}).Do(req)
			if err != nil {
				return false
			}
			defer resp.Body.Close()
			raw, err := io.ReadAll(resp.Body)
			return err == nil && resp.StatusCode == 200 && string(raw) == expected
		})
	}

	// Prove the DB bridge drops a real listener and separately prove FastCGI
	// has no TCP listener even from its own container.
	docker("exec", "-d", fpm, "php", "-S", "0.0.0.0:19000", "-t", "/srv/site")
	phpDial := `$socket = @fsockopen($argv[1], (int)$argv[2], $errno, $err, 2); exit($socket ? 0 : 1);`
	wait("tenant B control listener", func() bool {
		_, err := run(ctx, "", nil, nil, "docker", "exec", fpm, "php", "-r", phpDial, "127.0.0.1", "19000")
		return err == nil
	})
	nodeDial := `const s = require("node:net").connect(+process.argv[2], process.argv[1]); s.setTimeout(2000); s.on("connect", () => process.exit(0)); s.on("timeout", () => process.exit(23)); s.on("error", () => process.exit(23));`
	ip := func(container, network string) string {
		t.Helper()
		addr := docker("inspect", "--format", fmt.Sprintf("{{(index .NetworkSettings.Networks %q).IPAddress}}", network), "--", container)
		if addr == "" {
			t.Fatal("container did not join " + network)
		}
		return addr
	}
	fpmIP, webIP := ip(fpm, siteNetworkName(tenantB, 2, "db")), ip(web, siteNetworkName(tenantB, 2, "edge"))
	for _, target := range [][2]string{{fpmIP, "9000"}, {fpmIP, "19000"}, {webIP, "8080"}} {
		out, err := run(ctx, "", nil, nil, "docker", "exec", node, "node", "-e", nodeDial, target[0], target[1])
		if exitCodeFromDocker(err) != 23 {
			t.Fatalf("tenant A dial of %v = %s, %v", target, out, err)
		}
	}
	if _, err := run(ctx, "", nil, nil, "docker", "exec", fpm, "php", "-r", phpDial, "127.0.0.1", "9000"); exitCodeFromDocker(err) != 1 {
		t.Fatalf("FPM TCP probe returned %v", err)
	}

	for _, target := range [][2]string{{"mysql", "3306"}, {"customer-postgres", "5432"}} {
		wait("tenant A to "+target[0], func() bool {
			_, err := run(ctx, "", nil, nil, "docker", "exec", node, "node", "-e", nodeDial, target[0], target[1])
			return err == nil
		})
		wait("tenant B to "+target[0], func() bool {
			_, err := run(ctx, "", nil, nil, "docker", "exec", fpm, "php", "-r", phpDial, target[0], target[1])
			return err == nil
		})
	}
	for _, network := range []string{siteNetworkName(tenantA, 1, "db"), siteNetworkName(tenantB, 2, "db")} {
		if got := docker("run", "--rm", "--network", network, "postgres:16", "psql", "-h", "customer-postgres", "-U", "postgres", "-Atc", "SELECT 1"); got != "1" {
			t.Fatal(got)
		}
		if got := docker("run", "--rm", "--network", network, "mysql:8.4", "mysql", "--host=mysql", "--user=root", "-Nse", "SELECT 1"); got != "1" {
			t.Fatal(got)
		}
	}
}

func exitCodeFromDocker(err error) int {
	var process *exec.ExitError
	if errors.As(err, &process) {
		return process.ExitCode()
	}
	return -1
}
