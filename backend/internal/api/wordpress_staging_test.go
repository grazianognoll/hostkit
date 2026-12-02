package api

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/emanuele/hostkit/backend/internal/agentclient"
	"github.com/emanuele/hostkit/backend/internal/agenttest"
	"github.com/emanuele/hostkit/backend/internal/apikeys"
	"github.com/emanuele/hostkit/backend/internal/jobs"
	"github.com/emanuele/hostkit/backend/internal/storage/repository"
)

func TestV1WordPressStagingLifecycle(t *testing.T) {
	for _, pg := range []bool{false, true} {
		t.Run(map[bool]string{false: "sqlite", true: "postgres"}[pg], func(t *testing.T) {
			f := setupAPIKeyTest(t, pg)
			ctx := t.Context()
			tenantID := *f.user.TenantID
			v1TestFeatures(t, f, tenantID)
			tenant, err := f.store.Tenants().ByID(ctx, tenantID)
			tenant = v1TestValue(t, tenant, err)
			site, err := f.store.Sites().Create(ctx, repository.Site{TenantID: tenantID, Name: "live blog", Runtime: "php", RuntimeVersion: "8.4"})
			site = v1TestValue(t, site, err)
			if err := f.store.Sites().ConfirmDeployment(ctx, tenantID, site.ID, "active"); err != nil {
				t.Fatal(err)
			}
			proof, err := f.store.Domains().Create(ctx, repository.Domain{SiteID: site.ID, Active: true, Hostname: "example.test"})
			proof = v1TestValue(t, proof, err)
			if err := f.store.Domains().SetVerified(ctx, proof.ID, true); err != nil {
				t.Fatal(err)
			}

			var mu sync.Mutex
			var calls []string
			failCopy, failHealth, failRestore := 0, false, 0
			var dbPassword string
			agent := agenttest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var req agentclient.ExecuteRequest
				if json.NewDecoder(r.Body).Decode(&req) != nil || req.Tenant != tenant.SystemID || r.Header.Get("X-Agent-Signature") == "" {
					t.Error("agent action is missing signed tenant scope")
					w.WriteHeader(400)
					return
				}
				mu.Lock()
				defer mu.Unlock()
				calls = append(calls, req.Action)
				out := agentclient.ExecuteResponse{Status: "ok"}
				switch req.Action {
				case "wordpress_preflight":
					out.Output = "ready"
				case jobs.WordPressInstallAction:
					out.Output = "installed"
				case "mysql_create_user":
					var payload struct{ Password string }
					_ = json.Unmarshal(req.Payload, &payload)
					dbPassword = payload.Password
				case "wordpress_staging_transfer":
					var fields struct {
						JobID      int64  `json:"job_id"`
						SourceID   int64  `json:"source_site_id"`
						SiteID     int64  `json:"site_id"`
						SourceDB   string `json:"source_db_name"`
						DB         string `json:"db_name"`
						DBPassword string `json:"db_password"`
						Scope      string `json:"scope"`
						Operation  string `json:"operation"`
					}
					if json.Unmarshal(req.Payload, &fields) != nil || fields.JobID != req.JobID || fields.SiteID == fields.SourceID ||
						!strings.HasPrefix(fields.DB, tenant.SystemID+"_") || !strings.HasPrefix(fields.SourceDB, tenant.SystemID+"_") {
						t.Error("staging transfer has incorrect resource scope")
					}
					if fields.Operation == "create" && (fields.SourceID != site.ID || fields.DBPassword == "" || fields.DBPassword != dbPassword || fields.Scope != "both") {
						t.Error("clone transfer did not use the reserved database password")
					}
					if fields.Operation == "push" && (fields.SiteID != site.ID || fields.DBPassword != "" || fields.Scope != "database") {
						t.Error("push transfer did not use the confirmed scope")
					}
					out.Output = "copied"
					if failCopy > 0 {
						failCopy--
						out.Status = "error"
					}
				case "wordpress_snapshot":
					out.Output = "snapshot"
				case "wordpress_staging_health", "wordpress_health":
					out.Output = "7.1.5"
					if failHealth {
						out.Status = "error"
					}
				case "wordpress_restore":
					out.Output = "restored"
					if failRestore > 0 {
						failRestore--
						out.Status = "error"
					}
				}
				_ = json.NewEncoder(w).Encode(out)
			}))
			box := jobTestKey(t)
			client := agentclient.New(agent.URL, "token")
			f.handler = NewServer(f.store, Config{APIKeys: f.cfg, AgentClient: client, JobSecrets: box}).Handler()
			_, key := f.issue(t, f.user, f.session, []string{apikeys.Read, apikeys.SitesWrite}, 100, nil)
			_, foreign := f.issue(t, f.other, f.otherSession, []string{apikeys.Read, apikeys.SitesWrite}, 100, nil)
			path := fmt.Sprintf("/sites/%d/wordpress", site.ID)
			stagePath := path + "/staging"
			call := func(method, path, key, body string, want int) map[string]any {
				t.Helper()
				res := v1TestCall(f, method, path, key, body, "")
				if res.Code != want {
					t.Fatalf("%s %s got %d want %d: %s", method, path, res.Code, want, res.Body.String())
				}
				return v1TestEnvelope(t, res)
			}
			worker := jobs.NewWorker(f.store, client, slog.Default(), box)
			process := func() {
				t.Helper()
				mu.Lock()
				mu.Unlock()
				if err := worker.ProcessOnce(ctx); err != nil {
					t.Fatal(err)
				}
				mu.Lock()
				mu.Unlock()
			}
			retryNow := func(id int64) {
				t.Helper()
				if _, err := f.db.ExecContext(ctx, "UPDATE jobs SET next_run_at=CURRENT_TIMESTAMP,attempts=max_attempts-1 WHERE id=$1", id); err != nil {
					t.Fatal(err)
				}
			}
			call(POST, path, key, `{"title":"Live","admin_user":"admin","admin_email":"owner@example.test"}`, 202)
			process()
			calls = nil
			call(POST, stagePath, key, `{"hostname":"staging.unverified.test","confirm":true}`, 409)
			call(POST, stagePath, key, `{"hostname":"example.test.evil.test","confirm":true}`, 409)
			call(POST, stagePath, key, `{"hostname":"staging.example.test"}`, 400)
			body := `{"hostname":"staging.example.test","confirm":true,"basic_auth":true}`
			call(POST, stagePath, foreign, body, 404)
			for feature, cap := range map[string]int64{"max_sites": 1, "max_domains": 1, "max_databases": 1, "max_database_users": 1} {
				if err := f.store.Plans().SetOverrides(ctx, tenantID, repository.LimitOverrides{feature: &cap}); err != nil {
					t.Fatal(err)
				}
				call(POST, stagePath, key, body, 403)
				if _, err := f.store.WordPress().Staging(ctx, tenantID, site.ID); !errors.Is(err, sql.ErrNoRows) {
					t.Fatalf("%s failed to roll back its reservation: %v", feature, err)
				}
				if err := f.store.Plans().SetOverrides(ctx, tenantID, repository.LimitOverrides{feature: nil}); err != nil {
					t.Fatal(err)
				}
			}

			call(POST, stagePath, key, body, 202)
			link, err := f.store.WordPress().Staging(ctx, tenantID, site.ID)
			link = v1TestValue(t, link, err)
			retryNow(link.JobID)
			failCopy = 1
			process()
			failed, err := f.store.Jobs().ByID(ctx, link.JobID)
			failed = v1TestValue(t, failed, err)
			if failed.Status != repository.JobDead || !strings.Contains(failed.Payload, "enc:v1:") || strings.Contains(failed.Payload, dbPassword) {
				t.Fatalf("job did not retain sealed resume input: %v", failed.Status)
			}
			call(POST, fmt.Sprintf("/sites/%d/wordpress", link.SiteID), key, `{"title":"Replacement","admin_user":"admin","admin_email":"owner@example.test"}`, 409)
			call(POST, stagePath+"/resume", key, `{"confirm":true}`, 202)
			process()
			want := []string{"site_deploy", "mysql_create_database", "mysql_create_user", "mysql_grant", "wordpress_staging_transfer",
				"wordpress_staging_transfer", jobs.SiteApplyRuntime, "wordpress_staging_health", "update_domain_routing"}
			if !slices.Equal(calls, want) {
				t.Fatalf("clone resume confirmed calls: %v", calls)
			}
			state := call(GET, stagePath, key, "", 200)["data"].(map[string]any)
			if state["ready"] != true || state["hostname"] != "staging.example.test" || state["job_status"] != "succeeded" {
				t.Fatalf("unexpected staging state: %v", state)
			}
			secret := call(POST, stagePath+"/password", key, `{"confirm":true}`, 200)["data"].(map[string]any)
			if secret["username"] != "staging" || len(secret["password"].(string)) < 20 {
				t.Fatal("expected generated credentials")
			}
			call(POST, stagePath+"/password", key, `{"confirm":true}`, 404)

			push := `{"confirm":true,"scope":"database","name":"live blog"}`
			call(POST, stagePath+"/push", foreign, push, 404)
			call(POST, stagePath+"/push", key, strings.Replace(push, "live blog", "other", 1), 400)
			call(POST, stagePath+"/push", key, push, 202)
			link, err = f.store.WordPress().Staging(ctx, tenantID, site.ID)
			link = v1TestValue(t, link, err)
			failHealth, failRestore = true, 1
			calls = nil
			retryNow(link.JobID)
			process()
			call(POST, stagePath+"/delete", key, `{"confirm":true}`, 409)
			call(POST, stagePath+"/resume", key, `{"confirm":true}`, 202)
			process()
			if !slices.Equal(calls, []string{"wordpress_snapshot", "wordpress_staging_transfer", "wordpress_health", "wordpress_restore", "wordpress_restore"}) {
				t.Fatalf("rollback resume replayed a push phase: %v", calls)
			}
			state = call(GET, stagePath, key, "", 200)["data"].(map[string]any)
			if state["job_status"] != "failed" || !strings.Contains(state["reason"].(string), "restored") {
				t.Fatalf("rollback outcome missing: %v", state)
			}
			failHealth = false
			calls = nil
			call(POST, stagePath+"/push", key, push, 202)
			process()
			if !slices.Equal(calls, []string{"wordpress_snapshot", "wordpress_staging_transfer", "wordpress_health"}) {
				t.Fatalf("wrong successful push phases: %v", calls)
			}
			call(POST, stagePath+"/delete", key, `{"confirm":true}`, 202)
			calls = nil
			process()
			if !slices.Equal(calls, []string{"wordpress_staging_delete", "mysql_drop_database", "mysql_drop_user"}) {
				t.Fatalf("wrong delete actions: %v", calls)
			}
			state = call(GET, stagePath, key, "", 200)["data"].(map[string]any)
			if state["ready"] != false || state["staging_site_id"] != nil {
				t.Fatalf("staging link remains: %v", state)
			}
		})
	}
}
