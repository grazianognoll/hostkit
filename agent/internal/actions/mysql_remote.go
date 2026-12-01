package actions

import (
	"context"
	"encoding/json"
	"fmt"
	"net/netip"
	"os"
	"slices"
	"strings"
	"time"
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

func mysqlRemoteHosts(entries []string) ([]string, error) {
	if len(entries) == 0 {
		return nil, nil
	}
	if os.Getenv("HOSTKIT_MYSQL_REMOTE_ENABLED") != "1" {
		return nil, fmt.Errorf("MySQL remote access is disabled on this agent")
	}
	if len(entries) > 16 {
		return nil, fmt.Errorf("at most 16 MySQL remote sources are allowed")
	}
	local := os.Getenv("HOSTKIT_MYSQL_INTERNAL_HOST")
	if local == "" {
		local = "172.30.%"
	}
	if !validMySQLNetworkHost(local) {
		return nil, fmt.Errorf("invalid MySQL internal host")
	}
	network := strings.Split(strings.TrimSuffix(local, ".%"), ".")
	bits := len(network) * 8
	for len(network) < 4 {
		network = append(network, "0")
	}
	internal := netip.MustParsePrefix(fmt.Sprintf("%s/%d", strings.Join(network, "."), bits))
	reserved := []netip.Prefix{internal, netip.MustParsePrefix("172.31.250.0/24"), netip.MustParsePrefix("127.0.0.0/8"), netip.MustParsePrefix("169.254.0.0/16"), netip.MustParsePrefix("224.0.0.0/3"), netip.MustParsePrefix("0.0.0.0/8")}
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

func (e *Executor) mysqlManagedAccounts(username string) (string, error) {
	return e.mysqlManagedAccountsContext(context.Background(), username)
}

func (e *Executor) mysqlManagedAccountsContext(ctx context.Context, username string) (string, error) {
	base, err := mysqlAccount(username)
	if err != nil {
		return "", err
	}
	raw, err := e.mysqlExecContext(ctx, "SELECT Host FROM mysql.user WHERE BINARY User = '"+username+"';")
	if err != nil {
		return "", err
	}
	for _, host := range strings.Split(strings.TrimSpace(raw), "\n") {
		if _, err := mysqlRemotePrefix(host); err != nil {
			continue
		}
		account, err := mysqlAccountAtHost(username, host)
		if err != nil {
			return "", err
		}
		base += ", " + account
	}
	return base, nil
}

func (e *Executor) mysqlSetRemote(tenant string, payload json.RawMessage) (string, error) {
	var req struct {
		Username    string   `json:"username"`
		Password    string   `json:"password"`
		RemoteCIDRs []string `json:"remote_cidrs"`
		Grants      []struct {
			Database  string `json:"db_name"`
			Privilege string `json:"privilege"`
			OverQuota bool   `json:"over_quota"`
		} `json:"grants"`
	}
	if json.Unmarshal(payload, &req) != nil || !mysqlUserPattern.MatchString(req.Username) {
		return "", fmt.Errorf("invalid MySQL remote configuration")
	}
	hosts, err := mysqlRemoteHosts(req.RemoteCIDRs)
	if err != nil {
		return "", err
	}
	if len(hosts) != 0 && !validMySQLPassword(req.Password) {
		return "", fmt.Errorf("invalid MySQL remote password")
	}
	prefix := tenant + "_"
	for _, g := range req.Grants {
		if validateDBName(g.Database) != nil || !strings.HasPrefix(g.Database, prefix) || len(g.Database) <= len(prefix) {
			return "", fmt.Errorf("remote MySQL grant does not belong to tenant")
		}
		switch g.Privilege {
		case "ALL", "SELECT", "INSERT", "UPDATE", "DELETE", "CREATE", "ALTER", "DROP":
		default:
			return "", fmt.Errorf("invalid remote MySQL privilege")
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	raw, err := e.mysqlExecContext(ctx, "SELECT Host FROM mysql.user WHERE BINARY User = '"+req.Username+"';")
	if err != nil {
		return "", err
	}
	var remove, set, setPassword []string
	for _, host := range strings.Fields(raw) {
		if _, err := mysqlRemotePrefix(host); err != nil || slices.Contains(hosts, host) {
			continue
		}
		account, err := mysqlAccountAtHost(req.Username, host)
		if err != nil {
			return "", err
		}
		remove = append(remove, account)
	}
	for _, host := range hosts {
		account, err := mysqlAccountAtHost(req.Username, host)
		if err != nil {
			return "", err
		}
		set = append(set, account)
		setPassword = append(setPassword, account+" IDENTIFIED BY '"+mysqlEscapes.Replace(req.Password)+"'")
	}
	if len(remove) != 0 {
		accounts := strings.Join(remove, ", ")
		if _, err := e.mysqlExecContext(ctx, "ALTER USER "+accounts+" ACCOUNT LOCK;"); err != nil {
			return "", err
		}
		if err := e.killMySQLSessions(ctx, "BINARY USER = '"+req.Username+"'"); err != nil {
			return "", err
		}
		if _, err := e.mysqlExecContext(ctx, "DROP USER IF EXISTS "+accounts+";"); err != nil {
			return "", err
		}
	}
	if len(set) != 0 {
		accounts := strings.Join(set, ", ")
		passwords := strings.Join(setPassword, ", ")
		var sql strings.Builder
		fmt.Fprintf(&sql, "SET SESSION sql_mode = '';\nCREATE USER IF NOT EXISTS %s REQUIRE SSL ACCOUNT LOCK;\nALTER USER %s REQUIRE SSL ACCOUNT LOCK;\n", passwords, passwords)
		for _, g := range req.Grants {
			privilege := g.Privilege
			if g.OverQuota {
				fmt.Fprintf(&sql, "REVOKE IF EXISTS %s ON `%s`.* FROM %s IGNORE UNKNOWN USER;\n", mysqlQuotaRestrictedPrivileges, mysqlGrantDatabase(g.Database), accounts)
				privilege = mysqlQuotaPrivilege(privilege)
			}
			if privilege != "" {
				fmt.Fprintf(&sql, "GRANT %s ON `%s`.* TO %s;\n", privilege, mysqlGrantDatabase(g.Database), accounts)
			}
		}
		fmt.Fprintf(&sql, "ALTER USER %s ACCOUNT UNLOCK;\n", accounts)
		if _, err := e.mysqlExecContext(ctx, sql.String()); err != nil {
			return "", err
		}
	}
	return "MySQL remote access confirmed", nil
}

// mysqlRecreationAccount resolves an inventory host to an explicitly reserved account.
func mysqlRecreationAccount(username, host string, remote []string) (string, bool, error) {
	switch host {
	case "internal":
		host = os.Getenv("HOSTKIT_MYSQL_INTERNAL_HOST")
		if host == "" {
			host = "172.30.%"
		}
		if !validMySQLNetworkHost(host) {
			return "", false, fmt.Errorf("invalid internal MySQL account host")
		}
	case "localhost":
	default:
		if !slices.Contains(remote, host) {
			return "", false, fmt.Errorf("MySQL recreation host is outside the reservation")
		}
		account, err := mysqlAccountAtHost(username, host)
		return account, true, err
	}
	account, err := mysqlAccountAtHost(username, host)
	return account, false, err
}

func (e *Executor) mysqlResetPassword(ctx context.Context, payload json.RawMessage) (string, error) {
	var req struct {
		Username    string   `json:"username"`
		Password    string   `json:"password"`
		RemoteCIDRs []string `json:"remote_cidrs"`
	}
	if json.Unmarshal(payload, &req) != nil || !validMySQLPassword(req.Password) {
		return "", fmt.Errorf("invalid MySQL password reset")
	}
	hosts, err := mysqlRemoteHosts(req.RemoteCIDRs)
	if err != nil {
		return "", err
	}
	base, err := mysqlAccount(req.Username)
	if err != nil {
		return "", err
	}
	accounts := strings.Split(base, ", ")
	for _, host := range hosts {
		account, err := mysqlAccountAtHost(req.Username, host)
		if err != nil {
			return "", err
		}
		accounts = append(accounts, account)
	}
	for i := range accounts {
		accounts[i] += " IDENTIFIED BY '" + mysqlEscapes.Replace(req.Password) + "'"
	}
	_, err = e.mysqlExecContext(ctx, "SET SESSION sql_mode = '';\nALTER USER "+strings.Join(accounts, ", ")+" ACCOUNT UNLOCK;")
	if err != nil {
		return "", fmt.Errorf("MySQL password reset failed")
	}
	return "MySQL password reset confirmed", nil
}
