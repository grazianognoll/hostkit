package actions

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
)

const ActionPostgresCleanup = "postgres_cleanup"

type postgresCleanupRequest struct {
	Database  string    `json:"db_name"`
	Operation string    `json:"operation"`
	Schema    string    `json:"schema"`
	Table     string    `json:"table"`
	Cascade   bool      `json:"cascade"`
	Full      bool      `json:"full"`
	Roles     []string  `json:"roles"`
	ExpiresAt time.Time `json:"expires_at"`
}

type cleanupTable struct {
	Schema string `json:"schema"`
	Name   string `json:"name"`
	Bytes  int64  `json:"total_bytes"`
	Rows   int64  `json:"estimated_rows"`
	OID    int64  `json:"-"`
	Owner  string `json:"-"`
}

type cleanupResult struct {
	Bytes  int64           `json:"usage_bytes"`
	Tables *[]cleanupTable `json:"tables,omitempty"`
}

// PostgreSQL identifiers can include punctuation, mixed case, and Unicode.
// Reject names that PostgreSQL would truncate and characters unsafe to display.
func validCleanupName(name string) bool {
	return len(name) > 0 && len(name) <= 63 && utf8.ValidString(name) &&
		!strings.ContainsFunc(name, unicode.IsControl)
}

func validCleanupSchema(name string) bool {
	nameLower := strings.ToLower(name)
	return validCleanupName(name) && !strings.HasPrefix(nameLower, "pg_") && nameLower != "information_schema"
}

func (r postgresCleanupRequest) validate(tenant string) ([]string, error) {
	if !strings.HasPrefix(r.Database, tenant+"_") || len(r.Database) <= len(tenant)+1 {
		return nil, ErrScope
	}
	if _, err := postgresIdentifier(r.Database); err != nil {
		return nil, err
	}
	hasTable := r.Schema != "" || r.Table != ""
	if hasTable && (!validCleanupSchema(r.Schema) || !validCleanupName(r.Table)) ||
		r.Cascade && r.Operation != "truncate" || r.Full && r.Operation != "vacuum" {
		return nil, fmt.Errorf("invalid cleanup target or option")
	}
	switch r.Operation {
	case "list":
		if hasTable {
			return nil, fmt.Errorf("list takes no target")
		}
	case "truncate", "drop":
		if !hasTable {
			return nil, fmt.Errorf("cleanup requires a table")
		}
	case "vacuum":
	default:
		return nil, fmt.Errorf("invalid cleanup operation")
	}
	roles := []string{postgresOwnerName(r.Database)}
	prefix := tenant + "_"
	for _, role := range r.Roles {
		if _, err := postgresIdentifier(role); err != nil || !strings.HasPrefix(role, prefix) || len(role) <= len(prefix) {
			return nil, fmt.Errorf("%w: invalid cleanup role", ErrScope)
		}
		roles = append(roles, role)
	}
	return roles, nil
}

type postgresCleanupSession interface {
	postgresSession
	cleanupTables(context.Context, string, ...any) ([]cleanupTable, error)
}

func (s pgxSession) cleanupTables(ctx context.Context, query string, args ...any) ([]cleanupTable, error) {
	rows, err := s.conn.Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	tables := []cleanupTable{}
	for rows.Next() {
		var t cleanupTable
		if err := rows.Scan(&t.OID, &t.Schema, &t.Name, &t.Owner, &t.Bytes, &t.Rows); err != nil {
			return nil, err
		}
		tables = append(tables, t)
	}
	return tables, rows.Err()
}

func (e *Executor) postgresCleanup(ctx context.Context, tenant string, payload json.RawMessage) (string, error) {
	var req postgresCleanupRequest
	if !utf8.Valid(payload) || json.Unmarshal(payload, &req) != nil {
		return "", fmt.Errorf("invalid PostgreSQL cleanup request")
	}
	roles, err := req.validate(tenant)
	if err != nil {
		return "", err
	}
	now := time.Now()
	if !req.ExpiresAt.After(now) || req.ExpiresAt.After(now.Add(4*time.Hour)) {
		return "", fmt.Errorf("cleanup window is unavailable")
	}
	ctx, cancel := context.WithDeadline(ctx, minTime(now.Add(22*time.Second), req.ExpiresAt))
	defer cancel()
	conn, err := e.postgres.connect(ctx, req.Database)
	if err != nil {
		return "", err
	}
	defer func() {
		closeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
		defer cancel()
		conn.close(closeCtx)
	}()
	session, ok := conn.(postgresCleanupSession)
	if !ok {
		return "", fmt.Errorf("PostgreSQL cleanup is unavailable")
	}
	result, err := runPostgresCleanup(ctx, session, req, roles)
	if err != nil {
		// PostgreSQL errors can include tenant-controlled text.
		return "", fmt.Errorf("PostgreSQL cleanup failed or was rejected")
	}
	raw, err := json.Marshal(result)
	return string(raw), err
}

func minTime(a, b time.Time) time.Time {
	if a.Before(b) {
		return a
	}
	return b
}

const cleanupCatalog = `
	FROM pg_catalog.pg_class c
	JOIN pg_catalog.pg_namespace n ON n.oid=c.relnamespace
	JOIN pg_catalog.pg_roles r ON r.oid=c.relowner
	WHERE c.relkind IN ('r','p') AND c.relpersistence <> 't'
	AND LEFT(pg_catalog.lower(n.nspname::text), 3) <> 'pg_'
	AND pg_catalog.lower(n.nspname::text) <> 'information_schema'
	AND r.rolname::text=ANY($1::text[])
`

func runPostgresCleanup(ctx context.Context, s postgresCleanupSession, req postgresCleanupRequest, roles []string) (cleanupResult, error) {
	var result cleanupResult
	if err := s.exec(ctx, "SET search_path=pg_catalog; SET default_transaction_read_only=off; SET lock_timeout='3s'"); err != nil {
		return result, err
	}
	if err := setPostgresCleanupTimeout(ctx, s); err != nil {
		return result, err
	}
	if err := s.exec(ctx, "BEGIN"); err != nil {
		return result, err
	}
	committed := false
	defer func() {
		if !committed {
			rollbackCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
			defer cancel()
			_ = s.exec(rollbackCtx, "ROLLBACK")
		}
	}()
	blocked, err := postgresQuotaBlocked(ctx, s, req.Database)
	if err != nil || !blocked {
		return result, fmt.Errorf("database is not hard blocked")
	}
	isolated, err := s.boolean(ctx, `SELECT EXISTS (
		SELECT FROM pg_catalog.pg_database d JOIN pg_catalog.pg_roles r ON r.oid=d.datdba
		WHERE d.datname=pg_catalog.current_database() AND r.rolname=$1 AND NOT r.rolcanlogin
	) AND NOT EXISTS (
		SELECT FROM pg_catalog.pg_stat_activity
		WHERE datname=pg_catalog.current_database() AND backend_type='client backend'
		AND pid<>pg_catalog.pg_backend_pid()
	) AND NOT EXISTS (
		SELECT FROM pg_catalog.pg_roles r WHERE r.rolcanlogin AND NOT r.rolsuper
		AND pg_catalog.has_database_privilege(r.oid, pg_catalog.current_database(), 'CONNECT')
	)`, roles[0])
	if err != nil || !isolated {
		return result, fmt.Errorf("database cleanup isolation could not be verified")
	}

	filter := ""
	args := []any{roles}
	if req.Table != "" {
		filter = " AND n.nspname=$2 AND c.relname=$3"
		args = append(args, req.Schema, req.Table)
	}
	if req.Operation == "vacuum" {
		filter += " AND c.relkind='r'"
	}
	measure := "0::bigint, 0::bigint"
	if req.Operation == "list" {
		measure = "pg_catalog.pg_total_relation_size(c.oid), GREATEST(0,c.reltuples)::bigint"
	}
	tables, err := s.cleanupTables(ctx, "SELECT c.oid::bigint,n.nspname,c.relname,r.rolname,"+measure+
		cleanupCatalog+filter+" ORDER BY n.nspname,c.relname", args...)
	if err != nil {
		return result, err
	}
	if req.Table != "" && len(tables) != 1 {
		return result, fmt.Errorf("cleanup target is outside managed ownership")
	}
	switch req.Operation {
	case "list":
		result.Tables = &tables
	case "drop", "truncate":
		if err := mutateCleanupTables(ctx, s, req, roles, tables[0]); err != nil {
			return result, err
		}
	}
	if err := s.exec(ctx, "COMMIT"); err != nil {
		return result, err
	}
	committed = true
	if req.Operation == "vacuum" {
		// PostgreSQL forbids VACUUM in a transaction. Use the same isolated
		// session under the tenant operation lock and the verified table owner.
		if err := vacuumCleanupTables(ctx, s, req, tables); err != nil {
			return result, err
		}
	}
	result.Bytes, err = s.number(ctx, "SELECT pg_catalog.pg_database_size(pg_catalog.current_database())")
	return result, err
}

func (t cleanupTable) identifier() string {
	return pgx.Identifier{t.Schema, t.Name}.Sanitize()
}

func mutateCleanupTables(ctx context.Context, s postgresCleanupSession, req postgresCleanupRequest, roles []string, target cleanupTable) error {
	tables := []cleanupTable{target}
	if req.Cascade {
		// Expand the FK closure explicitly. RESTRICT on the actual statement
		// makes a missed or newly added dependency fail closed.
		var err error
		tables, err = s.cleanupTables(ctx, `WITH RECURSIVE affected(oid) AS (
			SELECT $2::bigint::oid UNION
			SELECT f.conrelid FROM pg_catalog.pg_constraint f JOIN affected a ON f.confrelid=a.oid
			WHERE f.contype='f'
		), eligible AS (
			SELECT c.oid, n.nspname, c.relname, r.rolname`+cleanupCatalog+`
			AND c.oid IN (SELECT oid FROM affected)
		)
		SELECT oid::bigint,nspname,relname,rolname,0::bigint,0::bigint FROM eligible
		WHERE NOT EXISTS (SELECT oid FROM affected EXCEPT SELECT oid FROM eligible)
		ORDER BY oid`, roles, target.OID)
		if err != nil || len(tables) == 0 {
			return fmt.Errorf("cascade crosses managed ownership")
		}
	}
	names := make([]string, 0, len(tables))
	for _, t := range tables {
		if !validCleanupSchema(t.Schema) || !validCleanupName(t.Name) {
			return fmt.Errorf("unsupported cleanup identifier")
		}
		if err := s.exec(ctx, "LOCK TABLE ONLY "+t.identifier()+" IN ACCESS EXCLUSIVE MODE"); err != nil {
			return err
		}
		verified, err := s.boolean(ctx, "SELECT EXISTS (SELECT 1"+cleanupCatalog+`
			AND c.oid=$2::bigint::oid AND n.nspname=$3 AND c.relname=$4
			AND NOT EXISTS (SELECT FROM pg_catalog.pg_inherits i WHERE i.inhparent=c.oid)
			AND ($5 OR NOT EXISTS (SELECT FROM pg_catalog.pg_trigger t WHERE t.tgrelid=c.oid AND t.tgtype & 32 <> 0))
			)`, roles, t.OID, t.Schema, t.Name, req.Operation == "drop")
		if err != nil || !verified {
			return fmt.Errorf("cleanup target changed or has descendants or TRUNCATE triggers")
		}
		names = append(names, "ONLY "+t.identifier())
	}
	if err := setPostgresCleanupTimeout(ctx, s); err != nil {
		return err
	}
	if req.Operation == "drop" {
		return s.exec(ctx, "DROP TABLE "+target.identifier()+" RESTRICT")
	}
	return s.exec(ctx, "TRUNCATE TABLE "+strings.Join(names, ", ")+" RESTRICT")
}

func vacuumCleanupTables(ctx context.Context, s postgresCleanupSession, req postgresCleanupRequest, tables []cleanupTable) error {
	verb := "VACUUM "
	if req.Full {
		verb = "VACUUM (FULL) "
	}
	for _, table := range tables {
		if !validCleanupSchema(table.Schema) || !validCleanupName(table.Name) {
			return fmt.Errorf("unsupported cleanup identifier")
		}
		if err := s.exec(ctx, "SET ROLE "+pgx.Identifier{table.Owner}.Sanitize()); err != nil {
			return err
		}
		if err := setPostgresCleanupTimeout(ctx, s); err != nil {
			return err
		}
		if err := s.exec(ctx, verb+table.identifier()); err != nil {
			return err
		}
		if err := s.exec(ctx, "RESET ROLE"); err != nil {
			return err
		}
	}
	return nil
}

// Bound the statement on the server as well as the client so cancellation
// and a lost connection cannot leave VACUUM running through a window expiry.
func setPostgresCleanupTimeout(ctx context.Context, s postgresCleanupSession) error {
	timeout := 20 * time.Second
	if deadline, ok := ctx.Deadline(); ok {
		timeout = min(timeout, time.Until(deadline))
	}
	if timeout < time.Millisecond {
		return context.DeadlineExceeded
	}
	return s.exec(ctx, "SELECT pg_catalog.set_config('statement_timeout', $1, false)",
		fmt.Sprintf("%dms", timeout.Milliseconds()))
}
