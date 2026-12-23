package repository

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

const TenantDeletionJob = "tenant_deletion"
const TenantBackupExpiryJob = "tenant_backup_expiry"

var ErrTenantDeletionConflict = errors.New("tenant deletion is already in progress or complete")
var ErrTenantConfirmation = errors.New("confirmation must include true and the exact customer name")

func TenantDeleting(status string) bool {
	return status == "deleting" || status == "deletion_failed" || status == "deleted"
}

type TenantDeletion struct {
	JobID           int64    `json:"job_id"`
	Name            string   `json:"name"`
	Backups         string   `json:"backups"`
	Completed       []string `json:"completed"`
	FailedStep      string   `json:"failed_step,omitempty"`
	BackupsExpireAt int64    `json:"backups_expire_at,omitempty"`
	BackupsPurgedAt int64    `json:"backups_purged_at,omitempty"`
	ReservedUntil   int64    `json:"reserved_until,omitempty"`
}

type DeletionRepository interface {
	Get(context.Context, int64) (TenantDeletion, error)
	Inventory(context.Context, int64) (map[string][]string, error)
	DeleteCron(context.Context, Job) error
	DeleteNotifications(context.Context, Job, int64) (bool, error)
	CPanelImports(context.Context, int64) ([]string, error)
	Begin(context.Context, int64, int64, string, string) (TenantDeletion, error)
	Record(context.Context, Job, TenantDeletion) error
	Finalize(context.Context, Job, TenantDeletion, int64) error
	ScheduleBackupExpiry(context.Context, int64) error
	FinishBackupExpiry(context.Context, Job, int64) error
}

type SQLDeletion struct {
	DB       *sql.DB
	Postgres bool
}

func (r SQLDeletion) Get(ctx context.Context, id int64) (TenantDeletion, error) {
	var d TenantDeletion
	var completed string
	err := DatabaseConn(ctx, r.DB).QueryRowContext(ctx, `SELECT job_id,original_name,backups,completed,failed_step,reserved_until,backups_expire_at,backups_purged_at
		FROM tenant_deletions WHERE tenant_id=$1`, id).Scan(&d.JobID, &d.Name, &d.Backups, &completed, &d.FailedStep, &d.ReservedUntil, &d.BackupsExpireAt, &d.BackupsPurgedAt)
	if err == nil {
		err = json.Unmarshal([]byte(completed), &d.Completed)
	}
	return d, err
}

func (r SQLDeletion) Begin(ctx context.Context, id, actor int64, name, backups string) (TenantDeletion, error) {
	var d TenantDeletion
	err := DatabaseTransaction(ctx, r.DB, id, r.Postgres, func(ctx context.Context) error {
		db := DatabaseConn(ctx, r.DB)
		var current, status string
		if err := db.QueryRowContext(ctx, "SELECT client_name,status FROM tenants WHERE id=$1", id).Scan(&current, &status); err != nil {
			return err
		}
		if name != current {
			return ErrTenantConfirmation
		}
		queue := SQLJobs{DB: r.DB, Postgres: r.Postgres}
		if status == "deletion_failed" {
			var err error
			d, err = r.Get(ctx, id)
			if err != nil {
				return err
			}
			if d.Backups != backups {
				return ErrTenantDeletionConflict
			}
			if err := queue.ChangeJob(ctx, Job{ID: d.JobID}, JobPending, ""); err != nil {
				return err
			}
		} else {
			if TenantDeleting(status) {
				return ErrTenantDeletionConflict
			}
			job, err := queue.Create(ctx, Job{Type: TenantDeletionJob, ActorID: actor, TenantID: &id, Status: JobPending, Payload: `{"action":"tenant_deletion","input":{}}`})
			if err != nil {
				return err
			}
			d = TenantDeletion{JobID: job.ID, Name: name, Backups: backups, Completed: []string{}}
			if _, err := db.ExecContext(ctx, "INSERT INTO tenant_deletions(tenant_id,job_id,original_name,backups) VALUES($1,$2,$3,$4)", id, job.ID, name, backups); err != nil {
				return err
			}
		}
		for _, query := range []string{
			"UPDATE tenants SET status='deleting',updated_at=CURRENT_TIMESTAMP WHERE id=$1",
			"UPDATE users SET status='disabled' WHERE tenant_id=$1",
			"DELETE FROM sessions WHERE user_id IN (SELECT id FROM users WHERE tenant_id=$1)",
			"DELETE FROM api_keys WHERE tenant_id=$1",
		} {
			if _, err := db.ExecContext(ctx, query, id); err != nil {
				return err
			}
		}
		_, err := (SQLAudit{DB: r.DB, Postgres: r.Postgres}).Create(ctx, AuditLog{ActorID: actor, ActorRole: RoleAdmin, TenantID: &id, Action: "tenant.deletion.requested", Target: fmt.Sprintf("job:%d", d.JobID), Result: "queued", Metadata: "{}"})
		return err
	})
	return d, err
}

func (r SQLDeletion) fence(ctx context.Context, job Job) error {
	return jobUpdated(DatabaseConn(ctx, r.DB).ExecContext(ctx, `UPDATE jobs SET updated_at=CURRENT_TIMESTAMP
		WHERE id=$1 AND tenant_id=$2 AND type=$4 AND status='running' AND worker_id=$3`, job.ID, *job.TenantID, job.WorkerID, job.Type))
}

func (r SQLDeletion) Record(ctx context.Context, job Job, d TenantDeletion) error {
	return DatabaseTransaction(ctx, r.DB, *job.TenantID, r.Postgres, func(ctx context.Context) error {
		if err := r.fence(ctx, job); err != nil {
			return err
		}
		db := DatabaseConn(ctx, r.DB)
		raw, err := json.Marshal(d.Completed)
		if err != nil {
			return err
		}
		if _, err = db.ExecContext(ctx, "UPDATE tenant_deletions SET completed=$1,failed_step=$2 WHERE tenant_id=$3 AND job_id=$4", string(raw), d.FailedStep, *job.TenantID, job.ID); err != nil {
			return err
		}
		step, result := d.FailedStep, "failed"
		if step == "" {
			if len(d.Completed) == 0 {
				return ErrJobChanged
			}
			step, result = d.Completed[len(d.Completed)-1], "success"
		} else {
			if _, err = db.ExecContext(ctx, "UPDATE tenants SET status='deletion_failed' WHERE id=$1", *job.TenantID); err != nil {
				return err
			}
			if err = (SQLJobs{DB: r.DB, Postgres: r.Postgres}).Finish(WithJobOwner(ctx, job), job.ID, JobDead, job.Payload, &step); err != nil {
				return err
			}
		}
		_, err = (SQLAudit{DB: r.DB, Postgres: r.Postgres}).Create(ctx, AuditLog{ActorID: job.ActorID, ActorRole: "worker", TenantID: job.TenantID, Action: "tenant.deletion." + strings.ReplaceAll(step, " ", "_"), Target: fmt.Sprintf("job:%d", job.ID), Result: result, Metadata: "{}"})
		return err
	})
}

type deletionResource struct{ label, table, predicate, item string }

func (r SQLDeletion) CPanelImports(ctx context.Context, id int64) ([]string, error) {
	return r.resourceNames(ctx, id, deletionResource{"cPanel imports", "cpanel_imports", "tenant_id=$1", "id"})
}

var deletionResources = []deletionResource{
	{"WordPress staging links", "wordpress_staging", "tenant_id=$1", "staging_site_id"},
	{"cPanel pulls", "cpanel_pulls", "import_id IN (SELECT id FROM cpanel_imports WHERE tenant_id=$1) OR job_id IN (SELECT id FROM jobs WHERE tenant_id=$1)", "job_id"},
	{"cPanel imports and cutovers", "cpanel_imports", "tenant_id=$1", "id"},
	{"deployments", "site_deployments", "site_id IN (SELECT id FROM sites WHERE tenant_id=$1)", "job_id"},
	{"releases", "site_releases", "site_id IN (SELECT id FROM sites WHERE tenant_id=$1)", "number"},
	{"deploy credentials", "deploy_credentials", "site_id IN (SELECT id FROM sites WHERE tenant_id=$1)", "site_id"},
	{"deploy hooks", "deploy_hooks", "site_id IN (SELECT id FROM sites WHERE tenant_id=$1)", "site_id"},
	{"environment variable names", "site_environment", "site_id IN (SELECT id FROM sites WHERE tenant_id=$1)", "name"},
	{"domain claims and verification", "domains", "site_id IN (SELECT id FROM sites WHERE tenant_id=$1)", "hostname"},
	{"manual DNS instructions", "manual_dns_records", "domain_id IN (SELECT d.id FROM domains d JOIN sites s ON d.site_id=s.id WHERE s.tenant_id=$1)", "id"},
	{"cron jobs", "cron_jobs", "tenant_id=$1", "id"},
	{"notification preferences", "notification_preferences", "user_id IN (SELECT id FROM users WHERE tenant_id=$1)", "user_id"},
	{"notification contacts", "notification_contacts", "user_id IN (SELECT id FROM users WHERE tenant_id=$1)", "user_id"},
	{"pending notifications", "notification_outbox", "user_id IN (SELECT id FROM users WHERE tenant_id=$1) AND status IN ('pending','leased','submitting')", "template"},
	{"sites", "sites", "tenant_id=$1", "name"},
	{"forwarding rules", "email_forward_rules", "tenant_id=$1", "source"},
	{"mailboxes", "mailcow_mailboxes", "tenant_id=$1", "local_part || '@' || (SELECT domain_name FROM mailcow_domains WHERE id=mailcow_mailboxes.mailcow_domain_id)"},
	{"managed mail aliases", "mailcow_managed_aliases", "domain_id IN (SELECT id FROM mailcow_domains WHERE tenant_id=$1)", "source"},
	{"mail domains", "mailcow_domains", "tenant_id=$1", "domain_name"},
	{"databases", "managed_databases", "tenant_id=$1", "db_name"},
	{"database users", "managed_database_users", "tenant_id=$1", "username"},
	{"database cleanup windows", "postgres_cleanup_windows", "tenant_id=$1", "database_id"},
	{"API keys", "api_keys", "tenant_id=$1", "name"},
	{"sessions", "sessions", "user_id IN (SELECT id FROM users WHERE tenant_id=$1)", "id"},
	{"SSH keys", "ssh_keys", "tenant_id=$1", "label"},
	{"SFTP settings", "sftp_settings", "tenant_id=$1", "id"},
	{"webhooks", "webhooks", "tenant_id=$1", "id"},
	{"cached Stripe invoices", "stripe_invoices", "tenant_id=$1", "id"},
	{"billing subscription link", "tenant_billing", "tenant_id=$1 AND subscription_id<>''", "provider"},
	{"plan overrides", "tenant_plans", "tenant_id=$1", "plan_id"},
	{"feature overrides", "feature_toggles", "tenant_id=$1", "feature_name"},
}

func (r SQLDeletion) Inventory(ctx context.Context, id int64) (map[string][]string, error) {
	out := make(map[string][]string, len(deletionResources))
	for _, resource := range deletionResources {
		items, err := r.resourceNames(ctx, id, resource)
		if err != nil {
			return nil, err
		}
		out[resource.label] = items
	}
	return out, nil
}

func (r SQLDeletion) resourceNames(ctx context.Context, id int64, resource deletionResource) ([]string, error) {
	rows, err := DatabaseConn(ctx, r.DB).QueryContext(ctx, "SELECT CAST("+resource.item+" AS TEXT) FROM "+resource.table+" WHERE "+resource.predicate+" ORDER BY 1", id)
	if err != nil {
		return nil, fmt.Errorf("inventory %s: %w", resource.table, err)
	}
	defer rows.Close()
	items := []string{}
	for rows.Next() {
		var item string
		if err := rows.Scan(&item); err != nil {
			return nil, err
		}
		items = append(items, item)
	}
	return items, rows.Err()
}

func (r SQLDeletion) DeleteCron(ctx context.Context, job Job) error {
	return DatabaseTransaction(ctx, r.DB, *job.TenantID, r.Postgres, func(ctx context.Context) error {
		if err := r.fence(ctx, job); err != nil {
			return err
		}
		_, err := DatabaseConn(ctx, r.DB).ExecContext(ctx, "DELETE FROM cron_jobs WHERE tenant_id=$1", *job.TenantID)
		return err
	})
}

func (r SQLDeletion) DeleteNotifications(ctx context.Context, job Job, now int64) (bool, error) {
	var draining bool
	err := DatabaseTransaction(ctx, r.DB, *job.TenantID, r.Postgres, func(ctx context.Context) error {
		if err := r.fence(ctx, job); err != nil {
			return err
		}
		db := DatabaseConn(ctx, r.DB)
		id := *job.TenantID
		if err := db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM notification_outbox
			WHERE user_id IN (SELECT id FROM users WHERE tenant_id=$1) AND status='submitting' AND lease_until>$2)`,
			id, now).Scan(&draining); err != nil || draining {
			return err
		}
		// Keep terminal delivery metadata, clearing contact data and message contents.
		for _, query := range []string{
			`UPDATE notification_outbox SET recipient='',params='',lease_token='',lease_until=0,
				error=CASE WHEN status='submitting' THEN 'SMTP delivery outcome unknown' ELSE error END,
				status=CASE WHEN status='submitting' THEN 'dead' ELSE status END
				WHERE user_id IN (SELECT id FROM users WHERE tenant_id=$1)`,
			`DELETE FROM notification_outbox WHERE user_id IN (SELECT id FROM users WHERE tenant_id=$1) AND status IN ('pending','leased')`,
			`DELETE FROM notification_preferences WHERE user_id IN (SELECT id FROM users WHERE tenant_id=$1)`,
			`DELETE FROM notification_contacts WHERE user_id IN (SELECT id FROM users WHERE tenant_id=$1)`,
		} {
			if _, err := db.ExecContext(ctx, query, id); err != nil {
				return err
			}
		}
		return nil
	})
	return draining, err
}

func (r SQLDeletion) Finalize(ctx context.Context, job Job, d TenantDeletion, reservedUntil int64) error {
	id := *job.TenantID
	return DatabaseTransaction(ctx, r.DB, id, r.Postgres, func(ctx context.Context) error {
		if err := r.fence(ctx, job); err != nil {
			return err
		}
		db := DatabaseConn(ctx, r.DB)
		if _, err := db.ExecContext(ctx, "UPDATE users SET username=$1 || id,password_hash='',status='disabled' WHERE tenant_id=$2", "deleted-"+rand.Text()+"-", id); err != nil {
			return err
		}
		for _, resource := range deletionResources {
			if _, err := db.ExecContext(ctx, "DELETE FROM "+resource.table+" WHERE "+resource.predicate, id); err != nil {
				return fmt.Errorf("delete %s: %w", resource.table, err)
			}
		}
		for _, query := range []string{
			"DELETE FROM tenant_billing WHERE tenant_id=$1",
			"DELETE FROM tenant_drift WHERE tenant_id=$1",
			"DELETE FROM drift_recreation_attempts WHERE tenant_id=$1",
			"DELETE FROM resource_usage WHERE tenant_id=$1",
			"DELETE FROM usage_records WHERE tenant_id=$1",
			"DELETE FROM api_v1_idempotency WHERE tenant_id=$1",
			"DELETE FROM auth_factors WHERE user_id IN (SELECT id FROM users WHERE tenant_id=$1)",
			"DELETE FROM password_reset_tokens WHERE user_id IN (SELECT id FROM users WHERE tenant_id=$1)",
			"DELETE FROM recovery_codes WHERE user_id IN (SELECT id FROM users WHERE tenant_id=$1)",
			"UPDATE jobs SET payload='{}',error=NULL WHERE tenant_id=$1 AND type<>'tenant_deletion'",
			"UPDATE reseller_allocation_reservations SET status='released',updated_at=CURRENT_TIMESTAMP WHERE tenant_id=$1 AND status='active'",
			"UPDATE tenants SET status='deleted',updated_at=CURRENT_TIMESTAMP WHERE id=$1",
		} {
			if _, err := db.ExecContext(ctx, query, id); err != nil {
				return err
			}
		}
		if d.Backups == "purge" {
			if _, err := db.ExecContext(ctx, "DELETE FROM tenant_backup_credentials WHERE tenant_id=$1", id); err != nil {
				return err
			}
		}
		if _, err := db.ExecContext(ctx, "UPDATE tenant_deletions SET reserved_until=$1,failed_step='',backups_expire_at=$3,backups_purged_at=$4 WHERE tenant_id=$2", reservedUntil, id, d.BackupsExpireAt, d.BackupsPurgedAt); err != nil {
			return err
		}
		if err := (SQLJobs{DB: r.DB, Postgres: r.Postgres}).Finish(WithJobOwner(ctx, job), job.ID, JobSucceeded, job.Payload, nil); err != nil {
			return err
		}
		_, err := (SQLAudit{DB: r.DB, Postgres: r.Postgres}).Create(ctx, AuditLog{ActorID: job.ActorID, ActorRole: "worker", TenantID: &id, Action: "tenant.deletion.finalize", Target: fmt.Sprintf("job:%d", job.ID), Result: "success", Metadata: "{}"})
		return err
	})
}

func (r SQLDeletion) ScheduleBackupExpiry(ctx context.Context, now int64) error {
	// Queue at most one expiry per tombstone. Existing job leases serialize
	// expiry with other work and allow a worker to recover a lost response.
	_, err := r.DB.ExecContext(ctx, `INSERT INTO jobs (type,actor_id,tenant_id,status,payload,idempotency_key)
		SELECT 'tenant_backup_expiry',j.actor_id,d.tenant_id,'pending','{}','tenant-backup-expiry:' || d.tenant_id
		FROM tenant_deletions d JOIN jobs j ON j.id=d.job_id
		WHERE d.backups_expire_at>0 AND d.backups_expire_at<=$1 AND d.backups_purged_at=0
		  AND NOT EXISTS (SELECT 1 FROM jobs WHERE idempotency_key='tenant-backup-expiry:' || d.tenant_id)
		ON CONFLICT(idempotency_key) DO NOTHING`, now)
	return err
}

func (r SQLDeletion) FinishBackupExpiry(ctx context.Context, job Job, now int64) error {
	id := *job.TenantID
	return DatabaseTransaction(ctx, r.DB, id, r.Postgres, func(ctx context.Context) error {
		if err := r.fence(ctx, job); err != nil {
			return err
		}
		db := DatabaseConn(ctx, r.DB)
		if _, err := db.ExecContext(ctx, "DELETE FROM tenant_backup_credentials WHERE tenant_id=$1", id); err != nil {
			return err
		}
		if _, err := db.ExecContext(ctx, "UPDATE tenant_deletions SET backups_purged_at=$1 WHERE tenant_id=$2", now, id); err != nil {
			return err
		}
		if err := (SQLJobs{DB: r.DB, Postgres: r.Postgres}).Finish(WithJobOwner(ctx, job), job.ID, JobSucceeded, job.Payload, nil); err != nil {
			return err
		}
		_, err := (SQLAudit{DB: r.DB, Postgres: r.Postgres}).Create(ctx, AuditLog{ActorID: job.ActorID, ActorRole: "worker", TenantID: &id, Action: "tenant.deletion.backup_expiry", Target: fmt.Sprintf("job:%d", job.ID), Result: "success", Metadata: "{}"})
		return err
	})
}
