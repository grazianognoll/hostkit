package api

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/emanuele/hostkit/backend/internal/agentclient"
	"github.com/emanuele/hostkit/backend/internal/agenttest"
	"github.com/emanuele/hostkit/backend/internal/jobs"
	"github.com/emanuele/hostkit/backend/internal/secretbox"
	"github.com/emanuele/hostkit/backend/internal/storage/repository"
	"github.com/emanuele/hostkit/backend/internal/storage/sqlite"
	"github.com/emanuele/hostkit/backend/internal/storage/sqlite/migrator"
)

func TestManagedDatabaseLifecycle(t *testing.T) {
	t.Setenv("HOSTKIT_MYSQL_REMOTE_ENABLED", "1")
	db := mustOpenTestDB(t)
	db.SetMaxOpenConns(1)
	if err := migrator.Apply(db, os.DirFS("../../migrations"), false); err != nil {
		t.Fatal(err)
	}
	store := sqlite.NewStore(db)
	ctx := t.Context()
	tenant, err := store.Tenants().Create(ctx, repository.Tenant{ClientName: "managed", Status: "active"})
	if err != nil {
		t.Fatal(err)
	}
	other, err := store.Tenants().Create(ctx, repository.Tenant{ClientName: "foreign", Status: "active"})
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []int64{tenant.ID, other.ID} {
		execSQL(t, db, "INSERT INTO feature_toggles (tenant_id,feature_name,enabled) VALUES (?,'mysql',true)", id)
	}
	execSQL(t, db, "INSERT INTO users (id,tenant_id,role,username,password_hash,status) VALUES (100,?,'client','managed-client','unused','active')", tenant.ID)
	box, err := secretbox.ParseKey(strings.Repeat("2a", 32))
	if err != nil {
		t.Fatal(err)
	}
	const password = "encrypted-client-password"
	agent := agenttest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var call agentclient.ExecuteRequest
		if err := json.NewDecoder(r.Body).Decode(&call); err != nil {
			t.Error(err)
		}
		if call.Tenant != tenant.SystemID || !strings.Contains(string(call.Payload), tenant.SystemID+"_") {
			t.Error("incorrect tenant scope")
		}
		if (call.Action == "postgres_create_user" || call.Action == "mysql_set_remote") && !strings.Contains(string(call.Payload), password) {
			t.Error("agent did not receive unsealed password")
		}
		fmt.Fprint(w, `{"status":"ok","output":"confirmed"}`)
	}))
	defer agent.Close()
	server := NewServer(store, Config{JobSecrets: box})
	worker := jobs.NewWorker(store, agentclient.New(agent.URL, "token"), slog.Default(), box)
	request := func(kind, method, query, body string, actorTenant int64, code int) int64 {
		t.Helper()
		req := httptest.NewRequest(method, "/api/me/databases"+query, strings.NewReader(body))
		req = req.WithContext(context.WithValue(req.Context(), principalContextKey{}, Principal{
			User: repository.User{ID: 100, TenantID: &actorTenant, Role: repository.RoleClient},
		}))
		rec := httptest.NewRecorder()
		server.handleDatabaseResource(rec, req, kind)
		if rec.Code != code {
			t.Fatalf("%s %s = %d, want %d: %s", method, kind, rec.Code, code, rec.Body.String())
		}
		var response struct {
			JobID int64 `json:"job_id"`
		}
		_ = json.Unmarshal(rec.Body.Bytes(), &response)
		return response.JobID
	}
	check := func(kind string, id int64, status string) {
		t.Helper()
		op, err := store.DatabaseOperation(ctx, kind, tenant.ID, id)
		if err != nil || op.Status != status || (status == "failed" && op.LastError == "") {
			t.Fatalf("%s %d state = %+v, %v, want %s", kind, id, op, err, status)
		}
	}
	process := func() {
		t.Helper()
		if err := worker.ProcessOnce(ctx); err != nil {
			t.Fatal(err)
		}
	}
	jobID := request("user", "POST", "", `{"name":"app","engine":"postgres","password":"`+password+`"}`, tenant.ID, 202)
	u, err := store.ManagedDatabaseUsers().ByID(ctx, 1)
	if err != nil || u.TenantID != tenant.ID {
		t.Fatalf("unexpected user scope, %v", err)
	}
	job, err := store.Jobs().ByID(ctx, jobID)
	if err != nil || strings.Contains(job.Payload, password) {
		t.Fatal("plaintext password persisted in job")
	}
	check("user", 1, "provisioning")
	process()
	check("user", 1, "active")

	request("database", "POST", "", `{"name":"data","engine":"postgres"}`, tenant.ID, 202)
	check("database", 1, "provisioning")
	process()
	check("database", 1, "active")
	request("user", "POST", "", `{"name":"mysql_app","password":"`+password+`"}`, tenant.ID, 202)
	process()
	request("grant", "POST", "", `{"database_id":1,"user_id":2}`, tenant.ID, 409)
	request("user", "PUT", "?user_id=2", `{"remote_cidrs":["198.51.100.7"],"password":"`+password+`"}`, other.ID, 404)
	request("user", "PUT", "?user_id=2", `{"remote_cidrs":["198.51.100.7"],"password":"`+password+`"}`, tenant.ID, 202)
	check("user", 2, "provisioning")
	process()
	check("user", 2, "active")
	changed, err := store.ManagedDatabaseUsers().ByID(ctx, 2)
	if err != nil || changed.RemoteCIDRs != "198.51.100.7" {
		t.Fatalf("remote allowlist was not stored, %v", err)
	}
	request("grant", "POST", "", `{"database_id":1,"user_id":1}`, other.ID, 404)
	request("grant", "POST", "", `{"database_id":1,"user_id":1}`, tenant.ID, 202)
	check("grant", 1, "provisioning")
	process()
	check("grant", 1, "active")
	request("database", "DELETE", "?database_id=1", "", tenant.ID, 409)
	request("grant", "DELETE", "?grant_id=1", "", tenant.ID, 202)
	check("grant", 1, "deleting")
	process()
	request("database", "DELETE", "?database_id=1", "", other.ID, 404)
	jobID = request("database", "DELETE", "?database_id=1", "", tenant.ID, 202)
	check("database", 1, "deleting")
	// Force a terminal agent failure and verify the same operation can be retried.
	execSQL(t, db, "UPDATE jobs SET max_attempts=1 WHERE id=?", jobID)
	failing := jobs.NewWorker(store, nil, slog.Default(), box)
	if err := failing.ProcessOnce(ctx); err != nil {
		t.Fatal(err)
	}
	check("database", 1, "failed")
	request("database", "PATCH", "?database_id=1", `{}`, other.ID, 404)
	request("database", "PATCH", "?database_id=1", `{}`, tenant.ID, 202)
	check("database", 1, "deleting")
	process()
	if _, err := store.ManagedDatabases().ByID(ctx, 1); err == nil {
		t.Fatal("confirmed database deletion did not remove the record")
	}
}

func TestManagedDatabaseBrowserPreflight(t *testing.T) {
	server := NewServer(nil, Config{WebAuthnOrigin: "http://localhost:3000"})
	for _, tc := range []struct {
		origin, method string
		code           int
	}{
		{"http://localhost:3000", http.MethodPut, http.StatusNoContent},
		{"http://localhost:3000", http.MethodPatch, http.StatusNoContent},
		{"http://localhost:4444", http.MethodPut, http.StatusUnauthorized},
	} {
		req := httptest.NewRequest(http.MethodOptions, "/api/me/database-users", nil)
		req.Header.Set("Origin", tc.origin)
		req.Header.Set("Access-Control-Request-Method", tc.method)
		out := httptest.NewRecorder()
		server.Handler().ServeHTTP(out, req)
		if out.Code != tc.code {
			t.Errorf("preflight from %s = %d, want %d", tc.origin, out.Code, tc.code)
		}
		if tc.code == http.StatusNoContent && !strings.Contains(out.Header().Get("Access-Control-Allow-Methods"), tc.method) {
			t.Errorf("preflight did not allow %s", tc.method)
		}
	}
}

func TestDatabaseRemoteSourceValidation(t *testing.T) {
	if sources, err := validateRemoteSources(nil); err != nil || len(sources) != 0 {
		t.Fatal("empty allowlist should be accepted")
	}
	t.Setenv("HOSTKIT_MYSQL_REMOTE_ENABLED", "0")
	if _, err := validateRemoteSources([]string{"192.0.2.0/24"}); err == nil {
		t.Fatal("operator opt-in was bypassed")
	}
	t.Setenv("HOSTKIT_MYSQL_REMOTE_ENABLED", "1")
	if sources, err := validateRemoteSources([]string{"192.0.2.1/32", "198.51.100.0/24"}); err != nil || strings.Join(sources, " ") != "192.0.2.1 198.51.100.0/24" {
		t.Fatalf("unexpected allowed sources: %v, %v", sources, err)
	}
	for _, entries := range [][]string{
		{"198.51.100.2/24"}, {"172.30.9.20/32"}, {"0.0.0.0/0"},
		{"198.51.100.2", "198.51.100.2/32"}, {"198.51.100.2'%"},
		make([]string, 17),
	} {
		if _, err := validateRemoteSources(entries); err == nil {
			t.Errorf("accepted %v", entries)
		}
	}
}
