package api

import (
	"context"
	"database/sql"
	"fmt"
	"net/http"
	"net/netip"
	"os"
	"strings"
)

func mysqlRemotePrefix(value string) (netip.Prefix, error) {
	if ip, err := netip.ParseAddr(value); err == nil && ip.Is4() {
		value += "/32"
	}
	prefix, err := netip.ParsePrefix(value)
	if err != nil || !prefix.Addr().Is4() || !prefix.Addr().IsGlobalUnicast() || prefix.Bits() == 0 || prefix.Masked() != prefix {
		return netip.Prefix{}, fmt.Errorf("invalid IPv4 address or CIDR")
	}
	return prefix, nil
}

func validateRemoteSources(entries []string) ([]string, error) {
	if len(entries) == 0 {
		return nil, nil
	}
	if os.Getenv("HOSTKIT_MYSQL_REMOTE_ENABLED") != "1" {
		return nil, fmt.Errorf("MySQL remote access is disabled on this agent")
	}
	if len(entries) > 16 {
		return nil, fmt.Errorf("at most 16 MySQL remote sources are allowed")
	}
	reserved := []netip.Prefix{netip.MustParsePrefix("172.30.0.0/16"), netip.MustParsePrefix("172.31.250.0/24"), netip.MustParsePrefix("127.0.0.0/8"), netip.MustParsePrefix("169.254.0.0/16"), netip.MustParsePrefix("224.0.0.0/3"), netip.MustParsePrefix("0.0.0.0/8")}
	seen := make(map[netip.Prefix]bool)
	hosts := make([]string, 0, len(entries))
	for _, value := range entries {
		prefix, err := mysqlRemotePrefix(value)
		if err != nil || seen[prefix] {
			return nil, fmt.Errorf("invalid or duplicate MySQL remote source")
		}
		for _, network := range reserved {
			if prefix.Overlaps(network) {
				return nil, fmt.Errorf("MySQL remote source overlaps a reserved network")
			}
		}
		seen[prefix] = true
		host := prefix.String()
		if prefix.Bits() == 32 {
			host = prefix.Addr().String()
		}
		hosts = append(hosts, host)
	}
	return hosts, nil
}

func (s *Server) setMySQLRemoteSources(ctx context.Context, tenantID, id int64, entries []string) (string, error) {
	user, err := s.store.ManagedDatabaseUsers().ByID(ctx, id)
	if err != nil || user.TenantID != tenantID {
		return "", sql.ErrNoRows
	}
	if user.Engine != "mysql" || user.Status != "active" {
		return "", databaseRequestError{"select an active MySQL user", http.StatusConflict}
	}
	entries, err = validateRemoteSources(entries)
	if err != nil {
		return "", databaseRequestError{err.Error(), http.StatusBadRequest}
	}
	grants, err := s.store.ManagedDatabaseGrants().ListByUserID(ctx, id)
	if err != nil {
		return "", err
	}
	for _, g := range grants {
		op, err := s.store.DatabaseOperation(ctx, "grant", tenantID, g.ID)
		if err != nil {
			return "", err
		}
		if op.Status != "active" {
			return "", databaseRequestError{"resolve pending or failed grants before changing remote access", http.StatusConflict}
		}
	}
	return "mysql_set_remote", s.store.ManagedDatabaseUsers().SetRemoteCIDRs(ctx, id, strings.Join(entries, " "))
}
