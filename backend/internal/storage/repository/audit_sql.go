package repository

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

type SQLAudit struct {
	DB       *sql.DB
	Postgres bool
}

type AuditFilter struct {
	TenantID, ActorID, BeforeID *int64
	Action                      string
	Since, Until                *time.Time
	Limit                       int
}

const auditColumns = "id,actor_id,actor_role,tenant_id,action,target,result,metadata,created_at,ip,user_agent,request_id"

func scanAudit(row interface{ Scan(...any) error }) (AuditLog, error) {
	var a AuditLog
	err := row.Scan(&a.ID, &a.ActorID, &a.ActorRole, &a.TenantID, &a.Action, &a.Target, &a.Result, &a.Metadata, &a.CreatedAt, &a.IP, &a.UserAgent, &a.RequestID)
	if err == nil {
		var metadata struct {
			ViaAPIKey *AuditAPIKey `json:"via_api_key"`
		}
		if json.Unmarshal([]byte(a.Metadata), &metadata) == nil {
			a.ViaAPIKey = metadata.ViaAPIKey
		}
	}
	return a, err
}

func (r SQLAudit) Create(ctx context.Context, a AuditLog) (AuditLog, error) {
	return scanAudit(DatabaseConn(ctx, r.DB).QueryRowContext(ctx, `INSERT INTO audit_logs
		(actor_id,actor_role,tenant_id,action,target,result,metadata,ip,user_agent,request_id)
		VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10) RETURNING `+auditColumns,
		a.ActorID, a.ActorRole, a.TenantID, a.Action, a.Target, a.Result, a.Metadata, a.IP, a.UserAgent, a.RequestID))
}

func (r SQLAudit) ListRecent(ctx context.Context, limit int) ([]AuditLog, error) {
	return r.List(ctx, AuditFilter{Limit: limit})
}

func (r SQLAudit) List(ctx context.Context, f AuditFilter) ([]AuditLog, error) {
	var args []any
	var conditions []string
	add := func(clause string, arg any) {
		args = append(args, arg)
		conditions = append(conditions, fmt.Sprintf("%s $%d", clause, len(args)))
	}
	if f.TenantID != nil {
		add("tenant_id =", *f.TenantID)
	}
	if f.ActorID != nil {
		add("actor_id =", *f.ActorID)
	}
	if f.BeforeID != nil {
		add("id <", *f.BeforeID)
	}
	if f.Action != "" {
		add("action =", f.Action)
	}
	if f.Since != nil {
		add("created_at >=", r.timestamp(*f.Since))
	}
	if f.Until != nil {
		add("created_at <", r.timestamp(*f.Until))
	}
	query := "SELECT " + auditColumns + " FROM audit_logs"
	if len(conditions) > 0 {
		query += " WHERE " + strings.Join(conditions, " AND ")
	}
	args = append(args, f.Limit)
	rows, err := r.DB.QueryContext(ctx, query+fmt.Sprintf(" ORDER BY id DESC LIMIT $%d", len(args)), args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := make([]AuditLog, 0)
	for rows.Next() {
		a, err := scanAudit(rows)
		if err != nil {
			return nil, err
		}
		items = append(items, a)
	}
	return items, rows.Err()
}

func (r SQLAudit) timestamp(t time.Time) any {
	if r.Postgres {
		return t
	}
	return t.UTC().Format("2006-01-02 15:04:05")
}

func (r SQLAudit) DeleteOlderThanDays(ctx context.Context, days int) (int64, error) {
	if days < 1 {
		return 0, fmt.Errorf("audit retention must be positive")
	}
	result, err := r.DB.ExecContext(ctx, "DELETE FROM audit_logs WHERE created_at < $1", r.timestamp(time.Now().UTC().AddDate(0, 0, -days)))
	if err != nil {
		return 0, err
	}
	return result.RowsAffected()
}
