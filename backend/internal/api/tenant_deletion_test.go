package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/emanuele/hostkit/backend/internal/agentclient"
	"github.com/emanuele/hostkit/backend/internal/agenttest"
	"github.com/emanuele/hostkit/backend/internal/apikeys"
	"github.com/emanuele/hostkit/backend/internal/jobs"
	"github.com/emanuele/hostkit/backend/internal/secretbox"
	"github.com/emanuele/hostkit/backend/internal/storage/repository"
)

func TestTenantDeletion(t *testing.T) {
	for _, pg := range []bool{false, true} {
		t.Run(fmt.Sprintf("postgres=%t", pg), func(t *testing.T) { testTenantDeletion(t, pg) })
	}
}

func testTenantDeletion(t *testing.T, pg bool) {
	f := setupAPIKeyTest(t, pg)
	ctx := t.Context()
	id := *f.user.TenantID
	tenant, err := f.store.Tenants().ByID(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	site, err := f.store.Sites().Create(ctx, repository.Site{TenantID: id, Name: "owned", Runtime: "static"})
	if err != nil {
		t.Fatal(err)
	}
	path := fmt.Sprintf("/api/admin/tenants/%d/deletion", id)
	publicPath := fmt.Sprintf("/admin/tenants/%d/deletion", id)
	otherPath := fmt.Sprintf("/admin/tenants/%d/deletion", *f.other.TenantID)
	body := fmt.Sprintf(`{"confirm":true,"name":%q}`, tenant.ClientName)
	_, customer := f.issue(t, f.user, f.session, []string{apikeys.Read}, 300, nil)
	_, read := f.issue(t, f.admin, f.adminSession, []string{apikeys.AdminRead}, 300, nil)
	keyID, admin := f.issue(t, f.admin, f.adminSession, []string{apikeys.AdminWrite}, 300, nil)

	expectKeyStatus(t, f.call(POST, path, &f.session, "", body, ""), 403, "")
	expectKeyStatus(t, f.call(POST, path, nil, admin, body, ""), 403, "")
	badCSRF := f.adminSession
	badCSRF.CSRFToken = "incorrect"
	expectKeyStatus(t, f.call(POST, path, &badCSRF, "", body, ""), 403, "")
	expectKeyStatus(t, v1TestCall(f, POST, publicPath, read, body, ""), 403, "scope_forbidden")
	expectKeyStatus(t, v1TestCall(f, POST, otherPath, customer, body, ""), 403, "key_not_permitted")
	expectKeyStatus(t, v1TestCall(f, POST, otherPath, admin, body, ""), 400, "confirmation_required")
	expectKeyStatus(t, v1TestCall(f, POST, publicPath, admin, `{"confirm":true,"name":"wrong"}`, ""), 400, "confirmation_required")
	expectKeyStatus(t, v1TestCall(f, POST, publicPath+"?confirm=true", admin, fmt.Sprintf(`{"name":%q}`, tenant.ClientName), ""), 400, "invalid_request")
	expectKeyStatus(t, v1TestCall(f, POST, publicPath, admin, `{"confirm":"true","name":"keys-owner"}`, ""), 400, "validation_failed")
	expectKeyStatus(t, v1TestCall(f, POST, publicPath, admin, `{"confirm":true,"name":"keys-owner","tenant_id":2}`, ""), 400, "validation_failed")
	expectKeyStatus(t, v1TestCall(f, POST, publicPath, admin, body+"]", ""), 400, "validation_failed")
	preview := v1TestCall(f, GET, publicPath, admin, "", "")
	if preview.Code != 200 || !strings.Contains(preview.Body.String(), `"owned"`) || strings.Contains(preview.Body.String(), `"foreign"`) {
		t.Fatalf("preview: %d %s", preview.Code, preview.Body.String())
	}
	if _, err := f.store.Deletions().Get(ctx, id); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("preview or invalid request changed state: %v", err)
	}
	oldSession := f.adminSession
	oldSession.TokenID = "stale-tenant-deletion"
	oldSession, err = f.store.Sessions().Create(ctx, oldSession)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = f.db.Exec("UPDATE sessions SET created_at=$1 WHERE id=$2", time.Now().Add(-11*time.Minute).UTC(), oldSession.ID); err != nil {
		t.Fatal(err)
	}
	expectKeyStatus(t, f.call(POST, path, &oldSession, "", body, ""), 403, "")

	list := mcpRequest(f.handler, POST, admin, "", `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`)
	const tool = "post_admin_tenants_id_deletion"
	if list.Code != 200 || !strings.Contains(list.Body.String(), tool) {
		t.Fatalf("missing admin MCP tool: %d %s", list.Code, list.Body.String())
	}
	args := fmt.Sprintf(`{"id":"%d","name":%q}`, id, tenant.ClientName)
	for _, tc := range []struct{ key, args, reason string }{
		{customer, fmt.Sprintf(`{"id":"%d","name":%q,"confirm":true}`, id, tenant.ClientName), "scope_forbidden"},
		{admin, args, "confirmation_required"},
		{admin, fmt.Sprintf(`{"id":"%d","name":"wrong","confirm":true}`, id), "confirmation_required"},
	} {
		out := mcpRequest(f.handler, POST, tc.key, "", mcpCall(tool, tc.args))
		if !strings.Contains(out.Body.String(), tc.reason) {
			t.Fatalf("MCP confirmation/scope: %s", out.Body.String())
		}
	}
	args = fmt.Sprintf(`{"id":"%d","name":%q,"confirm":true}`, id, tenant.ClientName)
	out := mcpRequest(f.handler, POST, admin, "", mcpCall(tool, args))
	if !strings.Contains(out.Body.String(), "deleting") || strings.Contains(out.Body.String(), `"isError":true`) {
		t.Fatalf("MCP deletion: %s", out.Body.String())
	}
	if _, err := f.store.Sessions().ByTokenID(ctx, f.session.TokenID); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("customer session survived: %v", err)
	}
	expectKeyStatus(t, v1TestCall(f, GET, "/account", customer, "", ""), 401, "")
	expectKeyStatus(t, f.call(POST, "/api/auth/login", nil, "", `{"username":"keys-owner","password":"api-key-step-up-fixture"}`, ""), 401, "")
	expectKeyStatus(t, v1TestCall(f, POST, publicPath, admin, body, ""), 409, "conflict")
	expectKeyStatus(t, v1TestCall(f, POST, "/admin/tenants/deletion", admin, body, ""), 409, "conflict")
	if _, err := f.store.Jobs().Create(ctx, repository.Job{ActorID: f.user.ID, TenantID: &id, Status: repository.JobPending, Type: "agent_action"}); err == nil {
		t.Fatal("new tenant job admitted after deletion start")
	}

	var mu sync.Mutex
	var actions []string
	host := agenttest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request agentclient.ExecuteRequest
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			t.Error(err)
			w.WriteHeader(400)
			return
		}
		if request.Tenant != tenant.SystemID || r.Header.Get("X-Agent-Signature") == "" {
			t.Error("agent request lacks signed tenant scope")
		}
		mu.Lock()
		defer mu.Unlock()
		actions = append(actions, request.Action)
		if request.Action == "tenant_erase_host" && len(actions) == 2 {
			w.WriteHeader(500)
			return
		}
		writeJSON(w, 200, map[string]string{"status": "ok"})
	}))
	worker := jobs.NewWorker(f.store, agentclient.New(host.URL, "token"), slog.Default(), nil)
	worker.ConfigureTenantDeletion(time.Hour, nil, false)
	if err := worker.ProcessOnce(ctx); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("deletion entered the general worker lane: %v", err)
	}
	if err := worker.ProcessTenantDeletionOnce(ctx); err != nil {
		t.Fatal(err)
	}
	d, err := f.store.Deletions().Get(ctx, id)
	if err != nil || d.FailedStep != "host resources" || !slices.Contains(d.Completed, "suspend services") {
		t.Fatalf("failure checkpoint: %+v %v", d, err)
	}
	expectKeyStatus(t, f.call(POST, path, &f.adminSession, "", fmt.Sprintf(`{"confirm":true,"name":%q,"backups":"purge"}`, tenant.ClientName), ""), 409, "")
	expectKeyStatus(t, f.call(POST, path, &f.adminSession, "", body, ""), 202, "")
	if err := worker.ProcessTenantDeletionOnce(ctx); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	if !slices.Equal(actions, []string{"tenant_deletion_suspend", "tenant_erase_host", "tenant_erase_host"}) {
		t.Errorf("retry called: %v", actions)
	}
	mu.Unlock()

	if got, err := f.store.Tenants().ByID(ctx, id); err != nil || got.Status != "deleted" {
		t.Fatalf("tombstone: %+v %v", got, err)
	}
	if _, err := f.store.Sites().ByID(ctx, site.ID); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("owned site survived: %v", err)
	}
	if _, err := f.store.Sites().ByID(ctx, f.foreignSite); err != nil {
		t.Fatalf("foreign site changed: %v", err)
	}
	if _, err := f.store.APIKeys().ByPrefix(ctx, keyID.Prefix); err != nil {
		t.Fatalf("admin key was removed: %v", err)
	}
	if _, err := f.store.Tenants().Create(ctx, repository.Tenant{ClientName: tenant.ClientName, Status: "active"}); err == nil {
		t.Fatal("name reused before cooldown")
	}
	if _, err := f.db.Exec("UPDATE tenant_deletions SET reserved_until=$1 WHERE tenant_id=$2", time.Now().Add(-time.Second).Unix(), id); err != nil {
		t.Fatal(err)
	}
	if replacement, err := f.store.Tenants().Create(ctx, repository.Tenant{ClientName: tenant.ClientName, Status: "active"}); err != nil || replacement.SystemID == tenant.SystemID {
		t.Fatalf("name reuse failed: %+v %v", replacement, err)
	}
	audit, err := f.store.AuditLogs().List(ctx, repository.AuditFilter{TenantID: &id, Limit: 100})
	if err != nil || !slices.ContainsFunc(audit, func(item repository.AuditLog) bool {
		return item.Action == "tenant.deletion.finalize" && item.ActorID == f.admin.ID
	}) {
		t.Fatalf("missing audit outcome: %v", err)
	}
}

type deletionBillingFake struct {
	got       repository.StripeState
	periodEnd bool
}

func (f *deletionBillingFake) CancelTenantSubscription(_ context.Context, state repository.StripeState, periodEnd bool) error {
	f.got, f.periodEnd = state, periodEnd
	return nil
}

func TestTenantDeletionBackupRetention(t *testing.T) {
	for _, pg := range []bool{false, true} {
		t.Run(fmt.Sprintf("postgres=%t", pg), func(t *testing.T) {
			for _, choice := range []string{"keep", "purge"} {
				t.Run(choice, func(t *testing.T) { testTenantDeletionBackupRetention(t, pg, choice) })
			}
		})
	}
}

func testTenantDeletionBackupRetention(t *testing.T, pg bool, choice string) {
	f := setupAPIKeyTest(t, pg)
	ctx := t.Context()
	id := *f.user.TenantID
	tenant, err := f.store.Tenants().ByID(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	box, err := secretbox.ParseKey(strings.Repeat("3", 64))
	if err != nil {
		t.Fatal(err)
	}
	password := strings.Repeat("a", 64)
	envelope, err := box.Seal([]byte(password), []byte("hostkit-restic:"+tenant.SystemID))
	if err != nil {
		t.Fatal(err)
	}
	if err := f.store.Backups().SavePassword(ctx, id, envelope); err != nil {
		t.Fatal(err)
	}
	state := repository.StripeState{TenantID: id, Provider: "stripe", CustomerID: "cus_tenant", SubscriptionID: "sub_tenant"}
	if err := f.store.Billing().SaveStripeState(ctx, state); err != nil {
		t.Fatal(err)
	}
	billing := &deletionBillingFake{}
	var purged atomic.Int32
	server := agenttest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req agentclient.ExecuteRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Tenant != tenant.SystemID {
			t.Error("invalid agent identity or JSON")
			w.WriteHeader(400)
			return
		}
		if req.Action == "backup_purge" {
			var input map[string]string
			if json.Unmarshal(req.Payload, &input) != nil || input["repository_password"] != password {
				t.Error("missing scoped repository credential")
			}
			purged.Add(1)
		}
		writeJSON(w, 200, map[string]string{"status": "ok"})
	}))
	worker := jobs.NewWorker(f.store, agentclient.New(server.URL, "test-agent"), slog.Default(), box)
	worker.ConfigureTenantDeletion(time.Hour, billing, true)
	if _, err := f.store.Deletions().Begin(ctx, id, f.admin.ID, tenant.ClientName, choice); err != nil {
		t.Fatal(err)
	}
	if err := worker.ProcessTenantDeletionOnce(ctx); err != nil {
		t.Fatal(err)
	}
	d, err := f.store.Deletions().Get(ctx, id)
	if err != nil || d.FailedStep != "" {
		t.Fatalf("deletion: %+v %v", d, err)
	}
	if billing.got != state || !billing.periodEnd {
		t.Fatalf("unexpected billing cancellation target or policy: %+v", billing)
	}
	if choice == "keep" {
		if purged.Load() != 0 || d.BackupsExpireAt <= time.Now().Unix() || d.BackupsPurgedAt != 0 {
			t.Fatalf("backups not retained: %+v", d)
		}
		if p, err := jobs.ExportBackupPassword(ctx, f.store, box, tenant); err != nil || p != password {
			t.Fatal("retained backup cannot be recovered")
		}
		if err := f.store.Deletions().ScheduleBackupExpiry(ctx, time.Now().Unix()); err != nil {
			t.Fatal(err)
		}
		if err := worker.ProcessTenantDeletionOnce(ctx); !errors.Is(err, sql.ErrNoRows) {
			t.Fatalf("expiry ran early: %v", err)
		}
		expiry := time.Now().Add(-time.Second).Unix()
		if _, err := f.db.Exec("UPDATE tenant_deletions SET backups_expire_at=$1 WHERE tenant_id=$2", expiry, id); err != nil {
			t.Fatal(err)
		}
		for range 2 {
			if err := f.store.Deletions().ScheduleBackupExpiry(ctx, time.Now().Unix()); err != nil {
				t.Fatal(err)
			}
		}
		if err := worker.ProcessTenantDeletionOnce(ctx); err != nil {
			t.Fatal(err)
		}
		if err := worker.ProcessTenantDeletionOnce(ctx); !errors.Is(err, sql.ErrNoRows) {
			t.Fatalf("expiry duplicated: %v", err)
		}
		d, err = f.store.Deletions().Get(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
	}
	if purged.Load() != 1 || d.BackupsPurgedAt == 0 {
		t.Fatalf("backup purge was not recorded: %+v", d)
	}
	if _, err := f.store.Backups().Password(ctx, id); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("encrypted repository password survived purge: %v", err)
	}
}
