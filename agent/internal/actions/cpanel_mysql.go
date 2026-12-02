package actions

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

const ActionCPanelImportMySQL = "cpanel_import_mysql"

var cpanelSourceDB = regexp.MustCompile(`^[A-Za-z0-9_]{1,64}$`)
var errCPanelMySQL = errors.New("cPanel MySQL restore failed; review staging before retrying")

func (e *Executor) importCPanelMySQL(ctx context.Context, tenant string, payload json.RawMessage) (string, error) {
	var in struct {
		cpanelWebInput
		Database string `json:"db_name"`
		Source   string `json:"source"`
	}
	if json.Unmarshal(payload, &in) != nil || in.Tenant != tenant || !cpanelTenant.MatchString(tenant) ||
		!cpanelImportID.MatchString(in.ID) || !cpanelSourceDB.MatchString(in.Source) ||
		validateDBName(in.Database) != nil || len(in.Database) <= len(tenant)+1 || !strings.HasPrefix(in.Database, tenant+"_") {
		return "", ErrScope
	}
	if _, err := in.uid(); err != nil {
		return "", ErrScope
	}
	tree, uid, err := openCPanelDelivery(tenant, in.ID, "mysql", in.UID)
	if err != nil {
		return "", errCPanelMySQL
	}
	defer tree.Close()
	entry, err := tree.Lstat(in.Source + ".sql")
	if err != nil || !entry.Mode().IsRegular() || !cpanelOwner(entry, uid, 0600) {
		return "", errCPanelMySQL
	}
	dump, err := tree.Open(in.Source + ".sql")
	if err != nil {
		return "", errCPanelMySQL
	}
	defer dump.Close()
	key := sha256.Sum256([]byte(in.ID + ":" + in.Database))
	marker := filepath.Join(".hostkit", fmt.Sprintf("cpanel-mysql-%x", key))
	if previous, err := e.cpanelRestoreMarker(marker); err != nil {
		return "", err
	} else if previous == "complete" {
		return "MySQL dump already restored", nil
	} else if previous != "" {
		return "", errCPanelMySQL
	}

	host, port := backupEnv("MYSQL_HOST", "mysql"), backupEnv("MYSQL_PORT", "3306")
	tls, err := mysqlTLSArgs()
	if err != nil || validateDumpEndpoint(host, port) != nil {
		return "", errCPanelMySQL
	}
	// Require MySQL's existing exact-name grant convention and refuse engines
	// that can open remote connections or read external files during CREATE.
	safe, err := e.mysqlExecContext(ctx, `SELECT @@partial_revokes = 0 AND @@mandatory_roles = ''
		AND @@version NOT LIKE '%MariaDB%'
		AND NOT EXISTS(SELECT 1 FROM information_schema.ENGINES
		WHERE ENGINE IN ('FEDERATED','CONNECT','SPIDER','S3') AND SUPPORT IN ('YES','DEFAULT'));`)
	if err != nil || strings.TrimSpace(safe) != "1" {
		return "", errors.New("cPanel MySQL restore requires isolation-compatible server settings")
	}
	tmp, err := os.MkdirTemp("", "hostkit-cpanel-mysql-")
	if err != nil {
		return "", errCPanelMySQL
	}
	defer os.RemoveAll(tmp)
	var secret [32]byte
	if _, err := rand.Read(secret[:]); err != nil {
		return "", errCPanelMySQL
	}
	password := hex.EncodeToString(secret[:]) + "A1!"
	defaults, err := mysqlBackupDefaults(tmp, password)
	if err != nil {
		return "", errCPanelMySQL
	}
	user := tenant + "_i" + hex.EncodeToString(secret[:6])
	account := "'" + user + "'@'%'"
	// The provisioning account's own wildcard ACL is intentional. Every
	// other matching ACL would expose the restored data on database creation.
	acl := fmt.Sprintf(`SELECT EXISTS(SELECT 1 FROM mysql.db WHERE BINARY '%[1]s' LIKE BINARY Db
		AND CONCAT(User,'@',Host) <> CURRENT_USER())
		OR EXISTS(SELECT 1 FROM mysql.tables_priv WHERE BINARY Db = '%[1]s')
		OR EXISTS(SELECT 1 FROM mysql.columns_priv WHERE BINARY Db = '%[1]s')
		OR EXISTS(SELECT 1 FROM mysql.procs_priv WHERE BINARY Db = '%[1]s');`, in.Database)
	if found, err := e.mysqlExecContext(ctx, acl); err != nil || strings.TrimSpace(found) != "0" {
		return "", errors.New("cPanel MySQL restore requires a clean grant inventory")
	}
	if err := atomicWrite(e.files, marker, []byte("started"), 0600); err != nil {
		return "", errCPanelMySQL
	}
	if err := e.createMySQLDatabase(ctx, in.Database, true); err != nil {
		return "", errCPanelMySQL
	}
	if _, err := e.mysqlExecContext(ctx, "CREATE USER "+account+" IDENTIFIED BY '"+password+"' REQUIRE SSL WITH MAX_USER_CONNECTIONS 1;"); err != nil {
		return "", errCPanelMySQL
	}
	restore := func() error {
		// No global, view, routine, event or trigger privileges. The dump
		// cannot grant permissions or run under a different definer.
		grant := "GRANT SELECT, INSERT, UPDATE, DELETE, CREATE, DROP, ALTER, INDEX, REFERENCES ON `" +
			mysqlGrantDatabase(in.Database) + "`.* TO " + account + ";"
		if _, err := e.mysqlExecContext(ctx, grant); err != nil {
			return errCPanelMySQL
		}
		args := []string{"--defaults-file=" + defaults, "--no-login-paths", "--binary-mode", "--local-infile=0",
			"--batch", "--quick", "--skip-force", "--default-character-set=utf8mb4", "--protocol=TCP", "--host=" + host, "--port=" + port, "--user=" + user}
		args = append(args, tls...)
		check := append(append([]string{}, args...), "--skip-column-names", "--", in.Database)
		if err := e.checkImportDatabase(ctx, []string{"MYSQL_PWD"}, "mysql", check, mysqlImportInventory, true); err != nil {
			return errCPanelMySQL
		}
		if err := e.host.runDiscard(ctx, dump, []string{"MYSQL_PWD"}, "mysql", append(args, "--", in.Database)...); err != nil {
			return errCPanelMySQL
		}
		return e.checkImportDatabase(ctx, []string{"MYSQL_PWD"}, "mysql", check, mysqlImportInventory, false)
	}
	restoreErr := restore()
	cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
	defer cancel()
	if _, err := e.mysqlExecContext(cleanup, "DROP USER "+account+";"); err != nil || restoreErr != nil {
		return "", errCPanelMySQL
	}
	if err := atomicWrite(e.files, marker, []byte("complete"), 0600); err != nil {
		return "", errCPanelMySQL
	}
	return "MySQL dump restored", nil
}

const ActionCPanelMySQLUser = "cpanel_mysql_user"

var cpanelNativeHash = regexp.MustCompile(`^\*[0-9a-fA-F]{40}$`)
var cpanelCachingHash = regexp.MustCompile(`^\$A\$[0-9]{3}\$[ -~]{20}[./0-9a-zA-Z]{43}$`)

func (e *Executor) cpanelRestoreMarker(marker string) (string, error) {
	if err := ensureClientDir(e.files); err != nil {
		return "", errCPanelMySQL
	}
	info, err := e.files.Lstat(marker)
	if os.IsNotExist(err) {
		return "", nil
	}
	if err != nil || !info.Mode().IsRegular() || !trustedOwner(info) || info.Mode().Perm() != 0600 || info.Size() > 16 {
		return "", errCPanelMySQL
	}
	body, err := e.files.ReadFile(marker)
	if err != nil || len(body) == 0 {
		return "", errCPanelMySQL
	}
	return string(body), nil
}

func (e *Executor) importCPanelMySQLUser(ctx context.Context, tenant string, payload json.RawMessage) (string, error) {
	var in struct {
		cpanelWebInput
		Username string `json:"username"`
		Plugin   string `json:"plugin"`
		Hash     string `json:"hash"`
	}
	if json.Unmarshal(payload, &in) != nil || in.Tenant != tenant || !cpanelTenant.MatchString(tenant) ||
		!cpanelImportID.MatchString(in.ID) || !strings.HasPrefix(in.Username, tenant+"_") ||
		!mysqlUserPattern.MatchString(in.Username) || len(in.Username) <= len(tenant)+1 {
		return "", ErrScope
	}
	if _, err := in.uid(); err != nil {
		return "", ErrScope
	}
	tree, _, err := openCPanelDelivery(tenant, in.ID, "mysql", in.UID)
	if err != nil {
		return "", errCPanelMySQL
	}
	tree.Close()
	accounts, err := mysqlAccount(in.Username)
	if err != nil {
		return "", errCPanelMySQL
	}
	key := sha256.Sum256([]byte(in.ID + ":" + in.Username))
	marker := filepath.Join(".hostkit", fmt.Sprintf("cpanel-mysql-user-%x", key))
	previous, err := e.cpanelRestoreMarker(marker)
	if err != nil {
		return "", err
	}
	switch previous {
	case "complete", "reset required":
		return previous, nil
	case "":
	default:
		return "", errCPanelMySQL
	}

	var authentication string
	outcome := "reset required"
	compatible := in.Plugin == "mysql_native_password" && cpanelNativeHash.MatchString(in.Hash) ||
		in.Plugin == "caching_sha2_password" && cpanelCachingHash.MatchString(in.Hash)
	if compatible {
		active, err := e.mysqlExecContext(ctx, "SELECT COUNT(*) FROM information_schema.PLUGINS WHERE PLUGIN_NAME = '"+in.Plugin+"' AND PLUGIN_STATUS = 'ACTIVE';")
		if err != nil {
			return "", errCPanelMySQL
		}
		if strings.TrimSpace(active) == "1" {
			authentication = " IDENTIFIED WITH " + in.Plugin + " AS '" + mysqlEscapes.Replace(in.Hash) + "'"
			outcome = "complete"
		}
	}
	if authentication == "" {
		var secret [32]byte
		if _, err := rand.Read(secret[:]); err != nil {
			return "", errCPanelMySQL
		}
		authentication = " IDENTIFIED BY '" + hex.EncodeToString(secret[:]) + "A1!'"
	}
	users := strings.Split(accounts, ", ")
	for i := range users {
		users[i] += authentication
	}
	if found, err := e.mysqlExecContext(ctx, "SELECT COUNT(*) FROM mysql.user WHERE BINARY User = '"+in.Username+"';"); err != nil || strings.TrimSpace(found) != "0" {
		return "", errors.New("cPanel MySQL restore requires a new user")
	}
	if err := atomicWrite(e.files, marker, []byte("started"), 0600); err != nil {
		return "", errCPanelMySQL
	}
	if _, err := e.mysqlExecContext(ctx, "SET SESSION sql_mode = '';\nCREATE USER "+strings.Join(users, ", ")+";"); err != nil {
		return "", errCPanelMySQL
	}
	if err := atomicWrite(e.files, marker, []byte(outcome), 0600); err != nil {
		return "", errCPanelMySQL
	}
	return outcome, nil
}
