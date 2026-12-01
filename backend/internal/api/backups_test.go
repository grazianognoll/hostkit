package api

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/emanuele/hostkit/backend/internal/storage/repository"
	"github.com/emanuele/hostkit/backend/internal/storage/sqlite"
	"github.com/emanuele/hostkit/backend/internal/storage/sqlite/migrator"
)

func TestBackupRestoreRequiresTenantOwnedResources(t *testing.T) {
	db := mustOpenTestDB(t)
	db.SetMaxOpenConns(1)
	if err := migrator.Apply(db, os.DirFS("../../migrations"), false); err != nil {
		t.Fatal(err)
	}
	store := sqlite.NewStore(db)
	ctx := t.Context()
	tenant, err := store.Tenants().Create(ctx, repository.Tenant{ClientName: "client", Status: "active"})
	if err != nil {
		t.Fatal(err)
	}
	other, err := store.Tenants().Create(ctx, repository.Tenant{ClientName: "foreign", Status: "active"})
	if err != nil {
		t.Fatal(err)
	}
	user, err := store.Users().Create(ctx, repository.User{TenantID: &tenant.ID, Role: repository.RoleClient, Username: "client", PasswordHash: "unused", Status: "active"})
	if err != nil {
		t.Fatal(err)
	}
	local, err := store.ManagedDatabases().Create(ctx, repository.ManagedDatabase{TenantID: tenant.ID, Engine: "mysql", DBName: tenant.SystemID + "_db", Status: "active"})
	if err != nil {
		t.Fatal(err)
	}
	foreign, err := store.ManagedDatabases().Create(ctx, repository.ManagedDatabase{TenantID: other.ID, Engine: "mysql", DBName: other.SystemID + "_db", Status: "active"})
	if err != nil {
		t.Fatal(err)
	}
	stage, err := store.ManagedDatabases().Create(ctx, repository.ManagedDatabase{TenantID: tenant.ID, Engine: "mysql", DBName: tenant.SystemID + "_stage", Status: "active"})
	if err != nil {
		t.Fatal(err)
	}
	server := NewServer(store, Config{BackupsEnabled: true})
	post := func(source, dest int64, confirm bool, want int) {
		t.Helper()
		body := fmt.Sprintf(`{"action":"restore","restore":{"kind":"mysql","resource_id":%d,"destination_id":%d,"snapshot":"%s","target":"s3","mode":"import","confirm":%t}}`, source, dest, strings.Repeat("a", 64), confirm)
		req := httptest.NewRequest(http.MethodPost, fmt.Sprintf("/api/me/backups?tenant_id=%d", other.ID), strings.NewReader(body))
		req = req.WithContext(context.WithValue(req.Context(), principalContextKey{}, Principal{User: user}))
		rec := httptest.NewRecorder()
		server.handleBackups(rec, req)
		if rec.Code != want {
			t.Fatalf("restore %d -> %d = %d want %d (%s)", source, dest, rec.Code, want, rec.Body.String())
		}
	}
	post(local.ID, local.ID, false, http.StatusBadRequest)
	post(foreign.ID, local.ID, true, http.StatusNotFound)
	post(local.ID, foreign.ID, true, http.StatusNotFound)
	post(local.ID, local.ID, true, http.StatusBadRequest)
	stage.Status = "over_quota"
	if _, err := store.ManagedDatabases().Update(ctx, stage); err != nil {
		t.Fatal(err)
	}
	post(local.ID, stage.ID, true, http.StatusNotFound)
	stage.Status = "active"
	if _, err := store.ManagedDatabases().Update(ctx, stage); err != nil {
		t.Fatal(err)
	}
	post(local.ID, stage.ID, true, http.StatusAccepted)
	runs, err := store.Backups().Recent(ctx, tenant.ID, 10)
	if err != nil || len(runs) != 1 {
		t.Fatalf("tenant runs %+v: %v", runs, err)
	}
}
