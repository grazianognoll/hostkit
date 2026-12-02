package api

import (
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
			if versions["installed_version"] != "7.1.6" || versions["available_version"] != "7.2" ||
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
		})
	}
}
