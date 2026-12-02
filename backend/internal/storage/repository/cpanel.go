package repository

import (
	"context"
	"database/sql"
	"encoding/json"
	"time"
)

type CPanelImport struct {
	RestoreReport json.RawMessage `json:"restore_report,omitempty"`
	JobStatus     JobStatus       `json:"job_status,omitempty"`
	UserID        *int64          `json:"user_id,omitempty"`
	Checkpoint    int             `json:"checkpoint"`
	Websites      string          `json:"-"`
	ID            string          `json:"id"`
	TenantID      *int64          `json:"tenant_id,omitempty"`
	JobID         *int64          `json:"job_id,omitempty"`
	Plan          json.RawMessage `json:"plan,omitempty"`
	Status        string          `json:"status"`
	CreatedAt     time.Time       `json:"created_at"`
}

type CPanelImports interface {
	ForeignDNSName(context.Context, int64, string) (bool, error)
	DNSCutover(context.Context, string, string) (string, []byte, error)
	ReserveDNSCutover(context.Context, string, string, []byte) error
	FinishDNSCutover(context.Context, string, string, string, string) error
	Create(context.Context, CPanelImport, *int64) error
	ByID(context.Context, string) (CPanelImport, error)
	List(context.Context) ([]CPanelImport, error)
	Cancel(context.Context, string) error
	Lock(context.Context, string) error
	Reserve(context.Context, string, int64) error
	Queue(context.Context, string, int64, int64, int64, string, string) error
	Advance(context.Context, string, Job, int) error
	SetRestoreReport(context.Context, string, string) error
	HostnameExists(context.Context, string) (bool, error)
}

type SQLCPanelImports struct{ DB *sql.DB }

func (r SQLCPanelImports) Create(ctx context.Context, item CPanelImport, actorID *int64) error {
	_, err := DatabaseConn(ctx, r.DB).ExecContext(ctx, "INSERT INTO cpanel_imports(id, actor_id, plan, status) VALUES ($1,$2,$3,'planned')",
		item.ID, actorID, string(item.Plan))
	return err
}

func (r SQLCPanelImports) ByID(ctx context.Context, id string) (CPanelImport, error) {
	var item CPanelImport
	var plan, report string
	err := DatabaseConn(ctx, r.DB).QueryRowContext(ctx, "SELECT id,tenant_id,user_id,job_id,plan,status,created_at,checkpoint,websites,restore_report FROM cpanel_imports WHERE id=$1", id).
		Scan(&item.ID, &item.TenantID, &item.UserID, &item.JobID, &plan, &item.Status, &item.CreatedAt, &item.Checkpoint, &item.Websites, &report)
	item.Plan = json.RawMessage(plan)
	item.RestoreReport = json.RawMessage(report)
	return item, err
}

func (r SQLCPanelImports) List(ctx context.Context) ([]CPanelImport, error) {
	rows, err := r.DB.QueryContext(ctx, `SELECT i.id,i.tenant_id,i.job_id,i.status,i.created_at,COALESCE(j.status,'')
		FROM cpanel_imports i LEFT JOIN jobs j ON j.id=i.job_id ORDER BY i.created_at DESC, i.id DESC LIMIT 100`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := make([]CPanelImport, 0)
	for rows.Next() {
		var item CPanelImport
		if err := rows.Scan(&item.ID, &item.TenantID, &item.JobID, &item.Status, &item.CreatedAt, &item.JobStatus); err != nil {
			return nil, err
		}
		items = append(items, item)
	}
	return items, rows.Err()
}

func (r SQLCPanelImports) Cancel(ctx context.Context, id string) error {
	result, err := DatabaseConn(ctx, r.DB).ExecContext(ctx, "UPDATE cpanel_imports SET status='canceled' WHERE id=$1 AND status IN ('planned','queued','canceled')", id)
	if err != nil {
		return err
	}
	count, err := result.RowsAffected()
	if err == nil && count == 0 {
		return sql.ErrNoRows
	}
	return err
}

func (r SQLCPanelImports) HostnameExists(ctx context.Context, hostname string) (bool, error) {
	var found bool
	err := DatabaseConn(ctx, r.DB).QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM domains WHERE LOWER(hostname)=$1)
		OR EXISTS(SELECT 1 FROM mailcow_domains WHERE LOWER(domain_name)=$1)`, hostname).Scan(&found)
	return found, err
}

// Reserve locks the plan against concurrent confirmation or cancellation until
// the tenant, draft sites and job can be committed together.
func (r SQLCPanelImports) Reserve(ctx context.Context, id string, actor int64) error {
	return DatabaseConn(ctx, r.DB).QueryRowContext(ctx,
		"UPDATE cpanel_imports SET actor_id=$2 WHERE id=$1 AND status='planned' RETURNING id", id, actor).Scan(&id)
}

func (r SQLCPanelImports) Queue(ctx context.Context, id string, tenant, user, job int64, websites, plan string) error {
	return DatabaseConn(ctx, r.DB).QueryRowContext(ctx,
		"UPDATE cpanel_imports SET tenant_id=$2, user_id=$3, job_id=$4, websites=$5, plan=$6, status='queued' WHERE id=$1 AND status='planned' RETURNING id",
		id, tenant, user, job, websites, plan).Scan(&id)
}

func (r SQLCPanelImports) Advance(ctx context.Context, id string, job Job, checkpoint int) error {
	return DatabaseConn(ctx, r.DB).QueryRowContext(ctx, `UPDATE cpanel_imports SET checkpoint=$3
		WHERE id=$1 AND job_id=$2 AND checkpoint=$3-1
		AND EXISTS(SELECT 1 FROM jobs WHERE id=$2 AND status='running' AND worker_id=$4)
		RETURNING id`, id, job.ID, checkpoint, job.WorkerID).Scan(&id)
}

func (r SQLCPanelImports) Lock(ctx context.Context, id string) error {
	return DatabaseConn(ctx, r.DB).QueryRowContext(ctx,
		"UPDATE cpanel_imports SET status=status WHERE id=$1 RETURNING id", id).Scan(&id)
}

func (r SQLCPanelImports) SetRestoreReport(ctx context.Context, id, report string) error {
	return DatabaseConn(ctx, r.DB).QueryRowContext(ctx,
		"UPDATE cpanel_imports SET restore_report=$2 WHERE id=$1 RETURNING id", id, report).Scan(&id)
}

func (r SQLCPanelImports) DNSCutover(ctx context.Context, id, zone string) (status string, snapshot []byte, err error) {
	err = DatabaseConn(ctx, r.DB).QueryRowContext(ctx, "SELECT status,snapshot FROM cpanel_dns_cutovers WHERE import_id=$1 AND zone=$2", id, zone).Scan(&status, &snapshot)
	return
}

func (r SQLCPanelImports) ReserveDNSCutover(ctx context.Context, id, zone string, snapshot []byte) error {
	return jobUpdated(DatabaseConn(ctx, r.DB).ExecContext(ctx, `INSERT INTO cpanel_dns_cutovers(import_id,zone,status,snapshot) VALUES($1,$2,'pending',$3)
		ON CONFLICT(import_id,zone) DO UPDATE SET status='pending',snapshot=excluded.snapshot WHERE cpanel_dns_cutovers.status='rolled_back'`, id, zone, string(snapshot)))
}

func (r SQLCPanelImports) FinishDNSCutover(ctx context.Context, id, zone, from, to string) error {
	return jobUpdated(DatabaseConn(ctx, r.DB).ExecContext(ctx, `UPDATE cpanel_dns_cutovers SET status=$4 WHERE import_id=$1 AND zone=$2 AND status=$3`, id, zone, from, to))
}

func (r SQLCPanelImports) ForeignDNSName(ctx context.Context, tenantID int64, hostname string) (bool, error) {
	var found bool
	err := DatabaseConn(ctx, r.DB).QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM domains d JOIN sites s ON d.site_id=s.id WHERE LOWER(d.hostname)=$1 AND s.tenant_id<>$2 AND d.active AND d.verified AND d.verification_status='verified' AND d.proof_missing_since=0)
		OR EXISTS(SELECT 1 FROM mailcow_domains WHERE LOWER(domain_name)=$1 AND tenant_id<>$2)`, hostname, tenantID).Scan(&found)
	return found, err
}
