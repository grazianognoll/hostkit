package api

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"testing"

	"github.com/emanuele/hostkit/backend/internal/agentclient"
	"github.com/emanuele/hostkit/backend/internal/agenttest"
	"github.com/emanuele/hostkit/backend/internal/apikeys"
	"github.com/emanuele/hostkit/backend/internal/jobs"
	"github.com/emanuele/hostkit/backend/internal/storage/repository"
)

func TestV1SitePHP(t *testing.T) {
	for _, pg := range []bool{false, true} {
		name := map[bool]string{false: "sqlite", true: "postgres"}[pg]
		t.Run(name, func(t *testing.T) {
			f := setupAPIKeyTest(t, pg)
			ctx := t.Context()
			tenantID := *f.user.TenantID
			tenant, err := f.store.Tenants().ByID(ctx, tenantID)
			tenant = v1TestValue(t, tenant, err)
			site, err := f.store.Sites().Create(ctx, repository.Site{TenantID: tenantID, Name: "php-settings", Runtime: "php", RuntimeVersion: "8.4"})
			site = v1TestValue(t, site, err)
			if err := f.store.Sites().ConfirmDeployment(ctx, tenantID, site.ID, "active"); err != nil {
				t.Fatal(err)
			}
			agent := agenttest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var request agentclient.ExecuteRequest
				var input struct {
					SiteID int64 `json:"site_id"`
					Live   bool  `json:"apply_live"`
					Sites  []struct {
						ID       int64
						Version  string
						Settings map[string]string `json:"php_settings"`
					}
				}
				if json.NewDecoder(r.Body).Decode(&request) != nil || json.Unmarshal(request.Payload, &input) != nil ||
					request.Action != jobs.SiteApplyRuntime || request.Tenant != tenant.SystemID ||
					r.Header.Get("X-Agent-Signature") == "" || input.SiteID != site.ID || !input.Live ||
					len(input.Sites) != 1 || input.Sites[0].ID != site.ID || input.Sites[0].Version != "8.3" ||
					input.Sites[0].Settings["date.timezone"] != "Europe/Rome" || input.Sites[0].Settings["memory_limit"] != "24M" {
					t.Error("PHP job did not load the signed, tenant-scoped settings")
					http.Error(w, "", 400)
					return
				}
				_ = json.NewEncoder(w).Encode(agentclient.ExecuteResponse{Status: "ok"})
			}))
			client := agentclient.New(agent.URL, "token")
			s := NewServer(f.store, Config{APIKeys: f.cfg, AgentClient: client, JobSecrets: jobTestKey(t)})
			f.handler = s.Handler()
			_, key := f.issue(t, f.user, f.session, []string{apikeys.Read, apikeys.SitesWrite}, 100, nil)
			path := fmt.Sprintf("/sites/%d/php", site.ID)
			call := func(method, path, body string, want int) map[string]any {
				t.Helper()
				response := v1TestCall(f, method, path, key, body, "")
				if response.Code != want {
					t.Fatalf("%s %s returned %d: %s", method, path, response.Code, response.Body.String())
				}
				return v1TestEnvelope(t, response)
			}
			initial := call(GET, path, "", 200)["data"].(map[string]any)
			if len(initial["settings"].(map[string]any)) != 0 {
				t.Fatal("new site has overrides")
			}
			for _, body := range []string{
				`{"settings":{"display_errors":"on\nlog_errors=off"}}`,
				`{"settings":{"date.timezone":"UTC; comment"}}`,
				`{"settings":{"memory_limit":"\"32M\""}}`,
				`{"settings":{"extension":null}}`,
				`{"settings":{"extensions":"redis,unknown"}}`,
				`{"settings":{"max_execution_time":"301"}}`,
				`{"settings":{"memory_limit":"65536"}}`,
				`{"settings":{"post_max_size":"1","upload_max_filesize":"2"}}`,
				`{"settings":{"pm.max_children":"64","memory_limit":"128"}}`,
				`{"runtime_version":"8.5"}`,
				`{"runtime_version":"8.3","tenant_id":"1"}`,
			} {
				call(PATCH, path, body, 400)
			}
			foreign := fmt.Sprintf("/sites/%d/php", f.foreignSite)
			call(GET, foreign, "", 404)
			call(PATCH, foreign, `{"runtime_version":"8.3"}`, 404)
			if _, _, err := f.store.Sites().PHPSettings(ctx, *f.other.TenantID, site.ID); err == nil {
				t.Fatal("repository exposed another tenant's PHP settings")
			}
			if err := f.store.Sites().SetPHPSettings(ctx, *f.other.TenantID, site.ID, "{}"); err == nil {
				t.Fatal("repository permitted a cross-tenant settings update")
			}

			reply := call(PATCH, path, `{"runtime_version":"8.3","settings":{"memory_limit":"24M","date.timezone":"Europe/Rome"}}`, 202)
			job := reply["data"].(map[string]any)["job"].(map[string]any)["id"].(string)
			if err := jobs.NewWorker(f.store, client, slog.Default(), jobTestKey(t)).ProcessOnce(ctx); err != nil {
				t.Fatal(err)
			}
			if status := call(GET, "/jobs/"+job, "", 200)["data"].(map[string]any)["status"]; status != "succeeded" {
				t.Fatalf("PHP job status: %v", status)
			}
			read := call(GET, path, "", 200)["data"].(map[string]any)
			if read["runtime_version"] != "8.3" || read["settings"].(map[string]any)["date.timezone"] != "Europe/Rome" {
				t.Fatal("GET lost PHP settings")
			}
			args := fmt.Sprintf(`{"id":"%d","settings":{"memory_limit":null},"wait_seconds":0}`, site.ID)
			result := mcpRequest(f.handler, POST, key, "", mcpCall("set_site_php", args))
			if result.Code != 200 || strings.Contains(result.Body.String(), `"isError":true`) {
				t.Fatalf("PHP reset via MCP failed: %s", result.Body.String())
			}
			read = call(GET, path, "", 200)["data"].(map[string]any)
			if settings := read["settings"].(map[string]any); len(settings) != 1 || settings["date.timezone"] != "Europe/Rome" {
				t.Fatal("reset removed unrelated settings")
			}
		})
	}
}
