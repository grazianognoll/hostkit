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

func TestV1EnvironmentAndLogs(t *testing.T) {
	for _, pg := range []bool{false, true} {
		t.Run(map[bool]string{false: "sqlite", true: "postgres"}[pg], func(t *testing.T) { testV1EnvironmentAndLogs(t, pg) })
	}
}

func testV1EnvironmentAndLogs(t *testing.T, pg bool) {
	f := setupAPIKeyTest(t, pg)
	ctx := t.Context()
	tenantID := *f.user.TenantID
	tenant, err := f.store.Tenants().ByID(ctx, tenantID)
	tenant = v1TestValue(t, tenant, err)
	site, err := f.store.Sites().Create(ctx, repository.Site{TenantID: tenantID, Name: "site-ops", Runtime: "node", RuntimeVersion: "22"})
	site = v1TestValue(t, site, err)
	secrets := jobTestKey(t)
	const secret = "secret-canary=value-with-${literal}"
	agent := agenttest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request agentclient.ExecuteRequest
		var input struct {
			SiteID    int64  `json:"site_id"`
			LinuxUser string `json:"tenant_linux_user"`
			Tail      int    `json:"tail"`
			Stream    string `json:"stream"`
			Since     string `json:"since"`
			Until     string `json:"until"`
			Grep      string `json:"grep"`
			Sites     []struct{ Environment map[string]string }
		}
		if json.NewDecoder(r.Body).Decode(&request) != nil || json.Unmarshal(request.Payload, &input) != nil ||
			request.Tenant != tenant.SystemID || input.LinuxUser != tenant.SystemID || input.SiteID != site.ID || r.Header.Get("X-Agent-Signature") == "" {
			t.Error("invalid agent scope")
			w.WriteHeader(400)
			return
		}
		out := agentclient.ExecuteResponse{Status: "ok"}
		switch request.Action {
		case jobs.SiteApplyRuntime:
			if len(input.Sites) != 1 {
				t.Error("runtime configuration was not site scoped")
			}
		case jobs.SiteApplyEnvironment:
			if len(input.Sites) != 1 || input.Sites[0].Environment["API_TOKEN"] != secret {
				t.Error("worker did not hydrate the saved environment")
			}
			out.Output = secret
		case "site_logs":
			if input.Tail != 75 || input.Stream != "error" || input.Since != "2026-01-01T12:00:00Z" ||
				input.Until != "2026-01-01T13:00:00Z" || input.Grep != "(a+)+$" {
				t.Error("log filters changed")
			}
			out.Output = "application ready"
		default:
			t.Errorf("unexpected action %s", request.Action)
		}
		_ = json.NewEncoder(w).Encode(out)
	}))
	client := agentclient.New(agent.URL, "token")
	server := NewServer(f.store, Config{APIKeys: f.cfg, AgentClient: client, JobSecrets: secrets})
	f.handler = server.Handler()
	_, key := f.issue(t, f.user, f.session, []string{apikeys.Read, apikeys.SitesWrite}, 100, nil)
	base := fmt.Sprintf("/sites/%d", site.ID)
	call := func(method, path, body string, want int) map[string]any {
		t.Helper()
		response := v1TestCall(f, method, path, key, body, "")
		if response.Code != want {
			t.Fatalf("%s %s returned %d: %s", method, path, response.Code, response.Body.String())
		}
		if strings.Contains(response.Body.String(), secret) {
			t.Fatal("response exposed a secret")
		}
		return v1TestEnvelope(t, response)
	}
	for _, name := range []string{"A\nPATH", "a", "LD_PRELOAD", "PATH", "HOSTKIT_TEST", "DOCKER_CONFIG", "PORT", "NODE_ENV"} {
		call(POST, base+"/env", fmt.Sprintf(`{"name":%q,"value":"abc","secret":true}`, name), 400)
	}
	for _, value := range []string{"line\ninjection", "line\rinjection", strings.Repeat("x", 8193)} {
		call(POST, base+"/env", fmt.Sprintf(`{"name":"API_TOKEN","value":%q,"secret":true}`, value), 400)
	}
	created := call(POST, base+"/env", fmt.Sprintf(`{"name":"API_TOKEN","value":%q,"secret":true}`, secret), 202)["data"].(map[string]any)
	jobID := created["job"].(map[string]any)["id"].(string)
	entries, err := f.store.SiteEnvironment().List(ctx, tenantID, site.ID)
	if err != nil || len(entries) != 1 || !strings.HasPrefix(entries[0].Envelope, "enc:v1:") || strings.Contains(entries[0].Envelope, secret) {
		t.Fatal("value was not stored as an envelope")
	}
	foreign, err := f.store.SiteEnvironment().List(ctx, *f.other.TenantID, site.ID)
	if err != nil || len(foreign) != 0 || f.store.SiteEnvironment().Put(ctx, *f.other.TenantID, site.ID, entries[0]) == nil {
		t.Fatal("repository allowed access to a foreign site")
	}
	item := call(GET, base+"/env/API_TOKEN", "", 200)["data"].(map[string]any)
	if item["value"] != nil || item["secret"] != true || len(item["fingerprint"].(string)) != 12 {
		t.Fatal("invalid secret metadata")
	}
	if err := jobs.NewWorker(f.store, client, slog.Default(), secrets).ProcessOnce(ctx); err != nil {
		t.Fatal(err)
	}
	jobView := call(GET, "/jobs/"+jobID, "", 200)["data"].(map[string]any)
	if jobView["status"] != "succeeded" {
		t.Fatalf("apply job status: %v", jobView["status"])
	}

	call(PATCH, base, `{"runtime":"php","runtime_version":"5.6"}`, 400)
	call(PATCH, base, `{"runtime":"php","runtime_version":"8.3"}`, 202)
	if err := jobs.NewWorker(f.store, client, slog.Default(), secrets).ProcessOnce(ctx); err != nil {
		t.Fatal(err)
	}
	saved, err := f.store.Sites().ByID(ctx, site.ID)
	if err != nil || saved.RuntimeVersion != "8.3" || saved.DeploymentStatus != "draft" {
		t.Fatal("runtime apply changed draft site lifecycle")
	}

	call(PATCH, base+"/env/API_TOKEN", `{"value":"public","secret":false}`, 202)
	item = call(GET, base+"/env/API_TOKEN", "", 200)["data"].(map[string]any)
	if item["value"] != "public" {
		t.Fatal("non-secret value missing")
	}
	call(DELETE, base+"/env/API_TOKEN?confirm=true", "", 202)
	call(GET, base+"/env/API_TOKEN", "", 404)
	for i := range 100 {
		name := fmt.Sprintf("VAR_%d", i)
		entry := repository.SiteEnvironment{Name: name, Envelope: "unused", Secret: true, UpdatedAt: 1}
		if err := f.store.SiteEnvironment().Put(ctx, tenantID, site.ID, entry); err != nil {
			t.Fatal(err)
		}
	}
	call(POST, base+"/env", `{"name":"OVER_LIMIT","secret":true,"value":"value"}`, 409)

	for _, args := range []string{"tail=5001", "tail=../5", "stream=../../etc/passwd", "since=../logs", "until=bogus",
		"since=2026-01-01T13:00:00Z&until=2026-01-01T12:00:00Z", "grep=a%0Ab", "grep=" + strings.Repeat("x", 257)} {
		call(GET, base+"/logs?"+args, "", 400)
	}
	for i := 0; i < 4; i++ {
		call(GET, base+"/logs?tail=75&stream=error&since=2026-01-01T12:00:00Z&until=2026-01-01T13:00:00Z&grep=%28a%2B%29%2B%24", "", 200)
	}
	call(GET, base+"/logs?tail=75&stream=error&since=2026-01-01T12:00:00Z&until=2026-01-01T13:00:00Z&grep=%28a%2B%29%2B%24", "", 429)
}

func TestV1ManualDNSAndRestorePreview(t *testing.T) {
	for _, pg := range []bool{false, true} {
		t.Run(map[bool]string{false: "sqlite", true: "postgres"}[pg], func(t *testing.T) { testV1ManualDNSAndRestorePreview(t, pg) })
	}
}

func testV1ManualDNSAndRestorePreview(t *testing.T, pg bool) {
	f := setupAPIKeyTest(t, pg)
	s := NewServer(f.store, Config{APIKeys: f.cfg, BackupsEnabled: true, JobSecrets: jobTestKey(t)})
	f.handler = s.Handler()
	ctx := t.Context()
	tenant := *f.user.TenantID
	site, err := f.store.Sites().Create(ctx, repository.Site{TenantID: tenant, Name: "dns-restore"})
	site = v1TestValue(t, site, err)
	domain, err := f.store.Domains().Create(ctx, repository.Domain{SiteID: site.ID, Hostname: "owned.example.test", Active: true})
	domain = v1TestValue(t, domain, err)
	_, key := f.issue(t, f.user, f.session, []string{apikeys.DNSWrite, apikeys.BackupsWrite, apikeys.Read}, 100, nil)
	path := "/dns/zones/owned.example.test/records"
	call := func(method, path, body string, want int) map[string]any {
		t.Helper()
		w := v1TestCall(f, method, path, key, body, "")
		if w.Code != want {
			t.Fatalf("%s %s: got %d %s", method, path, w.Code, w.Body.String())
		}
		return v1TestEnvelope(t, w)
	}
	call(GET, path, "", 404)
	if err := f.store.Domains().SetVerified(ctx, domain.ID, true); err != nil {
		t.Fatal(err)
	}
	for _, body := range []string{
		`{"type":"NS","name":"@","content":"ns.example.test","ttl":300}`,
		`{"type":"A","name":"evilowned.example.test","content":"192.0.2.1","ttl":300}`,
		`{"type":"A","name":"@","content":"::1","ttl":300}`,
		`{"type":"A","name":"@","content":"192.0.2.1","ttl":2}`,
		`{"type":"TXT","name":"_hostkit-challenge-sub.owned.example.test","content":"value","ttl":300}`,
		`{"type":"TXT","name":"@","content":"v=spf1 -all","ttl":300}`,
		`{"type":"CAA","name":"@","content":"0 issue \"ca.example.test\"\ninjection","ttl":300}`,
	} {
		call(POST, path, body, 400)
	}
	for _, record := range []string{
		`{"type":"A","name":"@","content":"192.0.2.1","ttl":300}`,
		`{"type":"AAAA","name":"@","content":"2001:db8::1","ttl":300}`,
		`{"type":"CNAME","name":"app.owned.example.test","content":"cdn.example.test.","ttl":300}`,
		`{"type":"TXT","name":"app.owned.example.test","content":"test content","ttl":300}`,
		`{"type":"MX","name":"@","content":"mx.example.test","ttl":300,"priority":10}`,
		`{"type":"SRV","name":"_service._tcp.owned.example.test","content":"10 20 443 srv.example.test.","ttl":300}`,
		`{"type":"CAA","name":"@","content":"0 issue \"ca.example.test\"","ttl":300}`,
	} {
		item := call(POST, path, record, 200)["data"].(map[string]any)
		if item["manual"] != true || item["instruction"] != "publish" {
			t.Fatal("manual publish instruction missing")
		}
		recordPath := path + "/" + item["id"].(string)
		view := call(PATCH, recordPath, record, 200)["data"].(map[string]any)
		if view["instruction"] != "replace" || view["previous"] == nil {
			t.Fatal("manual replace instruction missing")
		}
		call(DELETE, recordPath+"?confirm=true", "", 200)
	}
	if data := call(GET, path, "", 200)["data"].(map[string]any); data["manual"] != true || len(data["records"].([]any)) != 0 {
		t.Fatal("unexpected manual state after deletion")
	}
	if err := f.store.Sites().ConfirmDeployment(ctx, tenant, site.ID, "active"); err != nil {
		t.Fatal(err)
	}
	body := fmt.Sprintf(`{"kind":"web","resource_id":"%d","target":"local","snapshot":%q,"mode":"replace"}`, site.ID, strings.Repeat("a", 64))
	preview := call(POST, "/backups/restores?dry_run=true", body, 200)["data"].(map[string]any)
	if preview["job"] != nil || preview["destination_path"] != fmt.Sprintf("sites/%d/public", site.ID) || preview["dry_run"] != true {
		t.Fatal("invalid restore preview")
	}
	runs, err := f.store.Backups().Recent(ctx, tenant, 10)
	if err != nil || len(runs) != 0 {
		t.Fatal("preview queued a backup operation")
	}
	run, err := f.store.Jobs().Create(ctx, repository.Job{Type: repository.BackupRunJob, TenantID: &tenant, ActorID: f.user.ID, Status: repository.JobPending, Payload: `{"opaque":"private"}`})
	run = v1TestValue(t, run, err)
	call(GET, fmt.Sprintf("/backups/%d", run.ID), "", 200)
}

func TestV1ManagedAliasAndMailboxReset(t *testing.T) {
	f := setupAPIKeyTest(t, false)
	ctx := t.Context()
	tenant := *f.user.TenantID
	s := NewServer(f.store, Config{APIKeys: f.cfg, JobSecrets: jobTestKey(t)})
	f.handler = s.Handler()
	v1TestFeatures(t, f, tenant)
	site, err := f.store.Sites().Create(ctx, repository.Site{TenantID: tenant, Name: "mailer"})
	site = v1TestValue(t, site, err)
	const hostname = "mail.example.test"
	domain, err := f.store.Domains().Create(ctx, repository.Domain{SiteID: site.ID, Hostname: hostname, Active: true})
	domain = v1TestValue(t, domain, err)
	if err := f.store.Domains().SetVerified(ctx, domain.ID, true); err != nil {
		t.Fatal(err)
	}
	mail, err := f.store.MailcowDomains().Create(ctx, repository.MailcowDomain{TenantID: tenant, DomainName: hostname, MailcowActive: true, MaxMailboxes: 2, MaxAliases: 1, QuotaMB: 128})
	mail = v1TestValue(t, mail, err)
	box, err := f.store.MailcowMailboxes().Create(ctx, repository.MailcowMailbox{TenantID: tenant, MailcowDomainID: mail.ID, LocalPart: "inbox", Active: true, QuotaMB: 32})
	box = v1TestValue(t, box, err)
	_, key := f.issue(t, f.user, f.session, []string{apikeys.MailWrite, apikeys.Read}, 100, nil)
	call := func(method, path, body, replay string, want int) map[string]any {
		t.Helper()
		w := v1TestCall(f, method, path, key, body, replay)
		if w.Code != want {
			t.Fatalf("%s %s: got %d %s", method, path, w.Code, w.Body.String())
		}
		return v1TestEnvelope(t, w)
	}
	alias := call(POST, "/mail/aliases", `{"source":"alias@mail.example.test","destination":"user@example.test"}`, "", 202)["data"].(map[string]any)
	call(POST, "/mail/aliases", `{"source":"outside@foreign.example.test","destination":"user@example.test"}`, "", 404)
	call(POST, "/mail/aliases", `{"source":"second@mail.example.test","destination":"user@example.test"}`, "", 403)
	path := "/mail/aliases/" + alias["id"].(string)
	call(PATCH, path, `{"destination":"another@example.test"}`, "", 202)
	call(GET, "/mail/aliases", "", "", 200)
	call(DELETE, path+"?confirm=true", "", "", 202)

	path = fmt.Sprintf("/mailboxes/%d/reset-password", box.ID)
	call(POST, path, `{"password":""}`, "", 400)
	result := call(POST, path, `{}`, "mailbox-reset-once", 202)["data"].(map[string]any)
	password, ok := result["password"].(string)
	if !ok || len(password) < 20 {
		t.Fatal("generated password missing")
	}
	jobID := result["job"].(map[string]any)["id"].(string)
	replayed := call(POST, path, `{}`, "mailbox-reset-once", 202)["data"].(map[string]any)
	if replayed["password"] != nil || replayed["secret_redacted"] != true {
		t.Fatal("replay returned password")
	}
	var raw string
	if err := f.db.QueryRowContext(ctx, "SELECT payload FROM jobs WHERE id=$1", jobID).Scan(&raw); err != nil || strings.Contains(raw, password) || !strings.Contains(raw, "enc:v1:") {
		t.Fatal("mailbox password was not encrypted in its job")
	}
}
