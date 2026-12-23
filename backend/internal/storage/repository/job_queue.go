package repository

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

const JobLease = 5 * time.Minute

var ErrJobChanged = errors.New("job state or lease changed")

type SQLJobs struct {
	DB              *sql.DB
	Postgres        bool
	NodeConcurrency int
}

const jobColumns = "id,type,attempts,max_attempts,actor_id,tenant_id,payload,status,next_run_at,started_at,finished_at,error,created_at,updated_at,worker_id,lease_until,idempotency_key,node_id,placement_generation"

func scanJob(row interface{ Scan(...any) error }) (Job, error) {
	var j Job
	var worker *string
	var nodeID, generation sql.NullInt64
	err := row.Scan(&j.ID, &j.Type, &j.Attempts, &j.MaxAttempts, &j.ActorID, &j.TenantID, &j.Payload, &j.Status, &j.NextRunAt, &j.StartedAt, &j.FinishedAt, &j.Error, &j.CreatedAt, &j.UpdatedAt, &worker, &j.LeaseUntil, &j.IdempotencyKey, &nodeID, &generation)
	if worker != nil {
		j.WorkerID = *worker
	}
	if nodeID.Valid {
		j.NodeID = &nodeID.Int64
	}
	if generation.Valid {
		j.PlacementGeneration = &generation.Int64
	}
	return j, err
}

func (r SQLJobs) stampPlacement(ctx context.Context, j *Job) {
	if j.TenantID == nil || (j.NodeID != nil && j.PlacementGeneration != nil) {
		return
	}
	placement, err := SQLPlacements{DB: r.DB}.ByTenantID(ctx, *j.TenantID)
	if err != nil {
		return
	}
	if j.NodeID == nil {
		j.NodeID = placement.WebNodeID
	}
	if j.PlacementGeneration == nil {
		generation := placement.Generation
		j.PlacementGeneration = &generation
	}
}

func (r SQLJobs) Create(ctx context.Context, j Job) (Job, error) {
	if j.MaxAttempts < 1 {
		j.MaxAttempts = 3
	}
	r.stampPlacement(ctx, &j)
	db := DatabaseConn(ctx, r.DB)
	out, err := scanJob(db.QueryRowContext(ctx, `INSERT INTO jobs(type,attempts,max_attempts,actor_id,tenant_id,payload,status,next_run_at,started_at,finished_at,error,idempotency_key,node_id,placement_generation)
		VALUES($1,$2,$3,$4,$5,$6,$7,COALESCE($8,CURRENT_TIMESTAMP),$9,$10,$11,$12,$13,$14)
		ON CONFLICT(idempotency_key) DO NOTHING RETURNING `+jobColumns,
		j.Type, j.Attempts, j.MaxAttempts, j.ActorID, j.TenantID, j.Payload, j.Status, j.NextRunAt, j.StartedAt, j.FinishedAt, j.Error, j.IdempotencyKey, j.NodeID, j.PlacementGeneration))
	if errors.Is(err, sql.ErrNoRows) && j.IdempotencyKey != nil {
		return scanJob(db.QueryRowContext(ctx, "SELECT "+jobColumns+" FROM jobs WHERE idempotency_key=$1", j.IdempotencyKey))
	}
	return out, err
}

func (r SQLJobs) ByID(ctx context.Context, id int64) (Job, error) {
	return scanJob(DatabaseConn(ctx, r.DB).QueryRowContext(ctx, "SELECT "+jobColumns+" FROM jobs WHERE id=$1", id))
}

func (r SQLJobs) ClaimNextPending(ctx context.Context) (Job, error) { return r.claim(ctx, "general") }
func (r SQLJobs) ClaimBackup(ctx context.Context) (Job, error)      { return r.claim(ctx, "backup") }

func (r SQLJobs) ClaimTenantDeletion(ctx context.Context) (Job, error) {
	return r.claim(ctx, "tenant_deletion")
}

func (r SQLJobs) ClaimCPanelImport(ctx context.Context) (Job, error) { return r.claim(ctx, "cpanel") }

func (r SQLJobs) ClaimCPanelPull(ctx context.Context) (Job, error) {
	return r.claim(ctx, "cpanel_pull")
}

func (r SQLJobs) claim(ctx context.Context, lane string) (Job, error) {
	now := time.Now().UTC()
	due := "next_run_at <= CURRENT_TIMESTAMP"
	leaseAge := "lease_until <= CURRENT_TIMESTAMP"
	earlierLeaseAge := "earlier.lease_until <= CURRENT_TIMESTAMP"
	lock := " FOR UPDATE SKIP LOCKED"
	if !r.Postgres {
		due = "COALESCE(julianday(next_run_at),julianday(substr(next_run_at,1,19))) <= julianday('now')"
		leaseAge = "COALESCE(julianday(lease_until),julianday(substr(lease_until,1,19))) <= julianday('now')"
		earlierLeaseAge = "COALESCE(julianday(earlier.lease_until),julianday(substr(earlier.lease_until,1,19))) <= julianday('now')"
		lock = ""
	}
	budget := r.NodeConcurrency
	if budget < 1 {
		budget = 4
	}
	runningLeaseAge := "running.lease_until <= CURRENT_TIMESTAMP"
	if !r.Postgres {
		runningLeaseAge = "COALESCE(julianday(running.lease_until),julianday(substr(running.lease_until,1,19))) <= julianday('now')"
	}
	nodeBudget := fmt.Sprintf(` AND (jobs.node_id IS NULL OR (SELECT COUNT(*) FROM jobs running WHERE running.node_id=jobs.node_id AND running.status='running' AND running.id<>jobs.id AND (running.lease_until IS NULL OR NOT (%s))) < %d)`, runningLeaseAge, budget)
	sourceOrder := ""
	if lane == "cpanel_pull" {
		sourceOrder = `
			AND NOT EXISTS (SELECT 1 FROM cpanel_pulls current_pull
				JOIN cpanel_sources current_source ON current_source.id=current_pull.source_id
				JOIN cpanel_sources other_source ON other_source.host=current_source.host
				JOIN cpanel_pulls other ON other.source_id=other_source.id
				JOIN jobs other_job ON other_job.id=other.job_id WHERE current_pull.job_id=jobs.id AND other.job_id<>jobs.id
				AND (other_job.status='running' OR (other.job_id<jobs.id AND other_job.status='pending')))`
	}
	// Keep expired jobs eligible for inspection by the new owner so terminal
	// outcomes can scrub payloads and update resource state through normal paths.
	return scanJob(r.DB.QueryRowContext(ctx, `UPDATE jobs SET status='running',
		attempts=attempts+1, worker_id=$1, lease_until=$2, started_at=CURRENT_TIMESTAMP, updated_at=CURRENT_TIMESTAMP
		WHERE id=(SELECT id FROM jobs
			WHERE (CASE WHEN type IN ('backup_run','backup_restore') THEN 'backup'
				WHEN type IN ('tenant_deletion','tenant_backup_expiry') THEN 'tenant_deletion'
				WHEN type = 'cpanel_import_web' THEN 'cpanel'
				WHEN type = 'cpanel_source_pull' THEN 'cpanel_pull' ELSE 'general' END) = $3
			AND ((status='pending' AND `+due+`) OR (status='running' AND (lease_until IS NULL OR `+leaseAge+`)))
			AND NOT EXISTS (SELECT 1 FROM jobs earlier WHERE earlier.tenant_id=jobs.tenant_id
				AND earlier.id<>jobs.id
				AND ((earlier.status='running' AND ((earlier.lease_until IS NOT NULL AND NOT (`+earlierLeaseAge+`)) OR jobs.status='pending' OR earlier.id<jobs.id))
				OR (earlier.status='pending' AND jobs.status='pending' AND earlier.id<jobs.id))) `+nodeBudget+sourceOrder+`
			ORDER BY id LIMIT 1`+lock+`) RETURNING `+jobColumns, rand.Text(), r.timestamp(now.Add(JobLease)), lane))
}

func (r SQLJobs) Heartbeat(ctx context.Context, j Job) error {
	return jobUpdated(r.DB.ExecContext(ctx, "UPDATE jobs SET lease_until=$1 WHERE id=$2 AND status='running' AND worker_id=$3",
		r.timestamp(time.Now().UTC().Add(JobLease)), j.ID, j.WorkerID))
}

type jobOwnerKey struct{}

// WithJobOwner fences lifecycle writes from a worker whose claim has expired.
func WithJobOwner(ctx context.Context, j Job) context.Context {
	return context.WithValue(ctx, jobOwnerKey{}, j.WorkerID)
}

func jobOwner(ctx context.Context) string {
	owner, _ := ctx.Value(jobOwnerKey{}).(string)
	return owner
}

func (r SQLJobs) Finish(ctx context.Context, id int64, status JobStatus, payload string, msg *string) error {
	return jobUpdated(DatabaseConn(ctx, r.DB).ExecContext(ctx, `UPDATE jobs SET status=$1,payload=$2,error=$3,attempts=CASE WHEN attempts>max_attempts THEN max_attempts ELSE attempts END,
		finished_at=CURRENT_TIMESTAMP,updated_at=CURRENT_TIMESTAMP,worker_id=NULL,lease_until=NULL
		WHERE id=$4 AND status='running' AND worker_id=$5`, status, payload, msg, id, jobOwner(ctx)))
}

func (r SQLJobs) MarkRetry(ctx context.Context, id int64, attempt int, delay time.Duration, msg *string) error {
	return jobUpdated(DatabaseConn(ctx, r.DB).ExecContext(ctx, `UPDATE jobs SET status='pending',next_run_at=$1,error=$2,
		updated_at=CURRENT_TIMESTAMP,worker_id=NULL,lease_until=NULL
		WHERE id=$3 AND attempts=$4 AND status='running' AND worker_id=$5`,
		r.timestamp(time.Now().UTC().Add(delay)), msg, id, attempt, jobOwner(ctx)))
}

func (r SQLJobs) ChangeJob(ctx context.Context, j Job, status JobStatus, payload string) error {
	switch status {
	case JobCanceled:
		return jobUpdated(DatabaseConn(ctx, r.DB).ExecContext(ctx, `UPDATE jobs SET status='canceled',payload=$1,
			finished_at=CURRENT_TIMESTAMP,updated_at=CURRENT_TIMESTAMP WHERE id=$2 AND status='pending'`, payload, j.ID))
	case JobPending:
		return jobUpdated(DatabaseConn(ctx, r.DB).ExecContext(ctx, `UPDATE jobs SET status='pending', attempts=0, error=NULL,
			finished_at=NULL,next_run_at=CURRENT_TIMESTAMP,updated_at=CURRENT_TIMESTAMP
			WHERE id=$1 AND status='dead'`, j.ID))
	default:
		return ErrJobChanged
	}
}

func (r SQLJobs) ListRecent(ctx context.Context, limit int) ([]Job, error) {
	rows, err := r.DB.QueryContext(ctx, "SELECT "+jobColumns+" FROM jobs ORDER BY id DESC LIMIT $1", limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var jobs []Job
	for rows.Next() {
		j, err := scanJob(rows)
		if err != nil {
			return nil, err
		}
		jobs = append(jobs, j)
	}
	return jobs, rows.Err()
}

func (r SQLJobs) timestamp(at time.Time) any {
	if r.Postgres {
		return at
	}
	return at.UTC().Format("2006-01-02 15:04:05.000")
}

func jobUpdated(result sql.Result, err error) error {
	if err != nil {
		return err
	}
	count, err := result.RowsAffected()
	if err == nil && count != 1 {
		return ErrJobChanged
	}
	return err
}

const tenantJobColumns = "id,type,status,created_at,updated_at,started_at,finished_at,CASE WHEN type IN ('backup_run','backup_restore') THEN error ELSE NULL END"

func scanTenantJob(row interface{ Scan(...any) error }) (Job, error) {
	var job Job
	err := row.Scan(&job.ID, &job.Type, &job.Status, &job.CreatedAt, &job.UpdatedAt, &job.StartedAt, &job.FinishedAt, &job.Error)
	return job, err
}

func (r SQLJobs) TenantJob(ctx context.Context, tenantID, id int64) (Job, error) {
	return scanTenantJob(r.DB.QueryRowContext(ctx, "SELECT "+tenantJobColumns+" FROM jobs WHERE tenant_id=$1 AND id=$2", tenantID, id))
}

func (r SQLJobs) ListTenantBefore(ctx context.Context, tenantID, before int64, limit int) ([]Job, error) {
	rows, err := r.DB.QueryContext(ctx, "SELECT "+tenantJobColumns+" FROM jobs WHERE tenant_id=$1 AND id < $2 ORDER BY id DESC LIMIT $3", tenantID, before, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var jobs []Job
	for rows.Next() {
		job, err := scanTenantJob(rows)
		if err != nil {
			return nil, err
		}
		jobs = append(jobs, job)
	}
	return jobs, rows.Err()
}
