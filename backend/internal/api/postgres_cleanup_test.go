package api

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/emanuele/hostkit/backend/internal/agentclient"
	"github.com/emanuele/hostkit/backend/internal/agenttest"
	"github.com/emanuele/hostkit/backend/internal/storage/repository"
	"github.com/emanuele/hostkit/backend/internal/storage/sqlite"
	"github.com/emanuele/hostkit/backend/internal/storage/sqlite/migrator"
)

func TestPostgresCleanupAPI(t *testing.T) {
	ctx := t.Context()
	sqlDB := mustOpenTestDB(t)
	sqlDB.SetMaxOpenConns(1)
	if err := migrator.Apply(sqlDB, os.DirFS("../../migrations"), false); err != nil {
		t.Fatal(err)
	}
	store := sqlite.NewStore(sqlDB)
	addTenant := func(name string) repository.Tenant {
		t.Helper()
		tenant, err := store.Tenants().Create(ctx, repository.Tenant{ClientName: name, Status: "active"})
		if err != nil {
			t.Fatal(err)
		}
		return tenant
	}
	tenant, foreign := addTenant("cleanup"), addTenant("foreign")
	db, err := store.ManagedDatabases().Create(ctx, repository.ManagedDatabase{
		TenantID: tenant.ID, Engine: "postgres", DBName: tenant.SystemID + "_db",
		Status: "over_quota", SizeLimitMB: 100, QuotaBlockLimitMB: 100,
	})
	if err != nil {
		t.Fatal(err)
	}
	otherDB, err := store.ManagedDatabases().Create(ctx, repository.ManagedDatabase{
		TenantID: tenant.ID, Engine: "postgres", DBName: tenant.SystemID + "_another_db",
		Status: "over_quota", SizeLimitMB: 100,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.ManagedDatabases().Update(ctx, db); err != nil {
		t.Fatal(err)
	}
	for _, owner := range []repository.Tenant{tenant, foreign} {
		if _, err := store.ManagedDatabaseUsers().Create(ctx, repository.ManagedDatabaseUser{
			TenantID: owner.ID, Engine: "postgres", Username: owner.SystemID + "_app", Status: "active",
		}); err != nil {
			t.Fatal(err)
		}
	}
	execSQL(t, sqlDB, "INSERT INTO users (id,tenant_id,role,username,password_hash,status) VALUES (10,?,'client','cleanup-client','unused','active'), (11,?,'client','other-client','unused','active'), (12,NULL,'admin','cleanup-admin','unused','active')", tenant.ID, foreign.ID)
	for _, id := range []int64{10, 11, 12} {
		_, err := store.Sessions().Create(ctx, repository.Session{
			UserID: id, TokenID: fmt.Sprint(id), CSRFToken: "token", ExpiresAt: time.Now().Add(time.Hour),
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	var cleanupCalls, restoreCalls atomic.Int32
	agent := agenttest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req agentclient.ExecuteRequest
		var payload struct {
			Database  string    `json:"db_name"`
			Operation string    `json:"operation"`
			Roles     []string  `json:"roles"`
			ExpiresAt time.Time `json:"expires_at"`
			Restore   bool      `json:"restore"`
			OverQuota bool      `json:"over_quota"`
		}
		if json.NewDecoder(r.Body).Decode(&req) != nil || req.Tenant != tenant.SystemID ||
			json.Unmarshal(req.Payload, &payload) != nil || payload.Database != db.DBName {
			t.Error("incorrect agent scope")
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		switch req.Action {
		case "postgres_cleanup":
			cleanupCalls.Add(1)
			if len(payload.Roles) != 1 || payload.Roles[0] != tenant.SystemID+"_app" || !payload.ExpiresAt.After(time.Now()) {
				t.Error("incorrect managed roles or cleanup deadline")
			}
			switch payload.Operation {
			case "vacuum":
				w.WriteHeader(http.StatusBadRequest)
			case "list":
				fmt.Fprint(w, `{"status":"ok","output":"{\"usage_bytes\":94371840,\"tables\":[]}"}`)
			case "drop":
				fmt.Fprint(w, `{"status":"ok","output":"{\"usage_bytes\":10485760}"}`)
			default:
				t.Errorf("unexpected cleanup action %q", payload.Operation)
			}
		case "postgres_apply_quota":
			restoreCalls.Add(1)
			if !payload.Restore || payload.OverQuota {
				t.Error("incorrect quota recovery")
			}
			fmt.Fprint(w, `{"status":"ok"}`)
		default:
			t.Errorf("unexpected agent action %q", req.Action)
		}
	}))
	defer agent.Close()
	server := NewServer(store, Config{AgentClient: agentclient.New(agent.URL, "test-token"), DisableAdminMFA: true, PostgresCleanupMaxOpens: 2})
	handler := server.Handler()
	request := func(actor int, method, suffix, body string, csrf bool, code int, databaseIDs ...int64) cleanupState {
		t.Helper()
		path := "/api/me/databases/cleanup"
		if actor == 12 {
			path = "/api/admin/databases/cleanup"
		}
		id := db.ID
		if len(databaseIDs) != 0 {
			id = databaseIDs[0]
		}
		req := httptest.NewRequest(method, fmt.Sprintf("%s%s?database_id=%d", path, suffix, id), strings.NewReader(body))
		req.AddCookie(&http.Cookie{Name: sessionCookieName, Value: fmt.Sprint(actor)})
		if csrf {
			req.Header.Set(csrfHeaderName, "token")
		}
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != code {
			t.Fatalf("%s %s for %d: %d want %d: %s", method, path+suffix, actor, rec.Code, code, rec.Body.String())
		}
		var state cleanupState
		if rec.Code == 200 && suffix == "" {
			if err := json.Unmarshal(rec.Body.Bytes(), &state); err != nil {
				t.Fatal(err)
			}
		}
		return state
	}
	request(11, "POST", "", "", true, 404)
	request(10, "POST", "", "", false, 403)
	request(10, "POST", "", `{"duration_minutes":60}`, true, 400)
	request(12, "POST", "", `{"duration_minutes":241}`, true, 400)
	request(10, "POST", "/operations", `{"operation":"list"}`, true, 409)
	if state := request(10, "POST", "", "", true, 200); state.RemainingOpens != 1 || state.Window == nil ||
		state.Window.ExpiresAt.Sub(state.Window.OpenedAt) != 30*time.Minute {
		t.Fatalf("unexpected customer window: %+v", state)
	}
	request(10, "POST", "", "", true, 409)
	request(11, "POST", "/operations", `{"operation":"list"}`, true, 404)
	request(10, "POST", "/operations", `{"operation":"drop","schema":"public","table":"x","db_name":"foreign"}`, true, 400)
	request(10, "PUT", "/operations", `{"operation":"list"}`, true, 405)
	request(10, "POST", "/operations", `{"operation":"list"}`, true, 200)
	if restoreCalls.Load() != 0 {
		t.Fatal("window restored login at the quota recovery boundary")
	}
	request(10, "POST", "/operations", `{"operation":"vacuum","full":true}`, true, 502)
	request(10, "DELETE", "", "", true, 200)
	request(10, "POST", "", "", true, 200)
	request(12, "DELETE", "", "", true, 200)
	request(10, "POST", "", "", true, 429)
	request(10, "POST", "", "", true, 429, otherDB.ID)
	if state := request(12, "POST", "", `{"duration_minutes":240}`, true, 200); state.RemainingOpens != 0 || state.Window == nil ||
		state.Window.ExpiresAt.Sub(state.Window.OpenedAt) != 4*time.Hour {
		t.Fatalf("unexpected admin window: %+v", state)
	}
	request(10, "POST", "/operations", `{"operation":"drop","schema":"public","table":"archive"}`, true, 200)
	if state := request(10, "GET", "", "", true, 200); state.Window != nil {
		t.Fatal("recovered database still had a cleanup window")
	}
	if cleanupCalls.Load() != 3 || restoreCalls.Load() != 1 {
		t.Fatalf("cleanup calls %d, quota restores %d", cleanupCalls.Load(), restoreCalls.Load())
	}
	current, err := store.ManagedDatabases().ByID(ctx, db.ID)
	if err != nil || current.Status != "active" || current.UsageBytes != 10485760 {
		t.Fatalf("recovered database = %+v, %v", current, err)
	}
	if _, err := store.PostgresCleanup().ActiveWindow(ctx, tenant.ID, db.ID); err != sql.ErrNoRows {
		t.Fatalf("active window query = %v", err)
	}
	logs, err := store.AuditLogs().List(ctx, repository.AuditFilter{TenantID: &tenant.ID, Limit: 100})
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, entry := range logs {
		if entry.Action == "database.cleanup.close" {
			var window repository.CleanupWindow
			if json.Unmarshal([]byte(entry.Metadata), &window) != nil || window.ClosedAt == nil || window.OpenedBy == 0 {
				t.Fatalf("incomplete close audit: %+v", entry)
			}
			seen[window.ClosedReason] = true
		}
		seen[entry.Action+"/"+entry.Result] = true
	}
	for _, expected := range []string{"closed_by_admin", "closed_by_user", "under_quota", "database.cleanup.open/success",
		"database.cleanup.drop/attempt", "database.cleanup.drop/success", "database.cleanup.list/success", "database.cleanup.vacuum/failure"} {
		if !seen[expected] {
			t.Errorf("missing audit record for %s", expected)
		}
	}
}
