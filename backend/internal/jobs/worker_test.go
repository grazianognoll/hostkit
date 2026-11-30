package jobs

import (
	"context"
	"database/sql"
	"encoding/json"
	"log/slog"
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
	tenantID := int64(1)

	agentSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Agent-Token") != "token" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		var request agentclient.ExecuteRequest
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil || request.Tenant != "client1" {
			t.Errorf("wrong signed tenant: %q (%v)", request.Tenant, err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"status":"ok","output":"done"}`))
	}))
	t.Cleanup(agentSrv.Close)

	payload, _ := json.Marshal(JobPayload{
		Action: "rotate_sftp_password",
		Input:  json.RawMessage(`{"tenant_linux_user":"client1"}`),
	})
	job, err := store.Jobs().Create(context.Background(), repository.Job{
		Type:        "agent_action",
		ActorID:     1,
		TenantID:    &tenantID,
		Payload:     string(payload),
		Status:      repository.JobPending,
		MaxAttempts: 3,
	})
	if err != nil {
		t.Fatalf("create job: %v", err)
	}

	worker := NewWorker(store, agentclient.New(agentSrv.URL, "token"), slog.Default())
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
	tenantID := int64(1)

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
		TenantID:    &tenantID,
		Payload:     string(payload),
		Status:      repository.JobPending,
		MaxAttempts: 2,
	})
	if err != nil {
		t.Fatalf("create job: %v", err)
	}

	worker := NewWorker(store, agentclient.New(agentSrv.URL, "token"), slog.Default())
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
		`CREATE TABLE tenants (id INTEGER PRIMARY KEY, client_name TEXT, linux_user TEXT, base_path TEXT, status TEXT, agent_id INTEGER, created_at DATETIME, updated_at DATETIME)`,
		`INSERT INTO tenants VALUES (1, 'client-name', 'client1', '/srv/clients/client1', 'active', NULL, CURRENT_TIMESTAMP, CURRENT_TIMESTAMP)`,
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

func TestScopeJobChecksTenantResources(t *testing.T) {
	db := mustOpenDB(t)
	seedJobsSchema(t, db)
	if _, err := db.Exec(`CREATE TABLE mailcow_domains (
  id INTEGER, tenant_id INTEGER, domain_name TEXT, mailcow_active BOOLEAN, max_mailboxes INTEGER,
  max_aliases INTEGER, quota_mb INTEGER, created_at DATETIME, updated_at DATETIME
 );
 INSERT INTO mailcow_domains VALUES (1, 1, 'example.test', true, 10, 10, 100, CURRENT_TIMESTAMP, CURRENT_TIMESTAMP),
 (2, 2, 'other.test', true, 10, 10, 100, CURRENT_TIMESTAMP, CURRENT_TIMESTAMP);
 CREATE TABLE managed_databases (tenant_id INTEGER, db_name TEXT);
 INSERT INTO managed_databases VALUES (1, 'client_name_db'), (2, 'client_name_other_db');
 CREATE TABLE managed_database_users (tenant_id INTEGER, username TEXT);
 INSERT INTO managed_database_users VALUES (1, 'client_name_user'), (2, 'client_name_other_user');
 CREATE TABLE sites (id INTEGER, tenant_id INTEGER, name TEXT, path TEXT, metadata TEXT, created_at DATETIME, updated_at DATETIME);
 INSERT INTO sites VALUES (1, 1, 'owned', '/srv/clients/client1', '{}', CURRENT_TIMESTAMP, CURRENT_TIMESTAMP);
 CREATE TABLE domains (id INTEGER, site_id INTEGER, hostname TEXT, dns_status TEXT, active INTEGER, created_at DATETIME, updated_at DATETIME);
 INSERT INTO domains VALUES (1, 1, 'example.test', 'unchecked', 1, CURRENT_TIMESTAMP, CURRENT_TIMESTAMP);`); err != nil {
		t.Fatal(err)
	}
	worker := NewWorker(sqlite.NewStore(db), nil, slog.Default())
	tenantID := int64(1)
	for _, tc := range []struct {
		name, action, input, deletedDomain, want string
		tenant                                   *int64
	}{
		{"tenant identity", "rotate_sftp_password", `{"tenant_linux_user":"forged"}`, "", "client1", &tenantID},
		{"mysql client name", "mysql_create_user", `{"username":"client_name_user"}`, "", "client-name", &tenantID},
		{"overlapping database prefix", "mysql_drop_database", `{"db_name":"client_name_other_db"}`, "", "", &tenantID},
		{"overlapping user prefix", "mysql_grant", `{"db_name":"client_name_db","username":"client_name_other_user"}`, "", "", &tenantID},
		{"owned grant", "mysql_grant", `{"db_name":"client_name_db","username":"client_name_user"}`, "", "client-name", &tenantID},
		{"legacy drop with deleted record", "mysql_drop_database", `{"db_name":"client_name_deleted_db"}`, "", "client-name", &tenantID},
		{"owned routing domain", "update_domain_routing", `{"domains":["example.test"]}`, "", "client1", &tenantID},
		{"unowned routing domain", "update_domain_routing", `{"domains":["other.test"]}`, "", "", &tenantID},
		{"missing tenant", "rotate_sftp_password", `{}`, "", "", nil},
		{"legacy mailbox", "mailcow_delete_mailbox", `{"mailbox":"a@example.test"}`, "", "client1", &tenantID},
		{"unowned legacy mailbox", "mailcow_delete_mailbox", `{"mailbox":"a@other.test"}`, "", "", &tenantID},
		{"owned mailbox", "mailcow_edit_mailbox", `{"domain":"example.test","mailbox":"a@example.test"}`, "", "client1", &tenantID},
		{"unowned mailbox", "mailcow_edit_mailbox", `{"domain":"other.test","mailbox":"a@other.test"}`, "", "", &tenantID},
		{"authorized deletion", "mailcow_delete_domain", `{"domain":"removed.test"}`, "removed.test", "client1", &tenantID},
		{"unasserted deletion", "mailcow_delete_domain", `{"domain":"removed.test"}`, "", "", &tenantID},
		{"reassigned domain", "mailcow_delete_domain", `{"domain":"other.test"}`, "other.test", "", &tenantID},
	} {
		t.Run(tc.name, func(t *testing.T) {
			payload := JobPayload{Action: tc.action, Input: json.RawMessage(tc.input), MailDomainToDelete: tc.deletedDomain}
			_, tenant, err := worker.scopeJob(context.Background(), repository.Job{TenantID: tc.tenant}, &payload)
			if tenant != tc.want || (err == nil) != (tc.want != "") {
				t.Fatalf("tenant = %q, error = %v, want %q", tenant, err, tc.want)
			}
			if tc.name == "legacy mailbox" && string(payload.Input) != `{"domain":"example.test","mailbox":"a@example.test"}` {
				t.Fatalf("legacy scope = %s", payload.Input)
			}
		})
	}
}
