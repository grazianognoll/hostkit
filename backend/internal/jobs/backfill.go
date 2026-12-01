package jobs

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"

	"github.com/emanuele/hostkit/backend/internal/secretbox"
	"github.com/emanuele/hostkit/backend/internal/storage/repository"
)

// BackfillSecrets upgrades legacy rows before the API and worker begin running.
func BackfillSecrets(ctx context.Context, db *sql.DB, driver string, box *secretbox.Box) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if driver == "postgres" {
		if _, err := tx.ExecContext(ctx, "LOCK TABLE jobs IN SHARE ROW EXCLUSIVE MODE"); err != nil {
			return err
		}
	}

	rows, err := tx.QueryContext(ctx, "SELECT id, tenant_id, status, payload, error FROM jobs")
	if err != nil {
		return err
	}
	defer rows.Close()

	type update struct {
		id      int64
		payload string
	}
	var updates []update
	for rows.Next() {
		var id int64
		var tenantID *int64
		var status repository.JobStatus
		var payload string
		var detail sql.NullString
		if err := rows.Scan(&id, &tenantID, &status, &payload, &detail); err != nil {
			return err
		}

		var job JobPayload
		valid := json.Unmarshal([]byte(payload), &job) == nil && json.Valid(job.Input)
		if valid && job.SealedSecrets {
			continue
		}
		terminal := status == repository.JobSucceeded || status == repository.JobFailed || status == repository.JobDead || status == repository.JobCanceled
		if terminal || !valid {
			scrubbed, sensitive, changed := redactPayload(payload)
			if sensitive && (changed || detail.Valid) {
				updates = append(updates, update{id, scrubbed})
			}
			continue
		}
		if err := job.SealSecrets(box, tenantID); err != nil {
			return err
		}
		if job.SealedSecrets {
			raw, err := json.Marshal(job)
			if err != nil {
				return errors.New("encode upgraded job payload failed")
			}
			updates = append(updates, update{id, string(raw)})
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if err := rows.Close(); err != nil {
		return err
	}
	for _, entry := range updates {
		if _, err := tx.ExecContext(ctx, "UPDATE jobs SET payload = $1, error = NULL WHERE id = $2", entry.payload, entry.id); err != nil {
			return err
		}
	}
	return tx.Commit()
}
