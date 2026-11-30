package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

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
		if err != nil || savedDomain.Verified != verified || savedDomain.DNSStatus != "configured" {
			t.Fatalf("saved verification: %+v %v", savedDomain, err)
		}
	}
}
