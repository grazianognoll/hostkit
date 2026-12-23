package api

import (
	"context"
	"encoding/json"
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

func TestV1WordPressInstallResumesAndDeliversPasswordOnce(t *testing.T) {
	for _, pg := range []bool{false, true} {
		t.Run(map[bool]string{false: "sqlite", true: "postgres"}[pg], func(t *testing.T) {
			f := setupAPIKeyTest(t, pg)
			ctx := t.Context()
			tenantID := *f.user.TenantID
			v1TestFeatures(t, f, tenantID)
			tenant, err := f.store.Tenants().ByID(ctx, tenantID)
			tenant = v1TestValue(t, tenant, err)
			site, err := f.store.Sites().Create(ctx, repository.Site{TenantID: tenantID, Name: "blog", Runtime: "php", RuntimeVersion: "8.4"})
			site = v1TestValue(t, site, err)
			if err := f.store.Sites().ConfirmDeployment(ctx, tenantID, site.ID, "active"); err != nil {
				t.Fatal(err)
			}
			domain, err := f.store.Domains().Create(ctx, repository.Domain{SiteID: site.ID, Active: true, Hostname: "blog.example.test"})
			domain = v1TestValue(t, domain, err)
			if _, err := f.db.ExecContext(ctx, "UPDATE domains SET verified=TRUE, verification_status='verified' WHERE id=$1", domain.ID); err != nil {
				t.Fatal(err)
			}

			var mu sync.Mutex
			var requests []string
			failUpdate, failHealth, failRestores := true, false, 0

			var adminPassword, dbPassword string
			failInstalls, refuseWebroot := 3, true
			agent := agenttest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var req agentclient.ExecuteRequest
				if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Tenant != tenant.SystemID || r.Header.Get("X-Agent-Signature") == "" {
					t.Error("WordPress phase lacks signed tenant scope")
					w.WriteHeader(400)
					return
				}
				mu.Lock()
				defer mu.Unlock()
				requests = append(requests, req.Action)
				out := agentclient.ExecuteResponse{Status: "ok"}
				switch req.Action {
				case "wordpress_snapshot", jobs.WordPressUpdateAction, "wordpress_health", "wordpress_restore":
					var fields struct {
						jobs.WordPressUpdateInput
						JobID  int64  `json:"job_id"`
						DBName string `json:"db_name"`
					}
					if json.Unmarshal(req.Payload, &fields) != nil || fields.JobID != req.JobID || req.JobID <= 0 ||
						fields.SiteID != site.ID || fields.Core != "minor" || !fields.Plugins ||
						!strings.HasPrefix(fields.DBName, tenant.SystemID+"_") || strings.Contains(string(req.Payload), "password") {
						t.Error("WordPress update carried unexpected scope or credentials")
					}
					switch req.Action {
					case "wordpress_snapshot":
						out.Output = "snapshot"
					case jobs.WordPressUpdateAction:
						out.Output = "updated"
						if failUpdate {
							out.Status = "error"
							failUpdate = false
						}
					case "wordpress_health":
						out.Output = "7.1.6"
						if failHealth {
							out.Status = "error"
						}
					case "wordpress_restore":
						out.Output = "restored"
						if failRestores > 0 {
							failRestores--
							out.Status = "error"
						}
					}

				case "wordpress_core_version":
					var fields struct {
						SiteID   int64  `json:"site_id"`
						Hostname string `json:"hostname"`
						Tenant   string `json:"tenant_linux_user"`
					}
					if json.Unmarshal(req.Payload, &fields) != nil || fields.SiteID != site.ID ||
						fields.Hostname != domain.Hostname || fields.Tenant != tenant.SystemID {
						t.Error("WordPress version check did not use stored scope")
					}
					out.Output = `{"installed_version":"7.1.6","available_version":"7.2","plugin_updates":2,"theme_updates":0}`
				case "wordpress_preflight":
					out.Output = "ready"
					if refuseWebroot {
						out.Output = "not_empty"
						refuseWebroot = false
					}
				case "mysql_create_user":
					var fields struct{ Password string }
					_ = json.Unmarshal(req.Payload, &fields)
					dbPassword = fields.Password
				case jobs.WordPressInstallAction:
					out.Output = "installed"
					var fields struct {
						jobs.WordPressJobInput
						Hostname string `json:"hostname"`
						DBName   string `json:"db_name"`
					}
					if json.Unmarshal(req.Payload, &fields) != nil || fields.SiteID != site.ID || fields.Hostname != domain.Hostname ||
						!strings.HasPrefix(fields.DBName, tenant.SystemID+"_") || dbPassword == "" || fields.DBPassword != dbPassword {
						t.Error("WordPress execution did not use reserved tenant resources")
					}
					if adminPassword != "" && fields.AdminPassword != adminPassword {
						t.Error("retry changed administrator password")
					}
					adminPassword = fields.AdminPassword
					if failInstalls > 0 {
						failInstalls--
						out.Status = "error"
					}
				case jobs.SiteApplyRuntime:
					var fields struct {
						Sites []struct {
							WordPress bool              `json:"wordpress"`
							Settings  map[string]string `json:"php_settings"`
						} `json:"sites"`
					}
					if json.Unmarshal(req.Payload, &fields) != nil || len(fields.Sites) != 1 {
						t.Error("runtime apply did not carry scoped site configuration")
						break
					}
					for _, ext := range jobs.WordPressExtensions {
						if !slices.Contains(strings.Split(fields.Sites[0].Settings["extensions"], ","), ext) {
							t.Errorf("missing PHP extension %s", ext)
						}
					}
					if fields.Sites[0].WordPress != (adminPassword != "") {
						t.Error("uploads enabled before publishing or missing after activation")
					}
				}
				_ = json.NewEncoder(w).Encode(out)
			}))
			client := agentclient.New(agent.URL, "token")
			box := jobTestKey(t)
			f.handler = NewServer(f.store, Config{APIKeys: f.cfg, AgentClient: client, JobSecrets: box}).Handler()
			_, key := f.issue(t, f.user, f.session, []string{apikeys.Read, apikeys.SitesWrite}, 100, nil)
			_, foreignKey := f.issue(t, f.other, f.otherSession, []string{apikeys.Read, apikeys.SitesWrite}, 100, nil)
			path := fmt.Sprintf("/sites/%d/wordpress", site.ID)
			body := `{"title":"Summer's \"blog\" $$","admin_user":"site-admin","admin_email":"owner+blog@example.com","locale":"fr_FR"}`
			call := func(method, path, key, body, idem string, want int) map[string]any {
				t.Helper()
				response := v1TestCall(f, method, path, key, body, idem)
				if response.Code != want {
					t.Fatalf("%s %s returned %d, want %d: %s", method, path, response.Code, want, response.Body.String())
				}
				return v1TestEnvelope(t, response)
			}
			call(GET, path, foreignKey, "", "", 404)
			call(GET, path+"-versions", foreignKey, "", "", 404)
			call(GET, path+"-versions", key, "", "", 409)
			call(POST, path, foreignKey, body, "", 404)
			call(POST, path, key, strings.Replace(body, "site-admin", "--evil", 1), "", 400)
			call(GET, path, key, "", "", 200)
			call(POST, path, key, body, "", 202)
			worker := jobs.NewWorker(f.store, client, slog.Default(), box)
			if err := worker.ProcessOnce(ctx); err != nil {
				t.Fatal(err)
			}
			mu.Lock()
			preflightCalls := slices.Clone(requests)
			mu.Unlock()
			if !slices.Equal(preflightCalls, []string{"wordpress_preflight"}) {
				t.Fatalf("non-empty webroot reached provisioning: %v", preflightCalls)
			}
			body = strings.Replace(body, `"locale":`, `"confirm_overwrite":true,"locale":`, 1)
			call(POST, path, key, body, "", 202)
			call(POST, path, key, body, "", 409)
			if err := worker.ProcessOnce(ctx); err != nil {
				t.Fatal(err)
			}
			item, err := f.store.WordPress().BySite(ctx, tenantID, site.ID)
			item = v1TestValue(t, item, err)
			if item.Phase != 5 || item.Status != "installing" {
				t.Fatalf("wrong checkpoint after install failed: %+v", item)
			}
			for range 2 {
				if _, err := f.db.ExecContext(ctx, "UPDATE jobs SET next_run_at=CURRENT_TIMESTAMP WHERE id=$1", item.JobID); err != nil {
					t.Fatal(err)
				}
				if err := worker.ProcessOnce(ctx); err != nil {
					t.Fatal(err)
				}
			}
			failed := call(GET, path, key, "", "", 200)["data"].(map[string]any)
			if failed["status"] != "failed" || failed["job_status"] != "dead" {
				t.Fatalf("expected exhausted automatic retries: %v", failed)
			}
			call(POST, path+"-resume", foreignKey, "{}", "", 404)
			call(POST, path+"-resume", key, "{}", "", 202)
			if err := worker.ProcessOnce(ctx); err != nil {
				t.Fatal(err)
			}
			want := []string{"wordpress_preflight", "wordpress_preflight", "mysql_create_database", "mysql_create_user", "mysql_grant",
				jobs.SiteApplyRuntime, jobs.WordPressInstallAction, jobs.WordPressInstallAction,
				jobs.WordPressInstallAction, jobs.WordPressInstallAction, jobs.SiteApplyRuntime}
			mu.Lock()
			got := slices.Clone(requests)
			savedAdminPassword, savedDBPassword := adminPassword, dbPassword
			mu.Unlock()
			if !slices.Equal(got, want) {
				t.Fatalf("resume replayed confirmed phases: %v", got)
			}
			status := call(GET, path, key, "", "", 200)["data"].(map[string]any)
			if status["status"] != "installed" || status["job_status"] != "succeeded" || status["job_id"] != fmt.Sprint(item.JobID) {
				t.Fatalf("unexpected WordPress status: %v", status)
			}
			versions := call(GET, path+"-versions", key, "", "", 200)["data"].(map[string]any)
			if versions["installed_version"] != "7.1.6" || versions["available_version"] != "7.2" || versions["latest_version"] != "7.2" ||
				versions["plugin_updates"] != float64(2) || versions["theme_updates"] != float64(0) {
				t.Fatalf("unexpected live WordPress versions: %v", versions)
			}
			if savedAdminPassword == "" {
				t.Fatal("missing administrator password")
			}
			var ciphertext string
			if err := f.db.QueryRowContext(ctx, "SELECT encrypted_result FROM wordpress_installs WHERE site_id=$1", site.ID).Scan(&ciphertext); err != nil ||
				!strings.HasPrefix(ciphertext, "enc:v1:") || strings.Contains(ciphertext, savedAdminPassword) {
				t.Fatal("administrator password was not encrypted")
			}
			call(POST, path+"-password", foreignKey, "{}", "", 404)
			call(POST, path+"-password", key, "{}", "no-replay", 400)
			if call(POST, path+"-password", key, "{}", "", 200)["data"].(map[string]any)["password"] != savedAdminPassword {
				t.Fatal("password claim did not return the password sent to the installer")
			}
			call(POST, path+"-password", key, "{}", "", 404)
			job, err := f.store.Jobs().ByID(ctx, item.JobID)
			job = v1TestValue(t, job, err)
			if strings.Contains(job.Payload, savedAdminPassword) || strings.Contains(job.Payload, savedDBPassword) || strings.Contains(job.Payload, "enc:v1:") {
				t.Fatal("terminal job retained credentials")
			}
			update := path + "/update"
			options := `{"core":"minor","plugins":true,"confirm":true}`
			call(POST, update, foreignKey, options, "", 404)
			for _, invalid := range []string{
				`{"core":"minor"}`, `{"core":"major","confirm":false}`,
				`{"core":"none","confirm":true}`, `{"core":"--force","confirm":true}`,
				`{"core":"major","confirm":true,"site_id":2}`, `{"core":"minor","confirm":"true"}`,
			} {
				call(POST, update, key, invalid, "", 400)
			}

			for _, tc := range []struct {
				name    string
				phase   int
				status  string
				actions []string
			}{
				{"update failure", 0, "rolled_back", []string{"wordpress_snapshot", "wordpress_update", "wordpress_restore"}},
				{"resume after snapshot", 1, "succeeded", []string{"wordpress_update", "wordpress_health"}},
				{"resume after update", 2, "succeeded", []string{"wordpress_health"}},
				{"resume during rollback", 3, "rolled_back", []string{"wordpress_restore"}},
			} {
				t.Run(tc.name, func(t *testing.T) {
					call(POST, update, key, options, "", 202)
					call(POST, update, key, options, "", 409)
					if tc.phase > 0 {
						claimed, err := f.store.Jobs().ClaimNextPending(ctx)
						claimed = v1TestValue(t, claimed, err)
						saved, err := f.store.WordPress().BySite(ctx, tenantID, site.ID)
						saved = v1TestValue(t, saved, err)
						reason := ""
						if tc.phase == 3 {
							reason = "WordPress health check failed after the update"
						}
						err = f.store.WithDatabaseTransaction(repository.WithJobOwner(ctx, claimed), tenantID, func(ctx context.Context) error {
							return f.store.WordPress().CheckpointUpdate(ctx, saved, tc.phase, "running", reason, "")
						})
						if err != nil {
							t.Fatal(err)
						}
						if _, err := f.db.ExecContext(ctx, "UPDATE jobs SET lease_until=NULL WHERE id=$1", claimed.ID); err != nil {
							t.Fatal(err)
						}
					}
					mu.Lock()
					requests = nil
					mu.Unlock()
					if err := worker.ProcessOnce(ctx); err != nil {
						t.Fatal(err)
					}
					mu.Lock()
					actual := slices.Clone(requests)
					mu.Unlock()
					if !slices.Equal(actual, tc.actions) {
						t.Fatalf("executed %v, want %v", actual, tc.actions)
					}
					got := call(GET, path, key, "", "", 200)["data"].(map[string]any)
					if got["update_status"] != tc.status || got["status"] != "installed" || got["update_phase"] != float64(4) {
						t.Fatalf("unexpected update status: %v", got)
					}
					if tc.status == "rolled_back" && got["update_reason"] == nil || tc.status == "succeeded" && got["version"] != "7.1.6" {
						t.Fatalf("unexpected update outcome: %v", got)
					}
				})
			}

			mu.Lock()
			failHealth, failRestores = true, 3
			requests = nil
			mu.Unlock()
			call(POST, update, key, options, "", 202)
			for range 3 {
				if err := worker.ProcessOnce(ctx); err != nil {
					t.Fatal(err)
				}
				install, err := f.store.WordPress().BySite(ctx, tenantID, site.ID)
				install = v1TestValue(t, install, err)
				if _, err := f.db.ExecContext(ctx, "UPDATE jobs SET next_run_at=CURRENT_TIMESTAMP WHERE id=$1", *install.UpdateJobID); err != nil {
					t.Fatal(err)
				}
			}
			last := call(GET, path, key, "", "", 200)["data"].(map[string]any)
			if last["update_status"] != "rollback_failed" {
				t.Fatalf("expected failed rollback, got %v", last)
			}
			call(POST, update, key, options, "", 409)
			call(POST, path+"-resume", foreignKey, "{}", "", 404)
			call(POST, path+"-resume", key, "{}", "", 202)
			if err := worker.ProcessOnce(ctx); err != nil {
				t.Fatal(err)
			}
			mu.Lock()
			got = slices.Clone(requests)
			mu.Unlock()
			want = []string{"wordpress_snapshot", "wordpress_update", "wordpress_health", "wordpress_restore", "wordpress_restore", "wordpress_restore", "wordpress_restore"}
			if !slices.Equal(got, want) {
				t.Fatalf("rollback retry replayed another phase: %v", got)
			}
			last = call(GET, path, key, "", "", 200)["data"].(map[string]any)
			if last["update_status"] != "rolled_back" || last["update_reason"] != "WordPress health check failed after the update" {
				t.Fatalf("retry did not complete rollback: %v", last)
			}

		})
	}
}
