package jobs

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/emanuele/hostkit/backend/internal/agentclient"
	"github.com/emanuele/hostkit/backend/internal/agenttest"
	"github.com/emanuele/hostkit/backend/internal/secretbox"
	"github.com/emanuele/hostkit/backend/internal/storage/repository"
	"github.com/emanuele/hostkit/backend/internal/storage/sqlite"
	"github.com/emanuele/hostkit/backend/internal/storage/sqlite/migrator"
	_ "modernc.org/sqlite"
)

func TestWorkerProcessesSuccess(t *testing.T) {
	db := mustOpenDB(t)
	seedJobsSchema(t, db)
	seedJobActor(t, db, 1)
	store := sqlite.NewStore(db)
	tenantID := int64(1)

	agentSrv := agenttest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Agent-Token") != "token" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		var request agentclient.ExecuteRequest
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil || request.Tenant != "t0000000000000001" {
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
		Input:  json.RawMessage(`{"tenant_linux_user":"t0000000000000001"}`),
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

	worker := NewWorker(store, agentclient.New(agentSrv.URL, "token"), slog.Default(), nil)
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

func TestCreateLinuxUserActivatesProvisioningTenant(t *testing.T) {
	db := mustOpenDB(t)
	db.SetMaxOpenConns(1)
	if err := migrator.Apply(db, os.DirFS("../../migrations"), false); err != nil {
		t.Fatal(err)
	}
	store := sqlite.NewStore(db)
	ctx := context.Background()
	actor, err := store.Users().Create(ctx, repository.User{Username: "operator", Role: repository.RoleAdmin, Status: "active", PasswordHash: "unused"})
	if err != nil {
		t.Fatal(err)
	}
	tenant, err := store.Tenants().Create(ctx, repository.Tenant{ClientName: "reseller-customer", Status: "provisioning"})
	if err != nil {
		t.Fatal(err)
	}

	agentSrv := agenttest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"status":"ok","output":"created"}`))
	}))
	t.Cleanup(agentSrv.Close)

	enqueue := func(tenant repository.Tenant) {
		t.Helper()
		payload, _ := json.Marshal(JobPayload{
			Action: "create_linux_user",
			Input:  json.RawMessage(`{"tenant_linux_user":"` + tenant.SystemID + `"}`),
		})
		if _, err := store.Jobs().Create(ctx, repository.Job{
			Type: "agent_action", ActorID: actor.ID, TenantID: &tenant.ID, Payload: string(payload),
			Status: repository.JobPending, MaxAttempts: 3,
		}); err != nil {
			t.Fatal(err)
		}
	}
	enqueue(tenant)

	worker := NewWorker(store, agentclient.New(agentSrv.URL, "token"), slog.Default(), nil)
	if err := worker.ProcessOnce(ctx); err != nil {
		t.Fatalf("process once: %v", err)
	}
	updated, err := store.Tenants().ByID(ctx, tenant.ID)
	if err != nil || updated.Status != "active" {
		t.Fatalf("provisioning tenant status = %q, %v", updated.Status, err)
	}

	pending, err := store.Tenants().Create(ctx, repository.Tenant{ClientName: "paid-customer", Status: "pending_payment"})
	if err != nil {
		t.Fatal(err)
	}
	enqueue(pending)
	if err := worker.ProcessOnce(ctx); err != nil {
		t.Fatalf("process pending payment: %v", err)
	}
	pending, err = store.Tenants().ByID(ctx, pending.ID)
	if err != nil || pending.Status != "pending_payment" {
		t.Fatalf("pending_payment tenant status = %q, %v", pending.Status, err)
	}
}

func TestWorkerRetriesOnFailure(t *testing.T) {
	db := mustOpenDB(t)
	seedJobsSchema(t, db)
	seedJobActor(t, db, 1)
	store := sqlite.NewStore(db)
	tenantID := int64(1)

	agentSrv := agenttest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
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

	worker := NewWorker(store, agentclient.New(agentSrv.URL, "token"), slog.Default(), nil)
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
	if finalJob.Status != repository.JobDead {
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
		`CREATE TABLE tenants (id INTEGER PRIMARY KEY, client_name TEXT, linux_user TEXT, base_path TEXT, status TEXT, agent_id INTEGER, created_at DATETIME, updated_at DATETIME, system_id TEXT, unix_uid INTEGER, service_status_job_id INTEGER DEFAULT 0)`,
		`INSERT INTO tenants VALUES (1, 'client-name', 'client1', '/srv/clients/client1', 'active', NULL, CURRENT_TIMESTAMP, CURRENT_TIMESTAMP, 't0000000000000001', 20000, 0)`,
		`CREATE TABLE tenant_placements (tenant_id INTEGER PRIMARY KEY, web_node_id INTEGER, db_node_id INTEGER, mail_node_id INTEGER, generation INTEGER NOT NULL DEFAULT 1, pinned BOOLEAN NOT NULL DEFAULT FALSE, state TEXT NOT NULL DEFAULT 'active', created_at DATETIME, updated_at DATETIME)`,
		`CREATE TABLE agents (id INTEGER PRIMARY KEY, name TEXT, url TEXT, token TEXT, status TEXT, state TEXT DEFAULT 'enabled', region TEXT DEFAULT 'default', arch TEXT DEFAULT '', host_mode TEXT DEFAULT '', public_ipv4 TEXT DEFAULT '', public_ipv6 TEXT DEFAULT '', ingress_endpoint TEXT DEFAULT '', backup_target_json TEXT DEFAULT '', capabilities_json TEXT DEFAULT '[]', capacity_cpu_millicores INTEGER DEFAULT 0, capacity_ram_mb INTEGER DEFAULT 0, capacity_disk_mb INTEGER DEFAULT 0, capacity_max_tenants INTEGER DEFAULT 0, reserved_cpu_millicores INTEGER DEFAULT 0, reserved_ram_mb INTEGER DEFAULT 0, reserved_disk_mb INTEGER DEFAULT 0, reserved_tenants INTEGER DEFAULT 0, agent_build TEXT DEFAULT '', protocol_version TEXT DEFAULT '', tls_san TEXT DEFAULT '', spki_pins_json TEXT DEFAULT '[]', signing_key_id TEXT DEFAULT '', secondary_signing_key_id TEXT DEFAULT '', secondary_token_enc TEXT DEFAULT '', last_seen_at DATETIME, created_at DATETIME, updated_at DATETIME)`,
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
		`CREATE TABLE audit_logs (
			id INTEGER PRIMARY KEY, actor_id INTEGER, actor_role TEXT, tenant_id INTEGER,
			action TEXT, target TEXT, result TEXT, metadata TEXT, ip TEXT, user_agent TEXT,
			request_id TEXT, created_at DATETIME DEFAULT CURRENT_TIMESTAMP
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
            lease_until DATETIME,
            worker_id TEXT,
            idempotency_key TEXT UNIQUE,
			started_at DATETIME,
			finished_at DATETIME,
			error TEXT,
			created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
			updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
			node_id INTEGER,
			placement_generation INTEGER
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
  max_aliases INTEGER, quota_mb INTEGER, created_at DATETIME, updated_at DATETIME, dns_provider TEXT DEFAULT 'manual', dns_token TEXT DEFAULT '', ownership_override BOOLEAN DEFAULT FALSE
 );
 CREATE TABLE mailcow_managed_aliases (domain_id INTEGER, source TEXT, mailcow_id INTEGER);
 CREATE TABLE mailcow_mailboxes (id INTEGER, tenant_id INTEGER, mailcow_domain_id INTEGER, local_part TEXT, display_name TEXT, quota_mb INTEGER, active BOOLEAN, created_at DATETIME, updated_at DATETIME, provision_confirmed BOOLEAN, credentials_reset_required BOOLEAN NOT NULL DEFAULT FALSE);
 INSERT INTO mailcow_mailboxes VALUES (1,1,1,'a','',10,TRUE,CURRENT_TIMESTAMP,CURRENT_TIMESTAMP,TRUE,FALSE);
 INSERT INTO mailcow_domains (id, tenant_id, domain_name, mailcow_active, max_mailboxes, max_aliases, quota_mb, created_at, updated_at) VALUES (1, 1, 'example.test', true, 10, 10, 100, CURRENT_TIMESTAMP, CURRENT_TIMESTAMP),
 (2, 2, 'other.test', true, 10, 10, 100, CURRENT_TIMESTAMP, CURRENT_TIMESTAMP);
 CREATE TABLE managed_databases (id INTEGER PRIMARY KEY, tenant_id INTEGER, db_name TEXT, engine TEXT DEFAULT 'mysql', size_limit_mb INTEGER DEFAULT 256, status TEXT DEFAULT 'active', usage_bytes INTEGER DEFAULT 0, quota_block_limit_mb INTEGER NOT NULL DEFAULT 0, last_job_id INTEGER DEFAULT 0, last_error TEXT DEFAULT '', created_at DATETIME DEFAULT CURRENT_TIMESTAMP, updated_at DATETIME DEFAULT CURRENT_TIMESTAMP);
 INSERT INTO managed_databases (tenant_id, db_name) VALUES (1, 't0000000000000001_db'), (2, 't0000000000000002_db');
 CREATE TABLE managed_database_users (tenant_id INTEGER, username TEXT);
 INSERT INTO managed_database_users VALUES (1, 't0000000000000001_user'), (2, 't0000000000000002_user');
 CREATE TABLE feature_toggles (id INTEGER, tenant_id INTEGER, feature_name TEXT, enabled INTEGER, limit_value INTEGER, created_at DATETIME, updated_at DATETIME);
 CREATE TABLE sites (id INTEGER PRIMARY KEY, tenant_id INTEGER, name TEXT, path TEXT, metadata TEXT, runtime TEXT, runtime_version TEXT, created_at DATETIME, updated_at DATETIME, deployment_status TEXT);
 INSERT INTO sites VALUES (1, 1, 'owned', '/srv/clients/client1', '{}', 'static', '', CURRENT_TIMESTAMP, CURRENT_TIMESTAMP, 'draft'), (2, 2, 'foreign', '/srv/clients/client2', '{}', 'static', '', CURRENT_TIMESTAMP, CURRENT_TIMESTAMP, 'draft');
 CREATE TABLE domains (id INTEGER, site_id INTEGER, hostname TEXT, dns_status TEXT, active INTEGER, verified BOOLEAN, created_at DATETIME, updated_at DATETIME, verification_token TEXT, verification_status TEXT, checked_at BIGINT, routing TEXT, claim_expires_at BIGINT, routing_revision BIGINT, proof_checked_at BIGINT, proof_missing_since BIGINT);
 INSERT INTO domains VALUES (1, 1, 'example.test', 'unchecked', 1, TRUE, CURRENT_TIMESTAMP, CURRENT_TIMESTAMP, '', 'verified', 0, '{}', 0, 0, unixepoch(), 0);`); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"0029_plans.sql", "0035_stripe.sql", "0038_runtime_budget.sql", "0043_site_environment.sql", "0048_cron.sql", "0054_wordpress.sql", "0056_wordpress_staging.sql"} {
		migration, err := os.ReadFile("../../migrations/" + name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(string(migration)); err != nil {
			t.Fatal(err)
		}
	}

	seedJobActor(t, db, 42)
	if _, err := db.Exec(`INSERT INTO users (id,role,username,password_hash,status) VALUES (43,'client','client','x','active')`); err != nil {
		t.Fatal(err)
	}
	worker := NewWorker(sqlite.NewStore(db), nil, slog.Default(), nil)
	tenantID := int64(1)
	for _, tc := range []struct {
		name, action, input, want string
		tenant                    *int64
	}{
		{"forged account identity", "rotate_sftp_password", `{"tenant_linux_user":"forged"}`, "", &tenantID},
		{"tenant identity from storage", "rotate_sftp_password", `{"unix_uid":99999}`, "t0000000000000001", &tenantID},
		{"mysql client name", "mysql_create_user", `{"username":"t0000000000000001_user"}`, "t0000000000000001", &tenantID},
		{"overlapping database prefix", "mysql_drop_database", `{"db_name":"t0000000000000002_db"}`, "", &tenantID},
		{"overlapping user prefix", "mysql_grant", `{"db_name":"t0000000000000001_db","username":"t0000000000000002_user"}`, "", &tenantID},
		{"owned grant", "mysql_grant", `{"db_name":"t0000000000000001_db","username":"t0000000000000001_user"}`, "t0000000000000001", &tenantID},
		{"legacy drop with deleted record", "mysql_drop_database", `{"db_name":"t0000000000000001_deleted_db"}`, "t0000000000000001", &tenantID},
		{"owned routing domain", "update_domain_routing", `{"domains":["example.test"]}`, "t0000000000000001", &tenantID},
		{"unowned routing domain", "update_domain_routing", `{"domains":["other.test"]}`, "", &tenantID},
		{"unowned routing site", "update_domain_routing", `{"site_id":2}`, "", &tenantID},
		{"unowned restart", "site_restart", `{"site_id":2}`, "", &tenantID},
		{"unowned environment apply", SiteApplyEnvironment, `{"site_id":2}`, "", &tenantID},
		{"unowned runtime apply", SiteApplyRuntime, `{"site_id":2}`, "", &tenantID},
		{"unowned site delete", "site_delete", `{"site_id":2}`, "", &tenantID},
		{"invalid direct start", "site_start", `{"site_id":0}`, "", &tenantID},
		{"missing tenant", "rotate_sftp_password", `{}`, "", nil},
		{"legacy mailbox", "mailcow_delete_mailbox", `{"mailbox":"a@example.test"}`, "", &tenantID},
		{"unowned legacy mailbox", "mailcow_delete_mailbox", `{"mailbox":"a@other.test"}`, "", &tenantID},
		{"owned mailbox", "mailcow_edit_mailbox", `{"domain":"example.test","domain_id":1,"mailbox_id":1,"mailbox":"a@example.test"}`, "t0000000000000001", &tenantID},
		{"unowned mailbox", "mailcow_edit_mailbox", `{"domain":"other.test","mailbox":"a@other.test"}`, "", &tenantID},
		{"authorized deletion", "mailcow_delete_domain", `{"domain":"example.test","domain_id":1}`, "t0000000000000001", &tenantID},
		{"legacy deletion without a reservation", "mailcow_delete_domain", `{"domain":"removed.test"}`, "", &tenantID},
		{"unasserted deletion", "mailcow_delete_domain", `{"domain":"removed.test"}`, "", &tenantID},
		{"reassigned domain", "mailcow_delete_domain", `{"domain":"other.test"}`, "", &tenantID},
	} {
		t.Run(tc.name, func(t *testing.T) {
			payload := JobPayload{Action: tc.action, Input: json.RawMessage(tc.input)}
			_, tenant, err := worker.scopeJob(context.Background(), repository.Job{TenantID: tc.tenant}, &payload)
			if tenant != tc.want || (err == nil) != (tc.want != "") {
				t.Fatalf("tenant = %q, error = %v, want %q", tenant, err, tc.want)
			}
			if tc.name == "tenant identity from storage" && string(payload.Input) != `{"tenant_linux_user":"t0000000000000001","unix_uid":20000}` {
				t.Fatalf("worker did not replace the forged UID: %s", payload.Input)
			}
		})
	}
	for _, tc := range []struct {
		actor  int64
		domain string
		want   bool
	}{{42, "example.test", true}, {43, "example.test", false}, {42, "other.test", false}} {
		payload := JobPayload{Action: "mailcow_delete_domain", Input: json.RawMessage(fmt.Sprintf(`{"domain":%q,"domain_id":1,"force":true}`, tc.domain))}
		_, _, err := worker.scopeJob(t.Context(), repository.Job{TenantID: &tenantID, ActorID: tc.actor}, &payload)
		if (err == nil) != tc.want {
			t.Fatalf("forced deletion by actor %d for %s: %v", tc.actor, tc.domain, err)
		}
	}

}

func TestWorkerSecretLifecycle(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status repository.JobStatus
	}{
		{"success", repository.JobSucceeded},
		{"permanent failure after retry", repository.JobDead},
		{"wrong tenant ciphertext", repository.JobFailed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			db := mustOpenDB(t)
			seedJobsSchema(t, db)
			seedJobActor(t, db, 1)
			store := sqlite.NewStore(db)
			key := testSecretKey(t)
			tenantID := int64(1)

			const secret = `bad'\password"`
			raw, err := json.Marshal(map[string]string{"password": secret})
			if err != nil {
				t.Fatal(err)
			}
			payload := JobPayload{Action: "rotate_sftp_password", Input: raw}
			aadTenant := tenantID
			if tc.name == "wrong tenant ciphertext" {
				aadTenant++
			}
			if err := payload.SealSecrets(key, &aadTenant); err != nil {
				t.Fatal(err)
			}
			sealed, err := json.Marshal(payload)
			if err != nil {
				t.Fatal(err)
			}
			job, err := store.Jobs().Create(ctx, repository.Job{
				Type: "agent_action", ActorID: 1, TenantID: &tenantID,
				Status: repository.JobPending, Payload: string(sealed), MaxAttempts: 2,
			})
			if err != nil {
				t.Fatal(err)
			}

			agent := agenttest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if tc.name == "wrong tenant ciphertext" {
					t.Error("dispatched ciphertext bound to the wrong tenant")
				}
				var request agentclient.ExecuteRequest
				var input struct {
					Password string `json:"password"`
				}
				if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
					t.Error(err)
				}
				if err := json.Unmarshal(request.Payload, &input); err != nil || input.Password != secret {
					t.Error("agent did not receive original password")
				}
				if tc.status == repository.JobDead {
					w.WriteHeader(http.StatusBadRequest)
				}
				_ = json.NewEncoder(w).Encode(map[string]string{"status": "ok", "output": secret, "error": secret})
			}))
			defer agent.Close()
			worker := NewWorker(store, agentclient.New(agent.URL, "token"), slog.Default(), key)
			if err := worker.ProcessOnce(ctx); err != nil {
				t.Fatal(err)
			}
			if tc.name == "permanent failure after retry" {
				retry, err := store.Jobs().ByID(ctx, job.ID)
				if err != nil {
					t.Fatal(err)
				}
				if retry.Status != repository.JobPending || retry.Payload != job.Payload || retry.Error == nil || *retry.Error != "agent error (400)" {
					t.Fatal("retry must preserve ciphertext and discard the agent error body")
				}
				if _, err := db.Exec("UPDATE jobs SET next_run_at = CURRENT_TIMESTAMP WHERE id = ?", job.ID); err != nil {
					t.Fatal(err)
				}
				if err := worker.ProcessOnce(ctx); err != nil {
					t.Fatal(err)
				}
			}
			final, err := store.Jobs().ByID(ctx, job.ID)
			if err != nil {
				t.Fatal(err)
			}
			if final.Status != tc.status || final.FinishedAt == nil || !strings.Contains(final.Payload, `"password":"[redacted]"`) || strings.Contains(final.Payload, "enc:v1:") {
				t.Fatal("terminal job did not scrub its payload")
			}
			wantDetail := `{"result":"[redacted]"}`
			if tc.name == "permanent failure after retry" {
				wantDetail = "agent error (400)"
			}
			if tc.name == "wrong tenant ciphertext" {
				wantDetail = "unable to decrypt job payload"
			}
			if final.Error == nil || *final.Error != wantDetail {
				t.Fatal("unexpected stored result or error")
			}
		})
	}
}

func TestBackfillSecrets(t *testing.T) {
	ctx := context.Background()
	db := mustOpenDB(t)
	seedJobsSchema(t, db)
	seedJobActor(t, db, 1)
	store := sqlite.NewStore(db)
	key := testSecretKey(t)
	tenantID := int64(1)
	legacyError := "agent echoed old-password"
	for _, status := range []repository.JobStatus{repository.JobPending, repository.JobFailed, repository.JobSucceeded} {
		job, err := store.Jobs().Create(ctx, repository.Job{
			Type: "agent_action", ActorID: 1, TenantID: &tenantID, Status: status,
			Payload: `{"action":"mysql_create_user","input":{"password":"old-password"}}`,
			Error:   &legacyError,
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := BackfillSecrets(ctx, db, "sqlite", key); err != nil {
			t.Fatal(err)
		}
		upgraded, err := store.Jobs().ByID(ctx, job.ID)
		if err != nil {
			t.Fatal(err)
		}
		if upgraded.Error != nil || strings.Contains(upgraded.Payload, "old-password") || upgraded.Status != status {
			t.Fatal("legacy job upgrade retained plaintext or changed status")
		}
		if status == repository.JobPending {
			var payload JobPayload
			if err := json.Unmarshal([]byte(upgraded.Payload), &payload); err != nil {
				t.Fatal(err)
			}
			raw, sensitive, err := payload.openSecrets(key, &tenantID)
			if err != nil || !sensitive || string(raw) != `{"password":"old-password"}` {
				t.Fatal("legacy pending job lost its password")
			}
		} else if !strings.Contains(upgraded.Payload, `"password":"[redacted]"`) {
			t.Fatal("legacy terminal job was not scrubbed")
		}
		if err := BackfillSecrets(ctx, db, "sqlite", key); err != nil {
			t.Fatal(err)
		}
		reloaded, err := store.Jobs().ByID(ctx, job.ID)
		if err != nil || reloaded.Payload != upgraded.Payload {
			t.Fatal("legacy upgrade must be idempotent")
		}
	}
}

func testSecretKey(t *testing.T) *secretbox.Box {
	t.Helper()
	key, err := secretbox.ParseKey(strings.Repeat("ab", 32))
	if err != nil {
		t.Fatal(err)
	}
	return key
}

type webhookRoundTripper func(*http.Request) (*http.Response, error)

func (transport webhookRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	return transport(req)
}

func TestTenantWebhookFailureLogsExcludeDestination(t *testing.T) {
	var logs bytes.Buffer
	worker := NewWorker(nil, nil, slog.New(slog.NewJSONHandler(&logs, nil)), nil)
	const destination = "https://receiver.example.com/integration?secret=private-credential"
	worker.webhookClient = &http.Client{Transport: webhookRoundTripper(func(req *http.Request) (*http.Response, error) {
		if req.URL.String() != destination || req.Header.Get("X-Webhook-Signature") == "" {
			t.Fatal("webhook lost its destination or signature")
		}
		return nil, fmt.Errorf("transport echoed URL %s", req.URL)
	})}
	worker.deliverWebhook(repository.Webhook{ID: 27, URL: destination, Secret: "signing-key"}, repository.Job{ID: 72}, "job.failed", "detail")
	var entry map[string]any
	if err := json.Unmarshal(logs.Bytes(), &entry); err != nil {
		t.Fatal(err)
	}
	if entry["webhook_id"] != float64(27) || entry["error_class"] != "transport" || strings.Contains(logs.String(), "receiver.example.com") ||
		strings.Contains(logs.String(), "private-credential") || strings.Contains(logs.String(), "signing-key") {
		t.Fatalf("unexpected webhook diagnostic: %s", logs.String())
	}
}
