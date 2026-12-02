package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/emanuele/hostkit/backend/internal/agentclient"
	"github.com/emanuele/hostkit/backend/internal/agenttest"
	"github.com/emanuele/hostkit/backend/internal/jobs"
	"github.com/emanuele/hostkit/backend/internal/storage/repository"
	"github.com/emanuele/hostkit/backend/internal/storage/sqlite"
)

func TestSiteRuntimeAPI(t *testing.T) {
	db := mustOpenTestDB(t)
	seedAuthFixture(t, db)
	store := sqlite.NewStore(db)
	server := NewServer(store, Config{})
	ctx := context.Background()
	tenantID := int64(1)
	user := repository.User{ID: 2, TenantID: &tenantID, Role: repository.RoleClient}
	request := func(method, route, body string, handler http.HandlerFunc) *httptest.ResponseRecorder {
		out := httptest.NewRecorder()
		r := httptest.NewRequest(method, route, strings.NewReader(body))
		handler(out, r.WithContext(context.WithValue(ctx, principalContextKey{}, Principal{User: user})))
		return out
	}

	for _, body := range []string{
		`{"name":"../outside"}`,
		`{"name":"site","runtime":"php","runtime_version":"latest"}`,
		`{"name":"site","runtime":"node","runtime_version":"22-alpine"}`,
		`{"name":"site","runtime":"static","runtime_version":"1.28"}`,
		`{"name":"site","runtime":"node","start_command":"other"}`,
	} {
		if got := request(http.MethodPost, "/api/me/sites", body, server.handleMeSites); got.Code != http.StatusBadRequest {
			t.Fatalf("create %s: %d %s", body, got.Code, got.Body)
		}
	}
	got := request(http.MethodPost, "/api/me/sites", `{"name":"site","runtime":"php"}`, server.handleMeSites)
	var site repository.Site
	if err := json.Unmarshal(got.Body.Bytes(), &site); err != nil || got.Code != http.StatusCreated || site.Runtime != "php" || site.RuntimeVersion != "8.4" {
		t.Fatalf("create site: %d %s %v", got.Code, got.Body, err)
	}
	foreign, err := store.Sites().Create(ctx, repository.Site{TenantID: 2, Name: "foreign"})
	if err != nil {
		t.Fatal(err)
	}
	for id, want := range map[int64]int{site.ID: http.StatusNoContent, foreign.ID: http.StatusNotFound} {
		got = request(http.MethodPatch, fmt.Sprintf("/api/me/sites/%d", id), `{"runtime":"node","runtime_version":"22"}`, server.handleMeSiteSubpath)
		if got.Code != want {
			t.Fatalf("patch site %d: %d %s", id, got.Code, got.Body)
		}
	}
	saved, err := store.Sites().ByID(ctx, site.ID)
	if err != nil || saved.Runtime != "node" || saved.RuntimeVersion != "22" {
		t.Fatalf("saved site: %+v %v", saved, err)
	}
	saved, err = store.Sites().ByID(ctx, foreign.ID)
	if err != nil || saved.Runtime != "static" {
		t.Fatalf("foreign site: %+v %v", saved, err)
	}

	domain, err := store.Domains().Create(ctx, repository.Domain{SiteID: foreign.ID, Hostname: "foreign.example", Active: true, DNSStatus: "configured"})
	if err != nil || domain.Verified {
		t.Fatalf("domain before approval: %+v %v", domain, err)
	}
	user = repository.User{ID: 1, Role: repository.RoleAdmin}
	for _, verified := range []bool{true, false} {
		got = request(http.MethodPost, "/api/admin/domains/verification",
			fmt.Sprintf(`{"domain_id":%d,"verified":%t}`, domain.ID, verified), server.handleAdminDomainVerification)
		var result struct {
			JobID int64 `json:"job_id"`
		}
		if err := json.Unmarshal(got.Body.Bytes(), &result); err != nil || got.Code != http.StatusAccepted {
			t.Fatalf("set verification: %d %s %v", got.Code, got.Body, err)
		}
		job, err := store.Jobs().ByID(ctx, result.JobID)
		if err != nil || job.TenantID == nil || *job.TenantID != foreign.TenantID {
			t.Fatalf("verification job tenant: %+v %v", job, err)
		}
		savedDomain, err := store.Domains().ByID(ctx, domain.ID)
		if err != nil || !savedDomain.Verified || savedDomain.DNSStatus != "configured" || (!verified && savedDomain.VerificationStatus != "revoking") {
			t.Fatalf("saved verification: %+v %v", savedDomain, err)
		}
	}
}

func TestSiteOperationsConfirmOnlyAfterAgentSuccess(t *testing.T) {
	db := mustOpenTestDB(t)
	db.SetMaxOpenConns(1)
	seedAuthFixture(t, db)
	store := sqlite.NewStore(db)
	ctx := t.Context()
	site, err := store.Sites().Create(ctx, repository.Site{TenantID: 1, Name: "site", Runtime: "node", RuntimeVersion: "22"})
	if err != nil {
		t.Fatal(err)
	}
	domain, err := store.Domains().Create(ctx, repository.Domain{SiteID: site.ID, Hostname: "example.com", Active: true})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Domains().SetVerified(ctx, domain.ID, true); err != nil {
		t.Fatal(err)
	}

	var reject atomic.Bool
	reject.Store(true)
	agent := agenttest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req agentclient.ExecuteRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
			w.WriteHeader(400)
			return
		}
		var input struct {
			User  string `json:"tenant_linux_user"`
			ID    int64  `json:"site_id"`
			Sites []struct {
				Domains []string `json:"domains"`
				Runtime string   `json:"runtime"`
			} `json:"sites"`
		}
		if err := json.Unmarshal(req.Payload, &input); err != nil || req.Tenant != "t0000000000000001" || input.User != req.Tenant || input.ID != site.ID || r.Header.Get("X-Agent-Signature") == "" {
			t.Errorf("unscoped site command: %+v %+v %v", req, input, err)
		}
		res := agentclient.ExecuteResponse{Status: "ok", Output: "confirmed"}
		switch req.Action {
		case "site_deploy", "site_start":
			if len(input.Sites) != 1 || input.Sites[0].Runtime != "node" || len(input.Sites[0].Domains) != 1 || input.Sites[0].Domains[0] != "example.com" {
				t.Errorf("deployment not derived from storage: %+v", input)
			}
			if reject.Load() {
				res.Status = "failed"
			}
		case "site_status":
			res.Output = `[{"Service":"site-1-web","State":"running","Health":"healthy","ExitCode":0}]`
		case "site_stop", "site_delete", "site_restart":
		default:
			t.Errorf("unexpected action %s", req.Action)
		}
		_ = json.NewEncoder(w).Encode(res)
	}))
	defer agent.Close()
	client := agentclient.New(agent.URL, "token")
	server := NewServer(store, Config{AgentClient: client})
	worker := jobs.NewWorker(store, client, slog.Default(), nil)
	base := fmt.Sprintf("/api/me/sites/%d", site.ID)
	request := func(method, path string, tenant int64, want int) *httptest.ResponseRecorder {
		return websiteRequest(t, server.handleMeSiteSubpath, method, path, "", tenant, want)
	}
	status := func(want string) {
		t.Helper()
		saved, err := store.Sites().ByID(ctx, site.ID)
		if err != nil || saved.DeploymentStatus != want {
			t.Fatalf("deployment = %q (%v), want %q", saved.DeploymentStatus, err, want)
		}
	}
	for _, action := range []string{"/deploy", "/start", "/stop", "/restart"} {
		request(http.MethodPost, base+action, 2, http.StatusNotFound)
	}
	request(http.MethodGet, base+"/status", 2, http.StatusNotFound)
	request(http.MethodDelete, base, 2, http.StatusNotFound)
	deployed := request(http.MethodPost, base+"/deploy", 1, http.StatusAccepted)
	var queued struct {
		JobID int64 `json:"job_id"`
	}
	if err := json.Unmarshal(deployed.Body.Bytes(), &queued); err != nil || queued.JobID <= 0 {
		t.Fatalf("queue response: %s", deployed.Body)
	}
	jobURL := fmt.Sprintf("/api/me/jobs/%d", queued.JobID)
	websiteRequest(t, server.handleMeSiteJob, http.MethodGet, jobURL, "", 2, http.StatusNotFound)
	status("draft")
	if err := worker.ProcessOnce(ctx); err != nil {
		t.Fatal(err)
	}
	status("draft")
	reject.Store(false)
	execSQL(t, db, `UPDATE jobs SET next_run_at=CURRENT_TIMESTAMP WHERE id=?`, queued.JobID)
	if err := worker.ProcessOnce(ctx); err != nil {
		t.Fatal(err)
	}
	status("active")
	if result := websiteRequest(t, server.handleMeSiteJob, http.MethodGet, jobURL, "", 1, http.StatusOK); result.Body.String() != "{\"status\":\"succeeded\"}\n" {
		t.Fatalf("job status output: %s", result.Body)
	}
	if result := request(http.MethodGet, base+"/status", 1, http.StatusOK); !strings.Contains(result.Body.String(), `"Health":"healthy"`) {
		t.Fatalf("real container status missing: %s", result.Body)
	}
	request(http.MethodPost, base+"/restart", 1, http.StatusAccepted)
	if err := worker.ProcessOnce(ctx); err != nil {
		t.Fatal(err)
	}
	status("active")
	request(http.MethodPost, base+"/stop", 1, http.StatusAccepted)
	status("active")
	if err := worker.ProcessOnce(ctx); err != nil {
		t.Fatal(err)
	}
	status("stopped")
	request(http.MethodPost, base+"/start", 1, http.StatusAccepted)
	if err := worker.ProcessOnce(ctx); err != nil {
		t.Fatal(err)
	}
	status("active")
	request(http.MethodDelete, base, 1, http.StatusAccepted)
	status("active")
	if err := worker.ProcessOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Sites().ByID(ctx, site.ID); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("site remained after confirmation: %v", err)
	}
	if _, err := store.Domains().ByID(ctx, domain.ID); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("domain remained after confirmation: %v", err)
	}
}

func TestSiteRuntimeBudgetAdmission(t *testing.T) {
	db := mustOpenTestDB(t)
	seedAuthFixture(t, db)
	store := sqlite.NewStore(db)
	s := NewServer(store, Config{})
	ctx := t.Context()
	tenantID := int64(1)
	user := repository.User{ID: 2, TenantID: &tenantID, Role: repository.RoleClient}
	call := func(method, path, body string, handler http.HandlerFunc, want int) *httptest.ResponseRecorder {
		t.Helper()
		w := httptest.NewRecorder()
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		handler(w, req.WithContext(context.WithValue(ctx, principalContextKey{}, Principal{User: user})))
		if w.Code != want {
			t.Fatalf("%s %s: got %d, want %d (%s)", method, path, w.Code, want, w.Body)
		}
		return w
	}
	twoServices := int64(32)
	if err := store.Plans().SetOverrides(ctx, tenantID, repository.LimitOverrides{"total_pids": &twoServices}); err != nil {
		t.Fatal(err)
	}
	// A different tenant's PHP site does not reserve this tenant's capacity.
	if _, err := store.Sites().Create(ctx, repository.Site{TenantID: 2, Name: "foreign", Runtime: "php", RuntimeVersion: "8.4"}); err != nil {
		t.Fatal(err)
	}
	r := call(http.MethodPost, "/api/me/sites", `{"name":"one","runtime":"php"}`, s.handleMeSites, http.StatusCreated)
	var site repository.Site
	if err := json.Unmarshal(r.Body.Bytes(), &site); err != nil {
		t.Fatal(err)
	}
	call(http.MethodPost, "/api/me/sites", `{"name":"two","runtime":"static"}`, s.handleMeSites, http.StatusForbidden)

	oneService := int64(16)
	if err := store.Plans().SetOverrides(ctx, tenantID, repository.LimitOverrides{"total_pids": &oneService}); err != nil {
		t.Fatal(err)
	}
	path := fmt.Sprintf("/api/me/sites/%d", site.ID)
	call(http.MethodPost, path+"/deploy", "", s.handleMeSiteSubpath, http.StatusForbidden)
	call(http.MethodPatch, path, `{"runtime":"static"}`, s.handleMeSiteSubpath, http.StatusNoContent)
	call(http.MethodPost, path+"/deploy", "", s.handleMeSiteSubpath, http.StatusAccepted)
}
