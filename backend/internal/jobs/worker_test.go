package jobs

import (
	"context"
	"database/sql"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/emanuele/hostkit/backend/internal/agentclient"
	"github.com/emanuele/hostkit/backend/internal/storage/repository"
	"github.com/emanuele/hostkit/backend/internal/storage/sqlite"
	_ "modernc.org/sqlite"
)

func TestWorkerProcessesSuccess(t *testing.T) {
	t.Parallel()

	db := mustOpenDB(t)
	seedJobsSchema(t, db)
	seedJobActor(t, db, 1)
	store := sqlite.NewStore(db)

	agentSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Agent-Token") != "token" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"status":"ok","output":"done"}`))
	}))
	t.Cleanup(agentSrv.Close)

	payload, _ := json.Marshal(JobPayload{
		Action: "rotate_sftp_password",
		Input:  json.RawMessage(`{"tenant":"client1"}`),
	})
	job, err := store.Jobs().Create(context.Background(), repository.Job{
		Type:        "agent_action",
		ActorID:     1,
		Payload:     string(payload),
		Status:      repository.JobPending,
		MaxAttempts: 3,
	})
	if err != nil {
		t.Fatalf("create job: %v", err)
	}

	worker := NewWorker(store, agentclient.New(agentSrv.URL, "token"), log.New(io.Discard, "", 0))
	if err := worker.ProcessOnce(context.Background()); err != nil {
		t.Fatalf("process once: %v", err)
	}

	updated, err := store.Jobs().ByID(context.Background(), job.ID)
	if err != nil {
		t.Fatalf("load job: %v", err)
	}
	if updated.Status != repository.JobSucceeded {
		t.Fatalf("expected succeeded, got %s", updated.Status)
	}
}

func TestWorkerRetriesOnFailure(t *testing.T) {
	t.Parallel()

	db := mustOpenDB(t)
	seedJobsSchema(t, db)
	seedJobActor(t, db, 1)
	store := sqlite.NewStore(db)

	agentSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"error":"forced failure"}`))
	}))
	t.Cleanup(agentSrv.Close)

	payload, _ := json.Marshal(JobPayload{
		Action: "rotate_sftp_password",
		Input:  json.RawMessage(`{"simulate_failure":true}`),
	})
	job, err := store.Jobs().Create(context.Background(), repository.Job{
		Type:        "agent_action",
		ActorID:     1,
		Payload:     string(payload),
		Status:      repository.JobPending,
		MaxAttempts: 2,
	})
	if err != nil {
		t.Fatalf("create job: %v", err)
	}

	worker := NewWorker(store, agentclient.New(agentSrv.URL, "token"), log.New(io.Discard, "", 0))
	if err := worker.ProcessOnce(context.Background()); err != nil {
		t.Fatalf("process once: %v", err)
	}

	updated, err := store.Jobs().ByID(context.Background(), job.ID)
	if err != nil {
		t.Fatalf("load job: %v", err)
	}
	if updated.Status != repository.JobPending {
		t.Fatalf("expected pending retry, got %s", updated.Status)
	}
	if updated.Attempts != 1 {
		t.Fatalf("expected attempts=1 got %d", updated.Attempts)
	}

	if _, err := db.Exec(`UPDATE jobs SET next_run_at = ? WHERE id = ?`, time.Now().UTC().Add(-time.Second), job.ID); err != nil {
		t.Fatalf("force next run: %v", err)
	}
	if err := worker.ProcessOnce(context.Background()); err != nil {
		t.Fatalf("process second attempt: %v", err)
	}
	finalJob, err := store.Jobs().ByID(context.Background(), job.ID)
	if err != nil {
		t.Fatalf("load final job: %v", err)
	}
	if finalJob.Status != repository.JobFailed {
		t.Fatalf("expected failed after retries, got %s", finalJob.Status)
	}
}

func mustOpenDB(t *testing.T) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func seedJobsSchema(t *testing.T, db *sql.DB) {
	t.Helper()
	queries := []string{
		`CREATE TABLE users (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			tenant_id INTEGER NULL,
			role TEXT NOT NULL,
			username TEXT NOT NULL UNIQUE,
			password_hash TEXT NOT NULL,
			status TEXT NOT NULL DEFAULT 'active',
			created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
			updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
		)`,
		`CREATE TABLE jobs (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			type TEXT NOT NULL,
			attempts INTEGER NOT NULL DEFAULT 0,
			max_attempts INTEGER NOT NULL DEFAULT 3,
			actor_id INTEGER NOT NULL,
			tenant_id INTEGER,
			payload TEXT NOT NULL DEFAULT '{}',
			status TEXT NOT NULL DEFAULT 'pending',
			next_run_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
			started_at DATETIME,
			finished_at DATETIME,
			error TEXT,
			created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
			updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
		)`,
	}
	for _, query := range queries {
		if _, err := db.Exec(query); err != nil {
			t.Fatalf("seed schema query failed: %v", err)
		}
	}
}

func seedJobActor(t *testing.T, db *sql.DB, userID int64) {
	t.Helper()
	if _, err := db.Exec(`INSERT INTO users (id, role, username, password_hash, status) VALUES (?, 'admin', 'admin', 'x', 'active')`, userID); err != nil {
		t.Fatalf("seed actor: %v", err)
	}
}
