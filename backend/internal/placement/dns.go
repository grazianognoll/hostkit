package placement

import (
	"context"
	"database/sql"
	"errors"
	"net/netip"
	"strings"

	"github.com/emanuele/hostkit/backend/internal/storage/repository"
)

type DNSTargets struct {
	TenantID   int64               `json:"tenant_id"`
	NodeID     *int64              `json:"node_id,omitempty"`
	Source     string              `json:"source"`
	IPv4       []string            `json:"ipv4"`
	IPv6       []string            `json:"ipv6"`
	Ingress    string              `json:"ingress_endpoint,omitempty"`
	Addresses  []netip.Addr        `json:"-"`
	AddressSet map[netip.Addr]bool `json:"-"`
}

func ParsePublicIPs(raw string) map[netip.Addr]bool {
	out := map[netip.Addr]bool{}
	for _, part := range strings.Split(raw, ",") {
		addr, err := netip.ParseAddr(strings.TrimSpace(part))
		if err != nil || addr.Zone() != "" || addr.IsUnspecified() {
			continue
		}
		out[addr.Unmap()] = true
	}
	return out
}

func nodePublicIPs(node repository.Agent) []netip.Addr {
	var out []netip.Addr
	for _, raw := range []string{node.PublicIPv4, node.PublicIPv6} {
		addr, err := netip.ParseAddr(strings.TrimSpace(raw))
		if err != nil || addr.Zone() != "" || addr.IsUnspecified() {
			continue
		}
		out = append(out, addr.Unmap())
	}
	return out
}

func targetsFromAddrs(tenantID int64, nodeID *int64, source, ingress string, addrs []netip.Addr) DNSTargets {
	result := DNSTargets{TenantID: tenantID, NodeID: nodeID, Source: source, Ingress: ingress, AddressSet: map[netip.Addr]bool{}}
	for _, addr := range addrs {
		if result.AddressSet[addr] {
			continue
		}
		result.AddressSet[addr] = true
		result.Addresses = append(result.Addresses, addr)
		if addr.Is4() {
			result.IPv4 = append(result.IPv4, addr.String())
		} else {
			result.IPv6 = append(result.IPv6, addr.String())
		}
	}
	return result
}

// PublicIPsForTenant prefers the tenant's placed node addresses and falls back
// to HOSTKIT_PUBLIC_IPS so single-host installs keep the previous DNS targets.
func PublicIPsForTenant(ctx context.Context, store repository.Store, tenantID int64, global map[netip.Addr]bool) (DNSTargets, error) {
	placement, err := store.Placements().ByTenantID(ctx, tenantID)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return DNSTargets{}, err
	}
	if err == nil && placement.WebNodeID != nil {
		node, nodeErr := store.Agents().ByID(ctx, *placement.WebNodeID)
		if nodeErr == nil {
			if addrs := nodePublicIPs(node); len(addrs) > 0 {
				return targetsFromAddrs(tenantID, placement.WebNodeID, "node", node.IngressEndpoint, addrs), nil
			}
			if node.IngressEndpoint != "" && len(global) == 0 {
				return DNSTargets{TenantID: tenantID, NodeID: placement.WebNodeID, Source: "ingress", Ingress: node.IngressEndpoint, AddressSet: map[netip.Addr]bool{}}, nil
			}
		}
	}
	var fallback []netip.Addr
	for addr := range global {
		fallback = append(fallback, addr)
	}
	return targetsFromAddrs(tenantID, nil, "global", "", fallback), nil
}

func TenantHostnames(ctx context.Context, store repository.Store, tenantID int64) ([]string, error) {
	sites, err := store.Sites().ListByTenantID(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	var names []string
	seen := map[string]bool{}
	for _, site := range sites {
		domains, err := store.Domains().ListBySiteID(ctx, site.ID)
		if err != nil {
			return nil, err
		}
		for _, domain := range domains {
			name := strings.ToLower(strings.TrimSuffix(domain.Hostname, "."))
			if name == "" || seen[name] || !domain.Active {
				continue
			}
			seen[name] = true
			names = append(names, name)
		}
	}
	return names, nil
}
