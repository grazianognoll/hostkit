package jobs

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/emanuele/hostkit/backend/internal/storage/repository"
)

type DatabaseTarget struct {
	Kind string `json:"kind"`
	ID   int64  `json:"id"`
}

func (t DatabaseTarget) Input(ctx context.Context, store repository.Store, tenantID int64, action string) (map[string]any, error) {
	input := make(map[string]any)
	var engine string
	_, operation, _ := strings.Cut(action, "_")
	switch t.Kind {
	case "database":
		if operation != "create_database" && operation != "drop_database" {
			return nil, fmt.Errorf("invalid operation for database")
		}
		db, err := store.ManagedDatabases().ByID(ctx, t.ID)
		if err != nil || db.TenantID != tenantID {
			return nil, fmt.Errorf("database does not belong to tenant")
		}
		engine, input["db_name"] = db.Engine, db.DBName
	case "user":
		switch operation {
		case "create_user", "drop_user", "set_remote", "set_password":
		default:
			return nil, fmt.Errorf("invalid operation for database user")
		}
		user, err := store.ManagedDatabaseUsers().ByID(ctx, t.ID)
		if err != nil || user.TenantID != tenantID {
			return nil, fmt.Errorf("database user does not belong to tenant")
		}
		engine, input["username"] = user.Engine, user.Username
		if action == "mysql_create_user" || action == "mysql_set_remote" || action == "mysql_set_password" {
			input["remote_cidrs"] = strings.Fields(user.RemoteCIDRs)
		}
		if action == "mysql_set_remote" {
			var desired []map[string]any
			grants, err := store.ManagedDatabaseGrants().ListByUserID(ctx, t.ID)
			if err != nil {
				return nil, err
			}
			for _, g := range grants {
				op, err := store.DatabaseOperation(ctx, "grant", tenantID, g.ID)
				if err != nil {
					return nil, err
				}
				if op.Status != "active" {
					continue
				}
				db, err := store.ManagedDatabases().ByID(ctx, g.DatabaseID)
				if err != nil || db.TenantID != tenantID || db.Engine != "mysql" {
					return nil, fmt.Errorf("remote database grant does not match tenant and engine")
				}
				desired = append(desired, map[string]any{"db_name": db.DBName, "privilege": g.Privilege, "over_quota": db.Status == "over_quota"})
			}
			input["grants"] = desired
		}
	case "grant":
		if operation != "grant" && operation != "revoke" {
			return nil, fmt.Errorf("invalid operation for database grant")
		}
		g, err := store.ManagedDatabaseGrants().ByID(ctx, t.ID)
		if err != nil {
			return nil, fmt.Errorf("database grant unavailable")
		}
		db, err := store.ManagedDatabases().ByID(ctx, g.DatabaseID)
		if err != nil || db.TenantID != tenantID {
			return nil, fmt.Errorf("grant database does not belong to tenant")
		}
		user, err := store.ManagedDatabaseUsers().ByID(ctx, g.UserID)
		if err != nil || user.TenantID != tenantID || user.Engine != db.Engine {
			return nil, fmt.Errorf("grant user does not match database scope")
		}
		if strings.HasSuffix(action, "_grant") && ((db.Status != "active" && db.Status != "over_quota") || user.Status != "active") {
			return nil, fmt.Errorf("database and user must be active to grant access")
		}
		input["over_quota"] = db.Status == "over_quota"
		if db.Engine == "mysql" && operation == "grant" {
			input["remote_cidrs"] = strings.Fields(user.RemoteCIDRs)
		}
		engine, input["db_name"], input["username"], input["privilege"] = db.Engine, db.DBName, user.Username, g.Privilege
	default:
		return nil, fmt.Errorf("unknown managed database target")
	}
	if !strings.HasPrefix(action, engine+"_") {
		return nil, fmt.Errorf("job engine does not match database resource")
	}
	return input, nil
}

func DatabaseDeleting(action string) bool {
	return strings.Contains(action, "_drop_") || strings.HasSuffix(action, "_revoke")
}

func (w *Worker) scopeManagedDatabase(ctx context.Context, job repository.Job, tenant repository.Tenant, payload *JobPayload) error {
	t := payload.Database
	op, err := w.store.DatabaseOperation(ctx, t.Kind, tenant.ID, t.ID)
	if err != nil || op.LastJobID != job.ID || (op.Status != "provisioning" && op.Status != "deleting") {
		return fmt.Errorf("managed database operation is no longer pending")
	}
	fields, err := t.Input(ctx, w.store, tenant.ID, payload.Action)
	if err != nil {
		return err
	}
	var secret struct {
		Password string `json:"password"`
	}
	if err := json.Unmarshal(payload.Input, &secret); err != nil {
		return err
	}
	if secret.Password != "" {
		fields["password"] = secret.Password
	}
	for _, field := range []string{"db_name", "username"} {
		if value, ok := fields[field].(string); ok && (!strings.HasPrefix(value, tenant.SystemID+"_") || len(value) <= len(tenant.SystemID)+1) {
			return fmt.Errorf("managed database name does not match tenant prefix")
		}
	}
	payload.Input, err = json.Marshal(fields)
	return err
}

func (w *Worker) finishDatabase(ctx context.Context, job repository.Job, t DatabaseTarget, action string, status repository.JobStatus, detail, scrubbed string) error {
	if job.TenantID == nil {
		return fmt.Errorf("managed database job has no tenant")
	}
	tenantID := *job.TenantID
	return w.store.WithDatabaseTransaction(ctx, tenantID, func(ctx context.Context) error {
		op, err := w.store.DatabaseOperation(ctx, t.Kind, tenantID, t.ID)
		if errors.Is(err, sql.ErrNoRows) || (err == nil && op.LastJobID != job.ID) {
			message := "managed database operation is no longer current"
			return w.store.Jobs().Finish(ctx, job.ID, repository.JobFailed, scrubbed, &message)
		}
		if err != nil {
			return err
		}
		if status != repository.JobSucceeded {
			op.Status, op.LastError = "failed", detail
			err = w.store.SetDatabaseOperation(ctx, t.Kind, tenantID, t.ID, op)
		} else if DatabaseDeleting(action) {
			switch t.Kind {
			case "database":
				err = w.store.ManagedDatabases().DeleteByID(ctx, t.ID)
			case "user":
				user, loadErr := w.store.ManagedDatabaseUsers().ByID(ctx, t.ID)
				if loadErr != nil {
					return loadErr
				}
				if err := w.store.Drift().ClearCredentialReset(ctx, tenantID, user.Engine, "user:"+user.Username, user.Engine == "mysql"); err != nil {
					return err
				}
				err = w.store.ManagedDatabaseUsers().DeleteByID(ctx, t.ID)
			case "grant":
				err = w.store.ManagedDatabaseGrants().DeleteByID(ctx, t.ID)
			}
		} else {
			if t.Kind == "user" && (strings.HasSuffix(action, "_set_password") || strings.HasSuffix(action, "_create_user")) {
				if err := w.store.ManagedDatabaseUsers().ClearCredentialReset(ctx, tenantID, t.ID); err != nil {
					return err
				}
				user, err := w.store.ManagedDatabaseUsers().ByID(ctx, t.ID)
				if err != nil {
					return err
				}
				if err := w.store.Drift().ClearCredentialReset(ctx, tenantID, user.Engine, "user:"+user.Username, user.Engine == "mysql"); err != nil {
					return err
				}
			}
			op.Status, op.LastError = "active", ""
			err = w.store.SetDatabaseOperation(ctx, t.Kind, tenantID, t.ID, op)
		}
		if err != nil {
			return err
		}
		return w.store.Jobs().Finish(ctx, job.ID, status, scrubbed, &detail)
	})
}

func DatabaseUserRequiresReset(resets map[string]bool, username string) bool {
	key := "user:" + username
	for resource := range resets {
		if resource == key || strings.HasPrefix(resource, key+"@") {
			return true
		}
	}
	return false
}
