package api

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/emanuele/hostkit/backend/internal/apikeys"
	"github.com/emanuele/hostkit/backend/internal/auth"
	"github.com/emanuele/hostkit/backend/internal/storage/repository"
)

func TestCronTenancyAndSurfaces(t *testing.T) {
	for _, engine := range []string{"sqlite", "postgres"} {
		t.Run(engine, func(t *testing.T) {
			testCronTenancyAndSurfaces(t, engine == "postgres")
		})
	}
}

func testCronTenancyAndSurfaces(t *testing.T, pg bool) {
	f := setupAPIKeyTest(t, pg)
	s := NewServer(f.store, Config{APIKeys: f.cfg, JobSecrets: jobTestKey(t), DisableAdminMFA: true})
	s.apiLimiter = auth.NewAPIRateLimiter(500, 5)
	f.handler = s.Handler()
	ctx := t.Context()
	tenant := *f.other.TenantID
	site, err := f.store.Sites().Create(ctx, repository.Site{TenantID: tenant, Name: "cron-runtime", Runtime: "php", RuntimeVersion: "8.4"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.Exec("UPDATE sites SET deployment_status='active' WHERE id=$1", site.ID); err != nil {
		t.Fatal(err)
	}
	_, tenantA := f.issue(t, f.user, f.session, []string{apikeys.Read, apikeys.SitesWrite}, 300, nil)
	_, tenantB := f.issue(t, f.other, f.otherSession, []string{apikeys.Read, apikeys.SitesWrite}, 300, nil)
	_, readOnly := f.issue(t, f.other, f.otherSession, []string{apikeys.Read}, 300, nil)
	body := fmt.Sprintf(`{"site_id":"%d","schedule":"@hourly","command":"echo private-cron-command"}`, site.ID)
	response := v1TestCall(f, POST, "/cron", tenantB, body, "create-cron")
	expectKeyStatus(t, response, 201, "")
	if strings.Contains(response.Body.String(), "private-cron-command") {
		t.Fatal("mutation echoed command")
	}
	id := v1TestEnvelope(t, response)["data"].(map[string]any)["id"].(string)
	expectKeyStatus(t, v1TestCall(f, POST, "/cron", tenantB, body, "create-cron"), 201, "")
	items, err := f.store.Cron().List(ctx, tenant)
	if err != nil || len(items) != 1 {
		t.Fatalf("expected one encrypted job after replay, found %d: %v", len(items), err)
	}
	stored, err := f.store.Cron().Get(ctx, tenant, items[0].ID)
	if err != nil || stored.Command == "" || strings.Contains(stored.Command, "private-cron-command") {
		t.Fatal("command was not stored in an encrypted envelope")
	}
	if _, err := f.store.Cron().Create(ctx, repository.CronJob{TenantID: *f.user.TenantID, SiteID: &site.ID, Timeout: 60}); err == nil {
		t.Fatal("storage accepted a site owned by another tenant")
	}

	path := "/cron/" + id
	expectKeyStatus(t, v1TestCall(f, GET, path, readOnly, "", ""), 403, "scope_forbidden")
	if got := v1TestCall(f, GET, path, tenantB, "", "").Body.String(); !strings.Contains(got, "private-cron-command") {
		t.Fatal("owner could not read their command")
	}
	for _, action := range []struct{ method, suffix, web, versioned string }{
		{GET, "", "", ""}, {PATCH, "", `{"enabled":false}`, `{"enabled":false}`},
		{DELETE, "", "", `{"confirm":true}`}, {POST, "/run", "", ""},
	} {
		expectKeyStatus(t, f.call(action.method, "/api/me"+path+action.suffix, &f.session, "", action.web, ""), 404, "")
		expectKeyStatus(t, v1TestCall(f, action.method, path+action.suffix, tenantA, action.versioned, ""), 404, "not_found")
	}
	expectKeyStatus(t, v1TestCall(f, POST, "/cron", tenantA, body, ""), 404, "not_found")
	list := v1TestEnvelope(t, v1TestCall(f, GET, "/cron", tenantA, "", ""))["data"].([]any)
	if len(list) != 0 || !strings.Contains(f.call(GET, "/api/me/cron", &f.session, "", "", "").Body.String(), `"items":[]`) {
		t.Fatal("foreign job appeared in the tenant list")
	}
	for _, action := range []struct{ name, extra string }{
		{"get_cron_job", ""}, {"update_cron_job", `,"enabled":false`}, {"delete_cron_job", `,"confirm":true`}, {"run_cron_job", `,"confirm":true`},
	} {
		args := fmt.Sprintf(`{"id":%q%s}`, id, action.extra)
		out := mcpRequest(f.handler, POST, tenantA, "", mcpCall(action.name, args))
		if out.Code != 200 || !strings.Contains(out.Body.String(), "not_found") {
			t.Errorf("%s did not return not_found: %s", action.name, out.Body.String())
		}
	}
	out := mcpRequest(f.handler, POST, tenantA, "", mcpCall("list_cron_jobs", "{}"))
	if !strings.Contains(out.Body.String(), `\"data\":[]`) || strings.Contains(out.Body.String(), "private-cron-command") {
		t.Fatalf("MCP list did not isolate tenant: %s", out.Body.String())
	}
	expectKeyStatus(t, v1TestCall(f, PATCH, path, tenantB, `{"timezone":"Asia/Bangkok"}`, ""), 200, "")
	expectKeyStatus(t, v1TestCall(f, POST, path+"/run", tenantB, "", "run-cron"), 202, "")
	expectKeyStatus(t, v1TestCall(f, POST, path+"/run", tenantB, "", "run-cron"), 202, "")
	expectKeyStatus(t, v1TestCall(f, POST, path+"/run", tenantB, "", ""), 409, "conflict")
	now := time.Now().Unix()
	repo := f.store.Cron()
	due, err := repo.Due(ctx, stored.NextAt)
	if err != nil || len(due) != 1 {
		t.Fatalf("could not read due jobs: %v", err)
	}
	if err := repo.Advance(ctx, due[0], due[0].NextAt+3600, now, now); err != nil {
		t.Fatal(err)
	}
	pending, err := repo.Pending(ctx, now)
	if err != nil || len(pending) != 1 {
		t.Fatalf("could not read queued jobs: %v", err)
	}
	claimed, err := repo.Claim(ctx, tenant, stored.ID, now)
	if err != nil || claimed.LastStatus != "running" || claimed.LeaseUntil <= now {
		t.Fatalf("could not claim a scoped run: %v", err)
	}
	claimed.LastStatus = "succeeded"
	if err := repo.Finish(ctx, claimed); err != nil {
		t.Fatal(err)
	}

	adminPath := fmt.Sprintf("/api/admin/tenants/%d/cron", tenant)
	admin := f.call(GET, adminPath, &f.adminSession, "", "", "")
	if admin.Code != 200 || !strings.Contains(admin.Body.String(), `"schedule":"@hourly"`) || strings.Contains(admin.Body.String(), "private-cron-command") {
		t.Fatalf("invalid admin view: %d %s", admin.Code, admin.Body.String())
	}
	expectKeyStatus(t, f.call(DELETE, "/api/me"+path, &f.otherSession, "", "", ""), 204, "")
	entries, err := f.store.AuditLogs().List(ctx, repository.AuditFilter{TenantID: &tenant, Limit: 100})
	if err != nil {
		t.Fatal(err)
	}
	audited := map[string]bool{}
	for _, entry := range entries {
		audited[entry.Action] = true
	}
	for _, action := range []string{"cron.create", "cron.update", "cron.delete", "cron.request_run"} {
		if !audited[action] {
			t.Errorf("missing %s audit entry", action)
		}
	}
	if err := f.store.Plans().SetOverrides(ctx, tenant, repository.LimitOverrides{"max_cron_jobs": ptr(int64(0))}); err != nil {
		t.Fatal(err)
	}
	expectKeyStatus(t, v1TestCall(f, POST, "/cron", tenantB, body, ""), 409, "quota_exceeded")
}

func TestCronRejectsInvalidSettings(t *testing.T) {
	f := setupAPIKeyTest(t, false)
	s := NewServer(f.store, Config{APIKeys: f.cfg, JobSecrets: jobTestKey(t)})
	s.apiLimiter = auth.NewAPIRateLimiter(500, 5)
	f.handler = s.Handler()
	for _, field := range []map[string]any{
		{"schedule": "@daily\n"}, {"schedule": "@reboot"}, {"schedule": "@every 20s"}, {"schedule": "* * * * * *"}, {"schedule": "* * * * *; id"},
		{"command": strings.Repeat("x", 8193)}, {"command": "a\x00b"}, {"command": "a\nb"},
		{"timezone": "Not/AZone"}, {"timeout_seconds": 3601}, {"tenant_id": 999},
	} {
		base := map[string]any{"schedule": "@daily", "command": "echo ok"}
		for key, value := range field {
			base[key] = value
		}
		body, _ := json.Marshal(base)
		expectKeyStatus(t, f.call(POST, "/api/me/cron", &f.session, "", string(body), ""), 400, "")
	}
}
