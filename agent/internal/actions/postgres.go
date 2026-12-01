package actions

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net"
	"net/url"
	"os"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"golang.org/x/crypto/pbkdf2"
	"golang.org/x/text/secure/precis"
)

const postgresMaintenanceDB = "postgres"

type postgresSession interface {
	exec(context.Context, string, ...any) error
	boolean(context.Context, string, ...any) (bool, error)
	number(context.Context, string, ...any) (int64, error)
	tenantRoles(context.Context, string) (map[string]bool, error)
	close(context.Context)
}

type postgresHost interface {
	connect(context.Context, string) (postgresSession, error)
}

type pgxHost struct{}

type pgxSession struct{ conn *pgx.Conn }

func postgresAdminConfig(database string) (*pgx.ConnConfig, error) {
	ca := os.Getenv("HOSTKIT_CUSTOMER_PG_CA")
	if ca == "" && !allowUnverifiedDBTLS() {
		return nil, fmt.Errorf("HOSTKIT_CUSTOMER_PG_CA is required for verified PostgreSQL TLS")
	}
	password := os.Getenv("HOSTKIT_CUSTOMER_PG_PASSWORD")
	if password == "" {
		return nil, fmt.Errorf("customer PostgreSQL administration is disabled")
	}
	host, port := backupEnv("HOSTKIT_CUSTOMER_PG_HOST", "customer-postgres"), backupEnv("HOSTKIT_CUSTOMER_PG_PORT", "5432")
	if err := validateDumpEndpoint(host, port); err != nil {
		return nil, fmt.Errorf("invalid customer PostgreSQL endpoint")
	}
	params := url.Values{"sslmode": {"verify-full"}, "sslrootcert": {ca}}
	if ca == "" {
		params = url.Values{"sslmode": {"disable"}}
	}
	dsn := url.URL{Scheme: "postgresql", User: url.User("hostkit_agent"), Host: net.JoinHostPort(host, port), Path: "/" + database, RawQuery: params.Encode()}
	config, err := pgx.ParseConfig(dsn.String())
	if err != nil {
		return nil, fmt.Errorf("invalid customer PostgreSQL configuration")
	}
	if config.TLSConfig != nil {
		config.TLSConfig.MinVersion = tls.VersionTLS12
	}
	config.Password = password
	config.Fallbacks = nil
	config.RuntimeParams = map[string]string{"search_path": "pg_catalog"}
	return config, nil
}

func (pgxHost) connect(ctx context.Context, database string) (postgresSession, error) {
	config, err := postgresAdminConfig(database)
	if err != nil {
		return nil, err
	}
	conn, err := pgx.ConnectConfig(ctx, config)
	if err != nil {
		return nil, fmt.Errorf("connect to customer PostgreSQL failed")
	}
	return pgxSession{conn}, nil
}

func (s pgxSession) close(ctx context.Context) { _ = s.conn.Close(ctx) }
func (s pgxSession) boolean(ctx context.Context, query string, args ...any) (bool, error) {
	var value bool
	err := s.conn.QueryRow(ctx, query, args...).Scan(&value)
	return value, err
}

func (s pgxSession) number(ctx context.Context, query string, args ...any) (int64, error) {
	var n int64
	err := s.conn.QueryRow(ctx, query, args...).Scan(&n)
	return n, err
}

func (s pgxSession) tenantRoles(ctx context.Context, prefix string) (map[string]bool, error) {
	rows, err := s.conn.Query(ctx, "SELECT rolname, rolcanlogin FROM pg_catalog.pg_roles WHERE pg_catalog.left(rolname, pg_catalog.length($1))=$1", prefix)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	roles := make(map[string]bool)
	for rows.Next() {
		var name string
		var login bool
		if err := rows.Scan(&name, &login); err != nil {
			return nil, err
		}
		roles[name] = login
	}
	return roles, rows.Err()
}

func (s pgxSession) exec(ctx context.Context, query string, args ...any) error {
	_, err := s.conn.Exec(ctx, query, args...)
	return err
}

func postgresIdentifier(name string) (string, error) {
	if len(name) > 63 || validateDBName(name) != nil {
		return "", fmt.Errorf("invalid PostgreSQL identifier")
	}
	return pgx.Identifier{name}.Sanitize(), nil
}

// Build the verifier locally so password statements cannot log cleartext.
func postgresVerifier(password string) (string, error) {
	if len(password) < 8 || len(password) > 1024 || !utf8.ValidString(password) || strings.ContainsRune(password, 0) {
		return "", fmt.Errorf("invalid PostgreSQL password")
	}
	normalized, err := precis.OpaqueString.String(password)
	if err != nil {
		return "", fmt.Errorf("invalid PostgreSQL password characters")
	}
	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		return "", fmt.Errorf("generate PostgreSQL password salt failed")
	}
	const iterations = 4096
	key := pbkdf2.Key([]byte(normalized), salt, iterations, sha256.Size, sha256.New)
	hmacSum := func(label string) []byte {
		mac := hmac.New(sha256.New, key)
		_, _ = mac.Write([]byte(label))
		return mac.Sum(nil)
	}
	stored := sha256.Sum256(hmacSum("Client Key"))
	encode := base64.StdEncoding.EncodeToString
	return fmt.Sprintf("SCRAM-SHA-256$%d:%s$%s:%s", iterations, encode(salt), encode(stored[:]), encode(hmacSum("Server Key"))), nil
}

func (e *Executor) postgresAction(ctx context.Context, action, tenant string, payload json.RawMessage) (string, error) {
	if action == ActionPostgresCleanup {
		return e.postgresCleanup(ctx, tenant, payload)
	}
	if action == "postgres_apply_quota" {
		return e.postgresQuota(ctx, tenant, payload)
	}
	var req struct {
		RecreateOnly bool   `json:"recreate_only"`
		OverQuota    bool   `json:"over_quota"`
		Database     string `json:"db_name"`
		Username     string `json:"username"`
		Password     string `json:"password"`
		Privilege    string `json:"privilege"`
	}
	if err := json.Unmarshal(payload, &req); err != nil {
		return "", fmt.Errorf("invalid PostgreSQL input")
	}
	var db, user string
	var err error
	if req.Database != "" {
		db, err = postgresIdentifier(req.Database)
		if err != nil {
			return "", err
		}
	}
	if req.Username != "" {
		user, err = postgresIdentifier(req.Username)
		if err != nil {
			return "", err
		}
	}
	privileges := map[string]string{
		"ALL": "SELECT, INSERT, UPDATE, DELETE", "SELECT": "SELECT",
		"INSERT": "INSERT", "UPDATE": "UPDATE", "DELETE": "DELETE",
	}
	privilege := privileges[req.Privilege]
	if (action == "postgres_grant" || action == ActionPostgresRepair) && privilege == "" {
		return "", fmt.Errorf("invalid PostgreSQL privilege")
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	admin, err := e.postgres.connect(ctx, postgresMaintenanceDB)
	if err != nil {
		return "", err
	}
	defer admin.close(ctx)
	if err := e.applyPostgresAction(ctx, admin, action, db, user, req.Database, req.Username, req.Password, privilege, tenant, req.OverQuota, req.RecreateOnly); err != nil {
		// PostgreSQL errors can contain statement fragments and credentials.
		return "", fmt.Errorf("customer PostgreSQL operation failed")
	}
	return "customer PostgreSQL operation confirmed", nil
}

func (e *Executor) applyPostgresAction(ctx context.Context, admin postgresSession, action, db, user, dbName, username, password, privilege, tenant string, blocked, recreateOnly bool) error {
	ownerName := postgresOwnerName(dbName)
	owner := pgx.Identifier{ownerName}.Sanitize()
	switch action {
	case "postgres_create_database":
		if recreateOnly {
			exists, err := admin.boolean(ctx, "SELECT EXISTS (SELECT FROM pg_catalog.pg_database WHERE datname=$1)", dbName)
			if err != nil {
				return err
			}
			if exists {
				return fmt.Errorf("database appeared before recreation")
			}
		}
		// Keep PUBLIC out between CREATE DATABASE and committing its ACL.
		if err := ensurePostgresRole(ctx, admin, ownerName, owner); err != nil {
			return err
		}
		exists, err := admin.boolean(ctx, "SELECT EXISTS (SELECT FROM pg_catalog.pg_database WHERE datname=$1)", dbName)
		if err != nil {
			return err
		}
		if exists && recreateOnly {
			return fmt.Errorf("database appeared before recreation")
		}
		if !exists {
			if err := admin.exec(ctx, "CREATE DATABASE "+db+" OWNER "+owner+" ALLOW_CONNECTIONS false"); err != nil {
				return err
			}
		}
		if err := admin.exec(ctx, "BEGIN; REVOKE ALL ON DATABASE "+db+" FROM PUBLIC; ALTER DATABASE "+db+" ALLOW_CONNECTIONS true; COMMIT"); err != nil {
			return err
		}
		conn, err := e.postgres.connect(ctx, dbName)
		if err != nil {
			return err
		}
		defer conn.close(ctx)
		return conn.exec(ctx, "ALTER SCHEMA public OWNER TO "+owner)
	case "postgres_drop_database":
		if err := admin.exec(ctx, "DROP DATABASE IF EXISTS "+db+" WITH (FORCE)"); err != nil {
			return err
		}
		return admin.exec(ctx, "DROP ROLE IF EXISTS "+owner)
	case "postgres_create_user", "postgres_set_password":
		if recreateOnly && action == "postgres_create_user" {
			return admin.exec(ctx, "CREATE ROLE "+user+" NOLOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION CONNECTION LIMIT 20")
		}
		verifier, err := postgresVerifier(password)
		if err != nil {
			return err
		}
		if action == "postgres_create_user" {
			if err := ensurePostgresRole(ctx, admin, username, user); err != nil {
				return err
			}
		}
		// Suppress statement logging on this short-lived admin session.
		if err := admin.exec(ctx, "SET log_statement=none; SET log_min_error_statement=panic; SET log_duration=off; SET log_min_duration_statement=-1; SET log_min_duration_sample=-1; SET log_transaction_sample_rate=0"); err != nil {
			return err
		}
		// The verifier contains only fixed separators, digits and base64.
		return admin.exec(ctx, "ALTER ROLE "+user+" LOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION CONNECTION LIMIT 20 PASSWORD '"+verifier+"'")
	case "postgres_drop_user":
		return admin.exec(ctx, "DROP ROLE IF EXISTS "+user)
	case "postgres_grant", "postgres_revoke", ActionPostgresRepair:
		if action == "postgres_grant" {
			if !blocked {
				var err error
				blocked, err = postgresQuotaBlocked(ctx, admin, dbName)
				if err != nil {
					return err
				}
			}
			if blocked && recreateOnly {
				return fmt.Errorf("database quota is locked")
			}
			if blocked {
				if err := blockPostgresDatabase(ctx, admin, tenant, dbName, db); err != nil {
					return err
				}
			}
		}
		conn, err := e.postgres.connect(ctx, dbName)
		if err != nil {
			return err
		}
		defer conn.close(ctx)
		if err := conn.exec(ctx, "SET default_transaction_read_only = off"); err != nil {
			return err
		}
		objectAction := action
		if recreateOnly {
			objectAction = ActionPostgresRepair
		}
		objects := postgresObjectGrantSQL(ownerName, tenant, username, user, privilege, objectAction)
		if action == "postgres_revoke" {
			if err := conn.exec(ctx, "BEGIN; REVOKE ALL ON DATABASE "+db+" FROM "+user+"; REVOKE ALL ON SCHEMA public FROM "+user+"; "+objects+"COMMIT"); err != nil {
				return err
			}
			return admin.exec(ctx, "SELECT pg_catalog.pg_terminate_backend(pid) FROM pg_catalog.pg_stat_activity WHERE datname=$1 AND usename=$2", dbName, username)
		}
		if action == ActionPostgresRepair {
			return conn.exec(ctx, "BEGIN; "+objects+"COMMIT")
		}
		create := ""
		if privilege == "SELECT, INSERT, UPDATE, DELETE" {
			create = "GRANT CREATE ON SCHEMA public TO " + user + "; "
		}
		connect := ""
		if !blocked {
			connect = "GRANT CONNECT ON DATABASE " + db + " TO " + user + "; "
		}
		return conn.exec(ctx, "BEGIN; "+connect+"GRANT USAGE ON SCHEMA public TO "+user+"; "+create+objects+"COMMIT")
	default:
		return fmt.Errorf("unsupported customer PostgreSQL operation")
	}
}

func ensurePostgresRole(ctx context.Context, admin postgresSession, name, quoted string) error {
	exists, err := admin.boolean(ctx, "SELECT EXISTS (SELECT FROM pg_catalog.pg_roles WHERE rolname=$1)", name)
	if err != nil || exists {
		return err
	}
	return admin.exec(ctx, "CREATE ROLE "+quoted+" NOLOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION")
}

func postgresOwnerName(db string) string {
	digest := sha256.Sum256([]byte(db))
	return "hk_owner_" + hex.EncodeToString(digest[:24])
}
