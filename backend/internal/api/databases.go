package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/emanuele/hostkit/backend/internal/jobs"
	"github.com/emanuele/hostkit/backend/internal/storage/repository"
)

func (s *Server) handleMeDatabases(w http.ResponseWriter, r *http.Request) {
	s.handleDatabaseResource(w, r, "database")
}

func (s *Server) handleMeDatabaseUsers(w http.ResponseWriter, r *http.Request) {
	s.handleDatabaseResource(w, r, "user")
}

func (s *Server) handleMeDatabaseGrants(w http.ResponseWriter, r *http.Request) {
	s.handleDatabaseResource(w, r, "grant")
}

type databaseRequest struct {
	Name        string   `json:"name"`
	Engine      string   `json:"engine"`
	SizeLimitMB int      `json:"size_limit_mb"`
	Password    string   `json:"password"`
	DatabaseID  int64    `json:"database_id"`
	UserID      int64    `json:"user_id"`
	Privilege   string   `json:"privilege"`
	RemoteCIDRs []string `json:"remote_cidrs"`
}

type databaseRequestError struct {
	message string
	status  int
}

func (e databaseRequestError) Error() string { return e.message }

func (s *Server) handleDatabaseResource(w http.ResponseWriter, r *http.Request, kind string) {
	ctx := r.Context()
	user := principalFromContext(ctx).User
	if user.TenantID == nil || !s.tenantHasFeature(ctx, *user.TenantID, "mysql") {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "database management is disabled for this tenant"})
		return
	}
	tenant, err := s.store.Tenants().ByID(ctx, *user.TenantID)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "load tenant failed"})
		return
	}
	if r.Method == http.MethodGet {
		data, err := s.listDatabaseResources(ctx, tenant, kind)
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "list database resources failed"})
			return
		}
		writeJSON(w, http.StatusOK, data)
		return
	}

	var req databaseRequest
	var id int64
	switch r.Method {
	case http.MethodPost:
		err = decodeJSON(r, s.cfg.MaxBodyBytes, &req)
	case http.MethodDelete, http.MethodPatch, http.MethodPut:
		id, err = strconv.ParseInt(r.URL.Query().Get(kind+"_id"), 10, 64)
		if err == nil && id <= 0 {
			err = fmt.Errorf("invalid resource ID")
		}
		if err == nil && (r.Method == http.MethodPatch || r.Method == http.MethodPut) {
			err = decodeJSON(r, s.cfg.MaxBodyBytes, &req)
		}
	default:
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid database request"})
		return
	}
	var limit int
	var job repository.Job
	var item any
	err = s.store.WithDatabaseTransaction(ctx, tenant.ID, func(ctx context.Context) error {
		if r.Method == http.MethodDelete {
			used, err := s.store.WordPress().StagingUsesDatabase(ctx, tenant.ID, kind, id)
			if err != nil {
				return err
			}
			if used {
				return databaseRequestError{"Remove the WordPress staging link before deleting its database resources", 409}
			}
		}
		target := jobs.DatabaseTarget{Kind: kind, ID: id}
		var action string
		var err error
		switch r.Method {
		case http.MethodPost:
			limits, loadErr := s.loadPlanLimits(ctx, tenant.ID)
			if loadErr != nil {
				return loadErr
			}
			limit = limits.Get("max_databases")
			target.ID, action, item, err = s.createDatabaseResource(ctx, tenant, kind, req, limits)
		case http.MethodPut:
			if kind != "user" {
				return databaseRequestError{"remote access settings apply to database users", http.StatusMethodNotAllowed}
			}
			action, err = s.setMySQLRemoteSources(ctx, tenant.ID, id, req.RemoteCIDRs)
		case http.MethodDelete, http.MethodPatch:
			if r.Method == http.MethodPatch && kind == "user" && req.Password != "" {
				dbUser, loadErr := s.store.ManagedDatabaseUsers().ByID(ctx, id)
				if loadErr != nil || dbUser.TenantID != tenant.ID {
					return databaseRequestError{"database user not found", http.StatusNotFound}
				}
				if dbUser.Status == "active" {
					resets, err := s.store.Drift().CredentialResets(ctx, tenant.ID, dbUser.Engine)
					if err != nil {
						return err
					}
					if !dbUser.CredentialsResetRequired && !jobs.DatabaseUserRequiresReset(resets, dbUser.Username) {
						return databaseRequestError{"database user does not require a password reset", http.StatusConflict}
					}
					action = dbUser.Engine + "_set_password"
				}
			}
			if action == "" {
				action, err = s.nextDatabaseAction(ctx, tenant.ID, target, r.Method == http.MethodPatch)
			}
		}
		if err != nil || isV1DryRun(ctx) {
			return err
		}
		input, err := target.Input(ctx, s.store, tenant.ID, action)
		if err != nil {
			return databaseRequestError{err.Error(), http.StatusConflict}
		}
		if strings.HasSuffix(action, "_set_password") || strings.HasSuffix(action, "_create_user") || (action == "mysql_set_remote" && len(input["remote_cidrs"].([]string)) != 0) {
			if len(req.Password) < 8 || len(req.Password) > 1024 || !utf8.ValidString(req.Password) || strings.ContainsRune(req.Password, 0) {
				return databaseRequestError{"password must contain 8–1024 bytes of valid password text", http.StatusBadRequest}
			}
			input["password"] = req.Password
		}
		raw, err := json.Marshal(input)
		if err != nil {
			return err
		}
		job, err = s.enqueueAgentJob(ctx, user, &tenant.ID, jobs.JobPayload{Action: action, Input: raw, Database: &target})
		if err != nil {
			return err
		}
		status := "provisioning"
		if jobs.DatabaseDeleting(action) {
			status = "deleting"
		}
		return s.store.SetDatabaseOperation(ctx, kind, tenant.ID, target.ID, repository.DatabaseOperation{Status: status, LastJobID: job.ID})
	})
	if err != nil {
		var requestError databaseRequestError
		switch {
		case errors.As(err, &requestError):
			writeJSON(w, requestError.status, map[string]string{"error": requestError.message})
		case errors.Is(err, sql.ErrNoRows):
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "database resource not found"})
		case errors.Is(err, repository.ErrDatabaseLimit):
			writeJSON(w, http.StatusForbidden, map[string]string{"error": fmt.Sprintf("database limit reached (%d)", limit)})
		default:
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "queue database operation failed"})
		}
		return
	}
	if isV1DryRun(ctx) {
		writeJSON(w, 200, map[string]any{kind: item})
		return
	}
	_ = s.audit(ctx, &user, "me."+kind+".queue", fmt.Sprintf("job:%d", job.ID), "success", "{}")
	writeJSON(w, http.StatusAccepted, map[string]any{kind: item, "job_id": job.ID})
}

func (s *Server) createDatabaseResource(ctx context.Context, tenant repository.Tenant, kind string, req databaseRequest, limits planLimits) (int64, string, any, error) {
	if kind == "grant" {
		db, err := s.store.ManagedDatabases().ByID(ctx, req.DatabaseID)
		if err != nil || db.TenantID != tenant.ID {
			return 0, "", nil, sql.ErrNoRows
		}
		user, err := s.store.ManagedDatabaseUsers().ByID(ctx, req.UserID)
		if err != nil || user.TenantID != tenant.ID {
			return 0, "", nil, sql.ErrNoRows
		}
		if db.Engine != user.Engine || (db.Status != "active" && db.Status != "over_quota") || user.Status != "active" {
			return 0, "", nil, databaseRequestError{"select an active database and user of the same engine", http.StatusConflict}
		}
		privilege := strings.ToUpper(strings.TrimSpace(req.Privilege))
		if privilege == "" {
			privilege = "ALL"
		}
		switch privilege {
		case "ALL", "SELECT", "INSERT", "UPDATE", "DELETE":
		case "CREATE", "DROP", "ALTER":
			if db.Engine != "mysql" {
				return 0, "", nil, databaseRequestError{"privilege is unsupported for PostgreSQL", http.StatusBadRequest}
			}
		default:
			return 0, "", nil, databaseRequestError{"invalid database privilege", http.StatusBadRequest}
		}
		item, err := s.store.ManagedDatabaseGrants().Create(ctx, repository.ManagedDatabaseGrant{
			DatabaseID: db.ID, UserID: user.ID, Privilege: privilege, Status: "provisioning",
		})
		return item.ID, db.Engine + "_grant", item, err
	}

	engine := req.Engine
	if engine == "" {
		engine = "mysql"
	}
	if engine != "mysql" && engine != "postgres" {
		return 0, "", nil, databaseRequestError{"invalid database engine", http.StatusBadRequest}
	}
	suffix := strings.ToLower(strings.TrimSpace(req.Name))
	name := tenant.SystemID + "_" + suffix
	maxName := 63
	if engine == "mysql" {
		maxName = 64
		if kind == "user" {
			maxName = 32
		}
	}
	if !mysqlResourceSuffix.MatchString(suffix) || len(name) > maxName {
		return 0, "", nil, databaseRequestError{"invalid database resource name suffix", http.StatusBadRequest}
	}
	if kind == "user" {
		if engine != "mysql" && len(req.RemoteCIDRs) != 0 {
			return 0, "", nil, databaseRequestError{"remote access is available for MySQL only", http.StatusBadRequest}
		}
		cidrs, err := validateRemoteSources(req.RemoteCIDRs)
		if err != nil {
			return 0, "", nil, databaseRequestError{err.Error(), http.StatusBadRequest}
		}
		existing, err := s.store.ManagedDatabaseUsers().ListByTenantID(ctx, tenant.ID)
		if err != nil {
			return 0, "", nil, err
		}
		if limit := limits.Get("max_database_users"); len(existing) >= limit {
			return 0, "", nil, databaseRequestError{fmt.Sprintf("database user limit reached (%d)", limit), http.StatusForbidden}
		}
		item, err := s.store.ManagedDatabaseUsers().Create(ctx, repository.ManagedDatabaseUser{
			TenantID: tenant.ID, Username: name, Engine: engine, Status: "provisioning", RemoteCIDRs: strings.Join(cidrs, " "),
		})
		return item.ID, engine + "_create_user", item, err
	}
	limit := limits.Get("max_databases")
	if limit <= 0 {
		return 0, "", nil, repository.ErrDatabaseLimit
	}
	sizeCap := limits.Get("max_database_size_mb")
	if req.SizeLimitMB > sizeCap {
		return 0, "", nil, databaseRequestError{fmt.Sprintf("database size exceeds plan limit (%d MiB)", sizeCap), http.StatusBadRequest}
	}
	if req.SizeLimitMB <= 0 {
		req.SizeLimitMB = min(256, sizeCap)
	}
	item := repository.ManagedDatabase{
		TenantID: tenant.ID, DBName: name, Engine: engine, SizeLimitMB: req.SizeLimitMB, Status: "provisioning",
	}
	existing, err := s.store.ManagedDatabases().ListByTenantID(ctx, tenant.ID)
	if err != nil {
		return 0, "", nil, err
	}
	if len(existing) >= limit {
		return 0, "", nil, repository.ErrDatabaseLimit
	}
	for _, db := range existing {
		if db.DBName == name {
			return 0, "", nil, databaseRequestError{"database already exists", http.StatusConflict}
		}
	}
	if isV1DryRun(ctx) {
		return 0, "", item, nil
	}

	item, err = s.store.ManagedDatabases().CreateWithinLimit(ctx, item, limit)
	return item.ID, engine + "_create_database", item, err
}

func (s *Server) nextDatabaseAction(ctx context.Context, tenantID int64, target jobs.DatabaseTarget, retry bool) (string, error) {
	op, err := s.store.DatabaseOperation(ctx, target.Kind, tenantID, target.ID)
	if err != nil {
		return "", err
	}
	if op.Status == "provisioning" || op.Status == "deleting" {
		return "", databaseRequestError{"another operation is pending for this resource", http.StatusConflict}
	}
	if retry {
		if op.Status != "failed" || op.LastJobID == 0 {
			return "", databaseRequestError{"only failed operations can be retried", http.StatusConflict}
		}
		job, err := s.store.Jobs().ByID(ctx, op.LastJobID)
		var payload jobs.JobPayload
		if err != nil || job.TenantID == nil || *job.TenantID != tenantID || (job.Status != repository.JobFailed && job.Status != repository.JobDead) ||
			json.Unmarshal([]byte(job.Payload), &payload) != nil || payload.Database == nil || *payload.Database != target {
			return "", fmt.Errorf("failed operation unavailable")
		}
		return payload.Action, nil
	}
	conflict := databaseRequestError{"remove dependent database grants first", http.StatusConflict}
	switch target.Kind {
	case "database":
		db, err := s.store.ManagedDatabases().ByID(ctx, target.ID)
		if err != nil {
			return "", err
		}
		grants, err := s.store.ManagedDatabaseGrants().ListByDatabaseID(ctx, target.ID)
		if err != nil {
			return "", err
		}
		if len(grants) != 0 {
			return "", conflict
		}
		return db.Engine + "_drop_database", nil
	case "user":
		user, err := s.store.ManagedDatabaseUsers().ByID(ctx, target.ID)
		if err != nil {
			return "", err
		}
		grants, err := s.store.ManagedDatabaseGrants().ListByUserID(ctx, target.ID)
		if err != nil {
			return "", err
		}
		if len(grants) != 0 {
			return "", conflict
		}
		return user.Engine + "_drop_user", nil
	default:
		grant, err := s.store.ManagedDatabaseGrants().ByID(ctx, target.ID)
		if err != nil {
			return "", err
		}
		db, err := s.store.ManagedDatabases().ByID(ctx, grant.DatabaseID)
		if err != nil {
			return "", err
		}
		return db.Engine + "_revoke", nil
	}
}

func (s *Server) listDatabaseResources(ctx context.Context, tenant repository.Tenant, kind string) (map[string]any, error) {
	if kind == "user" {
		users, err := s.store.ManagedDatabaseUsers().ListByTenantID(ctx, tenant.ID)
		if err != nil {
			return nil, err
		}
		for _, engine := range []string{"mysql", "postgres"} {
			resets, err := s.store.Drift().CredentialResets(ctx, tenant.ID, engine)
			if err != nil {
				return nil, err
			}
			for i := range users {
				if users[i].Engine == engine {
					users[i].CredentialsResetRequired = users[i].CredentialsResetRequired || jobs.DatabaseUserRequiresReset(resets, users[i].Username)
				}
			}
		}
		return map[string]any{"users": users, "prefix": tenant.SystemID + "_", "mysql_remote_enabled": os.Getenv("HOSTKIT_MYSQL_REMOTE_ENABLED") == "1"}, err
	}
	dbs, err := s.store.ManagedDatabases().ListByTenantID(ctx, tenant.ID)
	if err != nil {
		return nil, err
	}
	if kind == "database" {
		return map[string]any{"databases": dbs, "prefix": tenant.SystemID + "_"}, err
	}
	var grants []repository.ManagedDatabaseGrant
	for _, db := range dbs {
		items, err := s.store.ManagedDatabaseGrants().ListByDatabaseID(ctx, db.ID)
		if err != nil {
			return nil, err
		}
		grants = append(grants, items...)
	}
	return map[string]any{"grants": grants}, nil
}
