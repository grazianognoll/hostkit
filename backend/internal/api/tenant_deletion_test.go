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
	otherID := *f.other.TenantID
	cron := f.store.Cron()
	now := time.Now().Unix()
	createCron := func(tenant int64) repository.CronJob {
		t.Helper()
		j, err := cron.Create(ctx, repository.CronJob{TenantID: tenant, Schedule: "@daily", Timeout: 15, Enabled: true})
		if err != nil {
			t.Fatal(err)
		}
		if err := cron.Request(ctx, tenant, j.ID, now); err != nil {
			t.Fatal(err)
		}
		return j
	}
	ownedCron, foreignCron := createCron(id), createCron(otherID)
	for invoice, tenantID := range map[string]int64{"in_owned": id, "in_foreign": otherID} {
		customer := "cus_" + invoice
		billing := f.store.Billing()
		if err := billing.SaveStripeState(ctx, repository.StripeState{TenantID: tenantID, Provider: "stripe", CustomerID: customer}); err != nil {
			t.Fatal(err)
		}
		if err := billing.SaveStripeInvoice(ctx, customer, 1, repository.StripeInvoice{ID: invoice, TenantID: tenantID, HostedURL: "https://invoice.example.test/private"}); err != nil {
			t.Fatal(err)
		}
	}
	notifications := f.store.Notifications()
	off := false
	for _, user := range []repository.User{f.user, f.other} {
		if _, err := notifications.SetPreferences(ctx, user.ID, &off, nil); err != nil {
			t.Fatal(err)
		}
		if err := f.store.WithDatabaseTransaction(ctx, *user.TenantID, func(ctx context.Context) error {
			return notifications.SetContact(ctx, user.ID, user.Username+"@example.test")
		}); err != nil {
			t.Fatal(err)
		}
	}
	enqueue := func(key, status string, user int64) {
		t.Helper()
		if err := notifications.Enqueue(ctx, repository.Notification{
			Key: key, UserID: &user, Recipient: "private@example.test", Template: key,
			Params: "private-content", Status: status, CreatedAt: now, AvailableAt: now,
		}); err != nil {
			t.Fatal(err)
		}
	}
	enqueue("first-leased", "pending", f.user.ID)
	leased, err := notifications.Claim(ctx, now, now+90, "test-lease")
	if err != nil {
		t.Fatal(err)
	}
	enqueue("second-owned-pending", "pending", f.user.ID)
	enqueue("third-foreign-pending", "pending", f.other.ID)
	enqueue("fourth-owned-sent", "sent", f.user.ID)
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
	for _, expected := range []string{`"cron jobs"`, `"notification preferences"`, `"pending notifications"`, `"second-owned-pending"`, `"cached Stripe invoices"`, `"in_owned"`} {
		if !strings.Contains(preview.Body.String(), expected) {
			t.Fatalf("preview omitted %s: %s", expected, preview.Body.String())
		}
	}
	for _, private := range []string{"third-foreign-pending", "private@example.test", "private-content", "in_foreign", "invoice.example.test"} {
		if strings.Contains(preview.Body.String(), private) {
			t.Fatalf("preview exposed %s", private)
		}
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

	if _, err := cron.Claim(ctx, id, ownedCron.ID, now); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("deleting tenant's cron was claimable: %v", err)
	}
	if _, err := cron.Claim(ctx, otherID, foreignCron.ID, now); err != nil {
		t.Fatalf("foreign cron was blocked: %v", err)
	}
	if err := notifications.BeginSubmission(ctx, leased, now); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("leased email could still be submitted: %v", err)
	}
	if _, err := notifications.SetPreferences(ctx, f.user.ID, &off, nil); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("deleting user's preferences could still be written: %v", err)
	}
	enqueue("late-notification", "pending", f.user.ID)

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
	for _, step := range []string{"cron jobs", "notifications"} {
		if !slices.Contains(d.Completed, step) {
			t.Fatalf("missing cleanup checkpoint %q: %+v", step, d)
		}
	}
	if _, err := cron.Get(ctx, id, ownedCron.ID); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("owned cron survived: %v", err)
	}
	if _, err := cron.Get(ctx, otherID, foreignCron.ID); err != nil {
		t.Fatalf("foreign cron changed: %v", err)
	}
	notificationsByUser := func(user int64) (int, string, string, string) {
		t.Helper()
		var count int
		var recipient, params, status string
		err := f.db.QueryRow("SELECT COUNT(*),MIN(recipient),MIN(params),MIN(status) FROM notification_outbox WHERE user_id=$1", user).
			Scan(&count, &recipient, &params, &status)
		if err != nil {
			t.Fatal(err)
		}
		return count, recipient, params, status
	}
	if count, recipient, params, status := notificationsByUser(f.user.ID); count != 1 || recipient != "" || params != "" || status != "sent" {
		t.Fatalf("owned notification cleanup left %d rows with status %q", count, status)
	}
	if count, recipient, params, status := notificationsByUser(f.other.ID); count != 1 || recipient != "private@example.test" || params != "private-content" || status != "pending" {
		t.Fatalf("foreign notification changed: %d rows with status %q", count, status)
	}
	for _, user := range []repository.User{f.user, f.other} {
		prefs, err := notifications.Preferences(ctx, user.ID)
		if err != nil || prefs.Quota != (user.ID == f.user.ID) {
			t.Fatalf("incorrect preferences after cleanup for user %d: %+v, %v", user.ID, prefs, err)
		}
		contact, err := notifications.Contact(ctx, user.ID)
		if err != nil || (contact == "") != (user.ID == f.user.ID) {
			t.Fatalf("incorrect contact after cleanup for user %d: %v", user.ID, err)
		}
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
	var ownedInvoices, foreignInvoices int
	if err := f.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM stripe_invoices WHERE tenant_id=$1", id).Scan(&ownedInvoices); err != nil || ownedInvoices != 0 {
		t.Fatalf("owned invoice cache: %d rows, %v", ownedInvoices, err)
	}
	if err := f.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM stripe_invoices WHERE tenant_id=$1", otherID).Scan(&foreignInvoices); err != nil || foreignInvoices != 1 {
		t.Fatalf("foreign invoice cache: %d rows, %v", foreignInvoices, err)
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

func TestTenantDeletionWaitsForAdmittedNotification(t *testing.T) {
	for _, pg := range []bool{false, true} {
		t.Run(fmt.Sprintf("postgres=%t", pg), func(t *testing.T) {
			f := setupAPIKeyTest(t, pg)
			ctx := t.Context()
			id := *f.user.TenantID
			tenant, err := f.store.Tenants().ByID(ctx, id)
			if err != nil {
				t.Fatal(err)
			}
			now := time.Now().Unix()
			user := f.user.ID
			repo := f.store.Notifications()
			if err := repo.Enqueue(ctx, repository.Notification{Key: "in-flight", UserID: &user, Status: "pending", Recipient: "private@example.test"}); err != nil {
				t.Fatal(err)
			}
			n, err := repo.Claim(ctx, now, now+1, "submission-lease")
			if err != nil {
				t.Fatal(err)
			}
			if err := repo.BeginSubmission(ctx, n, now); err != nil {
				t.Fatal(err)
			}
			deletions := f.store.Deletions()
			if _, err := deletions.Begin(ctx, id, f.admin.ID, tenant.ClientName, "keep"); err != nil {
				t.Fatal(err)
			}
			job, err := f.store.Jobs().ClaimTenantDeletion(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if draining, err := deletions.DeleteNotifications(ctx, job, now+1); err != nil || !draining {
				t.Fatalf("cleanup did not wait for the extended submission lease: %v, %v", draining, err)
			}
			if draining, err := deletions.DeleteNotifications(ctx, job, now+30); err != nil || draining {
				t.Fatalf("cleanup did not reclaim an expired submission: %v, %v", draining, err)
			}
			if err := repo.Finish(ctx, n, "pending", "retry", now+30); !errors.Is(err, sql.ErrNoRows) {
				t.Fatalf("expired submission could requeue: %v", err)
			}
			history, err := repo.Recent(ctx)
			if err != nil || len(history) != 1 || history[0].Status != "dead" || history[0].Recipient != "" ||
				history[0].Error != "SMTP delivery outcome unknown" || history[0].Attempts != 1 {
				t.Fatalf("expired submission lost its delivery metadata: %+v, %v", history, err)
			}
		})
	}
}
