package actions

import (
	"context"
	"encoding/json"
	"fmt"
	"hash/fnv"
	"net/netip"
	"regexp"
	"slices"
	"strings"
)

const siteNetworkOwner = "com.hostkit.site-network"

var dockerContainerName = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,127}$`)
var siteDBPool = netip.MustParsePrefix("172.30.128.0/17")

type siteBridge struct {
	ID       string `json:"Id"`
	Driver   string
	Internal bool
	Labels   map[string]string
	IPAM     struct {
		Config []struct{ Subnet string }
	}
}

type bridgeEndpoint struct {
	container string
	alias     string
}

func siteNetworkName(tenant string, id int64, kind string) string {
	return fmt.Sprintf("hostkit-%s-site-%d-%s", tenant, id, kind)
}

func (e *Executor) dockerNetwork(ctx context.Context, args ...string) ([]byte, error) {
	return e.host.run(ctx, "", nil, nil, "docker", append([]string{"network"}, args...)...)
}

func (e *Executor) inspectSiteBridge(ctx context.Context, name string, internal bool) (siteBridge, error) {
	var bridge siteBridge
	raw, err := e.dockerNetwork(ctx, "ls", "--filter", "name=^"+name+"$", "--format", "{{.ID}}")
	if err != nil || len(raw) == 0 {
		return bridge, err
	}
	if len(strings.Fields(string(raw))) != 1 {
		return bridge, fmt.Errorf("ambiguous site network %s", name)
	}
	raw, err = e.dockerNetwork(ctx, "inspect", "--format", "{{json .}}", "--", name)
	if err != nil {
		return bridge, err
	}
	if err := json.Unmarshal(raw, &bridge); err != nil {
		return bridge, fmt.Errorf("invalid site network metadata: %w", err)
	}
	if bridge.ID == "" || bridge.Driver != "bridge" || bridge.Internal != internal || bridge.Labels[siteNetworkOwner] != name {
		return bridge, fmt.Errorf("site network %s has unexpected ownership or policy", name)
	}
	if internal {
		if len(bridge.IPAM.Config) != 1 {
			return bridge, fmt.Errorf("invalid database network configuration for %s", name)
		}
		subnet, err := netip.ParsePrefix(bridge.IPAM.Config[0].Subnet)
		if err != nil || subnet.Bits() != 28 || !siteDBPool.Contains(subnet.Addr()) {
			return bridge, fmt.Errorf("invalid database subnet for %s", name)
		}
	}
	return bridge, nil
}

func (e *Executor) ensureSiteBridge(ctx context.Context, name string, internal bool) (siteBridge, error) {
	bridge, err := e.inspectSiteBridge(ctx, name, internal)
	if err != nil || bridge.ID != "" {
		return bridge, err
	}
	args := []string{"create", "--driver", "bridge", "--label", siteNetworkOwner + "=" + name}
	if !internal {
		if _, err := e.dockerNetwork(ctx, append(args, "--", name)...); err != nil {
			return bridge, fmt.Errorf("create site edge network %s: %w", name, err)
		}
		return e.inspectSiteBridge(ctx, name, false)
	}
	// Preserve the 172.30.% scope of existing MySQL customer accounts.
	// Docker arbitrates subnet collisions atomically, including between agents.
	hash := fnv.New32a()
	_, _ = hash.Write([]byte(name))
	const slots = 1 << (28 - 17)
	for offset := range slots {
		if ctx.Err() != nil {
			return bridge, ctx.Err()
		}
		slot := (int(hash.Sum32()%slots) + offset) % slots
		subnet := fmt.Sprintf("172.30.%d.%d/28", 128+slot/16, (slot%16)*16)
		if _, err := e.dockerNetwork(ctx, append(args, "--internal", "--subnet", subnet, "--", name)...); err == nil {
			return e.inspectSiteBridge(ctx, name, true)
		}
		bridge, err = e.inspectSiteBridge(ctx, name, true)
		if err != nil || bridge.ID != "" {
			return bridge, err
		}
	}
	return bridge, fmt.Errorf("could not allocate a database network for %s", name)
}

func (e *Executor) attachSiteEndpoint(ctx context.Context, name string, endpoint bridgeEndpoint) error {
	return e.connectSiteEndpoint(ctx, name, endpoint, false)
}

func (e *Executor) connectSiteEndpoint(ctx context.Context, name string, endpoint bridgeEndpoint, repairAlias bool) error {
	if !dockerContainerName.MatchString(endpoint.container) {
		return fmt.Errorf("invalid site infrastructure container name")
	}
	raw, err := e.host.run(ctx, "", nil, nil, "docker", "container", "inspect", "--format", "{{json .NetworkSettings.Networks}}", "--", endpoint.container)
	if err != nil {
		return fmt.Errorf("inspect site infrastructure container %s: %w", endpoint.container, err)
	}
	var networks map[string]struct{ Aliases []string }
	if err := json.Unmarshal(raw, &networks); err != nil {
		return fmt.Errorf("read site infrastructure networks: %w", err)
	}
	if connection, exists := networks[name]; exists {
		if endpoint.alias != "" && !slices.Contains(connection.Aliases, endpoint.alias) {
			if !repairAlias {
				return fmt.Errorf("site network %s is missing infrastructure alias %s", name, endpoint.alias)
			}
			if _, err := e.dockerNetwork(ctx, "disconnect", "--", name, endpoint.container); err != nil {
				return fmt.Errorf("repair site network alias %s: %w", endpoint.alias, err)
			}
		} else {
			return nil
		}
	}
	args := []string{"connect"}
	if endpoint.alias != "" {
		args = append(args, "--alias", endpoint.alias)
	}
	_, err = e.dockerNetwork(ctx, append(args, "--", name, endpoint.container)...)
	return err
}

func (e *Executor) siteDatabaseContainerRunning(ctx context.Context, container string) (bool, error) {
	if !dockerContainerName.MatchString(container) {
		return false, fmt.Errorf("invalid site infrastructure container name")
	}
	raw, err := e.host.run(ctx, "", nil, nil, "docker", "container", "inspect", "--format", "{{json .State.Running}}", "--", container)
	if err != nil {
		return false, nil
	}
	var running bool
	if err := json.Unmarshal(raw, &running); err != nil {
		return false, fmt.Errorf("read site infrastructure container state: %w", err)
	}
	return running, nil
}

// ReattachSiteDatabaseNetworks reconnects shared MySQL and PostgreSQL containers
// to existing per-site database bridges. Missing networks or stopped containers
// are skipped so upgrades and reconcile stay idempotent.
func (e *Executor) ReattachSiteDatabaseNetworks(ctx context.Context, tenant string) error {
	if tenant != "" {
		if err := validateLinuxUser(tenant); err != nil {
			return fmt.Errorf("%w: invalid tenant", ErrScope)
		}
	}
	raw, err := e.dockerNetwork(ctx, "ls", "--filter", "label="+siteNetworkOwner, "--format", "{{.Name}}")
	if err != nil {
		return fmt.Errorf("list site networks: %w", err)
	}
	prefix := "hostkit-"
	if tenant != "" {
		prefix = "hostkit-" + tenant + "-site-"
	}
	for _, name := range strings.Fields(string(raw)) {
		if !strings.HasPrefix(name, prefix) || !strings.HasSuffix(name, "-db") {
			continue
		}
		bridge, err := e.inspectSiteBridge(ctx, name, true)
		if err != nil {
			return err
		}
		if bridge.ID == "" {
			continue
		}
		for _, endpoint := range siteInfrastructure("db", false) {
			running, err := e.siteDatabaseContainerRunning(ctx, endpoint.container)
			if err != nil {
				return err
			}
			if !running {
				continue
			}
			if err := e.connectSiteEndpoint(ctx, name, endpoint, true); err != nil {
				return fmt.Errorf("reattach %s to %s: %w", endpoint.container, name, err)
			}
		}
	}
	return nil
}

func siteInfrastructure(kind string, routed bool) []bridgeEndpoint {
	if kind == "db" {
		return []bridgeEndpoint{
			{backupEnv("HOSTKIT_SITE_MYSQL_CONTAINER", "hostkit-site-mysql"), "mysql"},
			{backupEnv("HOSTKIT_SITE_PG_CONTAINER", "hostkit-site-postgres"), "customer-postgres"},
		}
	}
	if routed {
		return []bridgeEndpoint{{container: backupEnv("HOSTKIT_SITE_TRAEFIK_CONTAINER", "hostkit-site-traefik")}}
	}
	return nil
}

func (e *Executor) ensureSiteNetworks(ctx context.Context, tenant string, site siteDeployment) error {
	kinds := []string{"edge"}
	if site.Runtime == "php" || site.Runtime == "node" {
		kinds = append(kinds, "db")
	}
	for _, kind := range kinds {
		name := siteNetworkName(tenant, site.ID, kind)
		bridge, err := e.ensureSiteBridge(ctx, name, kind == "db")
		if err != nil {
			return err
		}
		if bridge.ID == "" {
			return fmt.Errorf("site network %s did not appear after creation", name)
		}
		for _, endpoint := range siteInfrastructure(kind, len(site.Domains) > 0) {
			if err := e.attachSiteEndpoint(ctx, name, endpoint); err != nil {
				return fmt.Errorf("attach site infrastructure to %s: %w", name, err)
			}
		}
	}
	return nil
}

func (e *Executor) removeSiteNetworks(ctx context.Context, tenant string, id int64) error {
	for _, kind := range []string{"edge", "db"} {
		name := siteNetworkName(tenant, id, kind)
		bridge, err := e.inspectSiteBridge(ctx, name, kind == "db")
		if err != nil {
			return err
		}
		if bridge.ID == "" {
			continue
		}
		for _, endpoint := range siteInfrastructure(kind, true) {
			if !dockerContainerName.MatchString(endpoint.container) {
				return fmt.Errorf("invalid site infrastructure container name")
			}
			// The endpoint may already have been removed or disconnected. Docker
			// still refuses to remove the network if any active endpoint remains.
			_, _ = e.dockerNetwork(ctx, "disconnect", "--", bridge.ID, endpoint.container)
		}
		if _, err := e.dockerNetwork(ctx, "rm", "--", bridge.ID); err != nil {
			return fmt.Errorf("remove site network %s: %w", name, err)
		}
	}
	return nil
}
