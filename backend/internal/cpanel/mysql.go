package cpanel

import (
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

type MySQLAccount struct {
	Plugin string
	Hash   string
	Grants []MySQLGrant
}

type MySQLGrant struct {
	Database  string
	Privilege string
}

var (
	restoreGrant = regexp.MustCompile("(?i)^GRANT[ \\t]+([A-Z, ]+)[ \\t]+ON[ \\t]+`?([a-z0-9_]{1,64})`?\\.\\*[ \\t]+TO[ \\t]+'([a-z0-9_]{1,64})'@'localhost'([ \\t]+IDENTIFIED[^;]*)?;$")
	restoreUser  = regexp.MustCompile("(?i)^CREATE[ \\t]+USER[ \\t]+(?:IF NOT EXISTS[ \\t]+)?'([a-z0-9_]{1,64})'@'localhost'([ \\t]+IDENTIFIED[^;]*)?;$")
	nativeHash   = regexp.MustCompile("(?i)'(\\*[0-9a-f]{40})'[ \\t]*;$")
	cachingHash  = regexp.MustCompile("'(\\$A\\$[0-9]{3}\\$[^'\\r\\n]{63})'[ \\t]*;$")
)

// ParseMySQLAccounts treats grants as metadata. Archive SQL is never sent to
// the privileged provisioning connection.
func ParseMySQLAccounts(raw string) map[string]MySQLAccount {
	accounts := make(map[string]MySQLAccount)
	conflict := make(map[string]bool)
	for line := range strings.Lines(raw) {
		line = strings.TrimSpace(line)
		var username, auth string
		var grants []MySQLGrant
		if m := restoreGrant.FindStringSubmatch(line); m != nil {
			username, auth = m[3], m[4]
			for privilege := range strings.SplitSeq(strings.ToUpper(m[1]), ",") {
				privilege = strings.TrimSpace(privilege)
				if privilege == "ALL PRIVILEGES" {
					privilege = "ALL"
				}
				switch privilege {
				case "ALL", "SELECT", "INSERT", "UPDATE", "DELETE", "CREATE", "DROP", "ALTER":
					grants = append(grants, MySQLGrant{m[2], privilege})
				}
			}
		} else if m := restoreUser.FindStringSubmatch(line); m != nil {
			username, auth = m[1], m[2]
		} else {
			continue
		}
		entry := accounts[username]
		for _, grant := range grants {
			if !slices.Contains(entry.Grants, grant) {
				entry.Grants = append(entry.Grants, grant)
			}
		}
		auth += ";"
		plugin := mysqlCredentialScheme(auth)
		var hash []string
		switch plugin {
		case "mysql_native_password":
			hash = nativeHash.FindStringSubmatch(auth)
		case "caching_sha2_password":
			hash = cachingHash.FindStringSubmatch(auth)
		}
		if len(hash) > 0 && !conflict[username] {
			if entry.Hash != "" && (entry.Hash != hash[1] || entry.Plugin != plugin) {
				entry.Plugin, entry.Hash, conflict[username] = "", "", true
			} else {
				entry.Plugin, entry.Hash = plugin, hash[1]
			}
		}
		accounts[username] = entry
	}
	return accounts
}

func ReadMySQLAccounts(tenant, id string) (map[string]MySQLAccount, error) {
	raw, err := readRestoreMetadata(tenant, id, "mysql/accounts")
	if err != nil {
		return nil, err
	}
	return ParseMySQLAccounts(string(raw)), nil
}

func readRestoreMetadata(tenant, id, relative string) ([]byte, error) {
	if !validTenantID(tenant) || !ValidID(id) {
		return nil, ErrStage
	}
	dir, _, err := Config()
	if err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, ErrStage
	}
	defer root.Close()
	name := filepath.Join("deliveries", tenant, id, relative)
	info, err := root.Lstat(name)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil || !ownedSpool(info) || !info.Mode().IsRegular() || info.Mode().Perm() != 0600 || info.Size() > 4<<20 {
		return nil, ErrStage
	}
	raw, err := root.ReadFile(name)
	if err != nil {
		return nil, ErrStage
	}
	return raw, nil
}
