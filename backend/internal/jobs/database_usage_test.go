package jobs

import (
	"database/sql"
	"encoding/json"
	"log/slog"
	"net/http"
	"os"
	"reflect"
	"testing"
	"time"

	"github.com/emanuele/hostkit/backend/internal/agentclient"
	"github.com/emanuele/hostkit/backend/internal/agenttest"
	"github.com/emanuele/hostkit/backend/internal/storage/repository"
	"github.com/emanuele/hostkit/backend/internal/storage/sqlite"
	"github.com/emanuele/hostkit/backend/internal/storage/sqlite/migrator"
)

func TestDatabaseQuotaHysteresis(t *testing.T) {
	for _, tc := range []struct {
		usage, limit int64
		wasLocked    bool
		percent      int
		want         bool
	}{
		{100, 100, false, 90, false},
		{101, 100, false, 90, true},
		{95, 100, true, 90, true},
		{90, 100, true, 90, true},
		{89, 100, true, 90, false},
		{80, 100, true, 85, false},
		{81, 100, true, 75, true},
		{100, 0, true, 90, false},
	} {
		if got := databaseOverQuota(tc.usage, tc.limit, tc.wasLocked, tc.percent); got != tc.want {
			t.Errorf("%+v yielded %v", tc, got)
		}
	}
}

func TestPostgresQuotaReconciliation(t *testing.T) {
	ctx := t.Context()
	sqlDB := mustOpenDB(t)
	if err := migrator.Apply(sqlDB, os.DirFS("../../migrations"), false); err != nil {
		t.Fatal(err)
	}
	store := sqlite.NewStore(sqlDB)
	tenant, err := store.Tenants().Create(ctx, repository.Tenant{ClientName: "Quota tenant", Status: "active"})
	if err != nil {
		t.Fatal(err)
	}
	db, err := store.ManagedDatabases().Create(ctx, repository.ManagedDatabase{
		TenantID: tenant.ID, Engine: "postgres", DBName: tenant.SystemID + "_db", Status: "active", SizeLimitMB: 100,
	})
	if err != nil {
		t.Fatal(err)
	}
	addGrant := func(suffix, status string) string {
		t.Helper()
		role := tenant.SystemID + "_" + suffix
		user, err := store.ManagedDatabaseUsers().Create(ctx, repository.ManagedDatabaseUser{
			TenantID: tenant.ID, Engine: "postgres", Username: role, Status: "active",
		})
		if err != nil {
			t.Fatal(err)
		}
		grant, err := store.ManagedDatabaseGrants().Create(ctx, repository.ManagedDatabaseGrant{
			DatabaseID: db.ID, UserID: user.ID, Privilege: "ALL",
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := store.SetDatabaseOperation(ctx, "grant", tenant.ID, grant.ID, repository.DatabaseOperation{Status: status}); err != nil {
			t.Fatal(err)
		}
		target := DatabaseTarget{Kind: "grant", ID: grant.ID}
		fields, err := target.Input(ctx, store, tenant.ID, "postgres_grant")
		if err != nil || fields["over_quota"] != (db.Status == "over_quota") {
			t.Fatalf("wrong quota policy on new grant: %v, %v", fields, err)
		}
		return role
	}
	first := addGrant("first", "active")
	addGrant("deleting", "deleting")
	type quotaRequest struct {
		DBName    string   `json:"db_name"`
		OverQuota bool     `json:"over_quota"`
		Restore   bool     `json:"restore"`
		Roles     []string `json:"roles"`
	}
	requests := make(chan quotaRequest, 1)
	responses := make(chan bool, 1)
	srv := agenttest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req agentclient.ExecuteRequest
		var input quotaRequest
		if json.NewDecoder(r.Body).Decode(&req) != nil || req.Tenant != tenant.SystemID ||
			req.Action != "postgres_apply_quota" || json.Unmarshal(req.Payload, &input) != nil {
			t.Error("invalid tenant-scoped quota request")
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		requests <- input
		if <-responses {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		_, _ = w.Write([]byte(`{"status":"ok"}`))
	}))
	defer srv.Close()
	client := agentclient.New(srv.URL, "test-quota-token")
	worker := NewWorker(store, client, slog.Default(), nil)
	step := func(usageMB, limitMB int, fail bool, wantStatus string, restore bool, roles ...string) {
		t.Helper()
		db.UsageBytes, db.SizeLimitMB = int64(usageMB)*1024*1024, limitMB
		responses <- fail
		err := worker.reconcileDatabaseQuota(ctx, client, tenant, &db, 90)
		if (err != nil) != fail || db.Status != wantStatus {
			t.Fatalf("usage/limit %d/%d: status %s, err %v", usageMB, limitMB, db.Status, err)
		}
		select {
		case request := <-requests:
			if request.DBName != db.DBName || request.Restore != restore ||
				request.OverQuota != (wantStatus == "over_quota" && !restore) || !reflect.DeepEqual(request.Roles, roles) {
				t.Fatalf("unexpected request for %d/%d: %+v", usageMB, limitMB, request)
			}
		default:
			t.Fatal("missing quota request")
		}
		db, err = store.ManagedDatabases().Update(ctx, db)
		if err != nil {
			t.Fatal(err)
		}
	}
	step(100, 100, false, "active", false, first)
	step(101, 100, true, "over_quota", false)
	if db.LastError == "" || db.QuotaBlockLimitMB != 100 {
		t.Fatalf("failed block did not preserve intent: %+v", db)
	}
	second := addGrant("second", "active")
	now := time.Now().UTC()
	if err := store.PostgresCleanup().OpenWindow(ctx, repository.CleanupWindow{
		DatabaseID: db.ID, TenantID: tenant.ID, OpenedBy: 1, OpenedAt: now, ExpiresAt: now.Add(time.Minute),
	}, true); err != nil {
		t.Fatal(err)
	}
	step(95, 100, false, "over_quota", false)
	step(90, 100, false, "over_quota", false)
	if _, err := store.PostgresCleanup().ActiveWindow(ctx, tenant.ID, db.ID); err != nil {
		t.Fatalf("still over-quota window closed: %v", err)
	}
	step(89, 100, true, "over_quota", true, first, second)
	if _, err := store.PostgresCleanup().ActiveWindow(ctx, tenant.ID, db.ID); err != sql.ErrNoRows {
		t.Fatalf("recovered window remained open after unsuccessful ACL restore: %v", err)
	}
	step(89, 100, false, "active", true, first, second)
	step(105, 100, false, "over_quota", false)
	step(105, 102, false, "over_quota", false)
	step(105, 110, false, "active", true, first, second)
	if db.LastError != "" || db.QuotaBlockLimitMB != 0 {
		t.Fatalf("restore did not clear block metadata: %+v", db)
	}
}
