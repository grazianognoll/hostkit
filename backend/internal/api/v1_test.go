package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/emanuele/hostkit/backend/internal/apikeys"
	"github.com/emanuele/hostkit/backend/internal/auth"
	"github.com/emanuele/hostkit/backend/internal/storage/repository"
)

func v1TestCall(f keyFixture, method, path, key, body, idempotency string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, v1Base+path, strings.NewReader(body))
	if key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	if idempotency != "" {
		req.Header.Set("Idempotency-Key", idempotency)
	}
	req.Header.Set("X-Request-ID", "test-request_1")
	out := httptest.NewRecorder()
	f.handler.ServeHTTP(out, req)
	return out
}

func v1TestEnvelope(t *testing.T, w *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var body map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatalf("invalid envelope %d: %s", w.Code, w.Body.String())
	}
	if id := w.Header().Get("X-Request-ID"); id == "" || body["request_id"] != id {
		t.Fatalf("request ID mismatch: %q in %s", id, w.Body.String())
	}
	for _, h := range []string{"X-RateLimit-Limit", "X-RateLimit-Remaining", "X-RateLimit-Reset"} {
		if _, err := strconv.ParseInt(w.Header().Get(h), 10, 64); err != nil {
			t.Errorf("invalid %s", h)
		}
	}
	return body
}

func v1TestValue[T any](t *testing.T, value T, err error) T {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
	return value
}

func v1TestFeatures(t *testing.T, f keyFixture, tenant int64) {
	t.Helper()
	for _, feature := range []string{"mysql", "mailcow"} {
		_, err := f.store.FeatureToggles().Upsert(t.Context(), repository.FeatureToggle{TenantID: tenant, FeatureName: feature, Enabled: true})
		if err != nil {
			t.Fatal(err)
		}
	}
}

func TestV1RouteScopeAndTenantMatrix(t *testing.T) {
	f := setupAPIKeyTest(t, false)
	s := NewServer(f.store, Config{APIKeys: f.cfg, BackupsEnabled: true, JobSecrets: jobTestKey(t)})
	s.apiLimiter = auth.NewAPIRateLimiter(500, 5)
	f.handler = s.Handler()
	ctx := t.Context()
	tenant, foreignTenant := *f.user.TenantID, *f.other.TenantID
	v1TestFeatures(t, f, tenant)
	allowed := map[string]string{}
	missing := map[string]string{}
	scopes := []string{apikeys.Read, apikeys.SitesWrite, apikeys.Deploy, apikeys.DatabasesWrite, apikeys.MailWrite, apikeys.DNSWrite, apikeys.BackupsWrite, apikeys.BillingRead, apikeys.NotificationsWrite}
	for _, scope := range scopes {
		_, allowed[scope] = f.issue(t, f.user, f.session, []string{scope}, 300, nil)
		unrelated := apikeys.Read
		if scope == apikeys.Read {
			unrelated = apikeys.Deploy
		}
		_, missing[scope] = f.issue(t, f.user, f.session, []string{unrelated}, 300, nil)
	}
	_, expired := f.issue(t, f.user, f.session, scopes, 300, ptr(time.Now().Add(-time.Minute)))
	revokedKey, revoked := f.issue(t, f.user, f.session, scopes, 300, nil)
	_, err := f.store.APIKeys().Revoke(ctx, keyOwner(f.user), revokedKey.ID, f.user.ID)
	if err != nil {
		t.Fatal(err)
	}

	domain, err := f.store.Domains().Create(ctx, repository.Domain{SiteID: f.foreignSite, Hostname: "foreign.example.test", Active: true})
	domain = v1TestValue(t, domain, err)
	if err := f.store.Domains().SetVerified(ctx, domain.ID, true); err != nil {
		t.Fatal(err)
	}
	db, err := f.store.ManagedDatabases().Create(ctx, repository.ManagedDatabase{TenantID: foreignTenant, Engine: "postgres", DBName: "foreign_db", Status: "active", SizeLimitMB: 32})
	db = v1TestValue(t, db, err)
	dbUser, err := f.store.ManagedDatabaseUsers().Create(ctx, repository.ManagedDatabaseUser{TenantID: foreignTenant, Engine: "postgres", Username: "foreign_user", Status: "active"})
	dbUser = v1TestValue(t, dbUser, err)
	grant, err := f.store.ManagedDatabaseGrants().Create(ctx, repository.ManagedDatabaseGrant{DatabaseID: db.ID, UserID: dbUser.ID, Privilege: "SELECT", Status: "active"})
	grant = v1TestValue(t, grant, err)
	mailDomain, err := f.store.MailcowDomains().Create(ctx, repository.MailcowDomain{TenantID: foreignTenant, DomainName: "foreign.example.test", MailcowActive: true})
	mailDomain = v1TestValue(t, mailDomain, err)
	box, err := f.store.MailcowMailboxes().Create(ctx, repository.MailcowMailbox{TenantID: foreignTenant, MailcowDomainID: mailDomain.ID, LocalPart: "foreign"})
	box = v1TestValue(t, box, err)
	rule, err := f.store.EmailForwardRules().Create(ctx, repository.EmailForwardRule{TenantID: foreignTenant, Source: "test@foreign.example.test", Destination: "dest@example.test"})
	rule = v1TestValue(t, rule, err)
	job, err := f.store.Jobs().Create(ctx, repository.Job{TenantID: &foreignTenant, ActorID: f.other.ID, Type: repository.BackupRunJob, Status: repository.JobPending, Payload: "canary_job_payload"})
	job = v1TestValue(t, job, err)
	owned, err := f.store.Sites().Create(ctx, repository.Site{TenantID: tenant, Name: "owned", Runtime: "static"})
	owned = v1TestValue(t, owned, err)

	foreignIDs := map[string]int64{
		"sites": f.foreignSite, "domains": domain.ID, "databases": db.ID, "database-users": dbUser.ID, "database-grants": grant.ID,
		"mail-domains": mailDomain.ID, "mailboxes": box.ID, "forwarding-rules": rule.ID, "mail": rule.ID, "jobs": job.ID, "backups": job.ID,
	}
	pathFor := func(route v1Route, other bool) string {
		path := strings.TrimSuffix(route.path, "{$}")
		id, site := int64(99999), int64(99998)
		if other {
			collection := strings.Split(path, "/")[1]
			id, site = foreignIDs[collection], f.foreignSite
			if strings.HasSuffix(path, "/domains/{id}") {
				id = domain.ID
				site = owned.ID
			}
		}
		zone := "missing.example.test"
		if other {
			zone = "foreign.example.test"
		}
		path = strings.NewReplacer("{id}", strconv.FormatInt(id, 10), "{site}", strconv.FormatInt(site, 10), "{dep}", strconv.FormatInt(job.ID, 10), "{name}", "APP_ENV", "{domain}", zone, "{record}", strings.Repeat("a", 32)).Replace(path)
		if route.path == "/backups/snapshots" {
			path += "?target=local"
		}
		if route.destructive {
			path += "?confirm=true"
		}
		return path
	}
	bodies := map[string]string{
		"POST /sites/{id}/wordpress/staging":        `{"hostname":"stage.example.test","confirm":true}`,
		"POST /sites/{id}/wordpress/staging/push":   `{"scope":"both","name":"owned","confirm":true}`,
		"POST /sites/{id}/wordpress/staging/delete": `{"confirm":true}`,
		"POST /sites/{id}/wordpress/staging/resume": `{"confirm":true}`,
		"POST " + wordpressStagingPasswordPath:      `{"confirm":true}`,

		"POST /sites/{id}/wordpress/update": `{"core":"minor","confirm":true}`,
		"POST /sites/{id}/wordpress":        `{"title":"Example site","admin_user":"operator","admin_email":"operator@example.com"}`,

		"POST " + siteFilesPath:                      `{"operation":"list","path":"."}`,
		"PATCH /notifications/preferences":           `{"quota":false}`,
		"POST /sites/{id}/deployments":               `{"source":{"type":"git","url":"https://git.example.com/team/repo","ref":"main"}}`,
		"PUT /sites/{id}/deploy-credential":          `{"kind":"ssh","url":"git@git.example.com:team/repo"}`,
		"PUT /sites/{id}/deploy-webhook":             `{"provider":"github","url":"https://git.example.com/team/repo","branch":"main"}`,
		"PUT /sites/{id}/deployment-settings":        `{"retain_releases":5}`,
		"POST /sites/{id}/env":                       `{"name":"APP_ENV","value":"test","secret":false}`,
		"PATCH /sites/{id}/env/{name}":               `{"value":"test","secret":false}`,
		"POST /dns/zones/{domain}/records":           `{"type":"A","name":"@","content":"192.0.2.1","ttl":300}`,
		"PATCH /dns/zones/{domain}/records/{record}": `{"type":"A","name":"@","content":"192.0.2.1","ttl":300}`,
		"POST /mail/aliases":                         `{"source":"test@matrix.example.test","destination":"end@example.test"}`,
		"POST /sites":                                `{"name":"matrix","runtime":"static"}`,
		"POST /sites/{site}/domains":                 `{"hostname":"matrix.example.test"}`,
		"PATCH /sites/{id}":                          `{"runtime":"static"}`,
		"POST /databases":                            `{"name":"matrix","engine":"postgres"}`,
		"POST /database-users":                       `{"name":"matrix","engine":"postgres","password":"example-password"}`,
		"PUT /database-users/{id}/remote-access":     `{"remote_cidrs":[]}`,
		"POST /database-grants":                      `{"database_id":"99999","user_id":"99998"}`,
		"POST /databases/{id}/cleanup-operations":    `{"operation":"drop","schema":"public","table":"item"}`,
		"POST /mail-domains":                         `{"domain_name":"matrix.example.test"}`,
		"POST /mailboxes":                            `{"mailcow_domain_id":"99999","local_part":"test","password":"example-password"}`,
		"POST /forwarding-rules":                     `{"source":"test@matrix.example.test","destination":"end@example.test"}`,
		"POST /backups/restores":                     fmt.Sprintf(`{"kind":"postgres","resource_id":"99999","target":"s3","snapshot":%q,"mode":"export"}`, strings.Repeat("a", 64)),
	}
	for _, route := range s.v1Routes() {
		if route.object == "tenant_deletion" {
			continue
		} // Covered by the administrator credential matrix.
		name := route.method + " " + route.path
		// Administrator billing routes use separately issued administrator keys.
		if strings.HasPrefix(route.scope, "admin:") || strings.HasPrefix(route.scope, "reseller:") {
			continue
		}

		t.Run(name, func(t *testing.T) {
			path := pathFor(route, false)
			for _, tc := range []struct {
				name, key, code string
				status          int
			}{
				{"no key", "", "unauthenticated", 401},
				{"wrong scope", missing[route.scope], "scope_forbidden", 403},
				{"expired", expired, "key_expired", 401},
				{"revoked", revoked, "key_revoked", 401},
			} {
				if route.scope == keyIdentityScope && tc.name == "wrong scope" {
					continue
				}
				t.Run(tc.name, func(t *testing.T) {
					w := v1TestCall(f, route.method, path, tc.key, bodies[name], "")
					expectKeyStatus(t, w, tc.status, tc.code)
					env := v1TestEnvelope(t, w)
					if tc.code == "scope_forbidden" {
						details, _ := env["error"].(map[string]any)
						if details["required_scope"] != route.scope {
							t.Errorf("required scope missing: %s", w.Body.String())
						}
					}
				})
			}
			key := allowed[route.scope]
			if route.scope == keyIdentityScope {
				key = missing["read"]
			}
			w := v1TestCall(f, route.method, path, key, bodies[name], "")
			env := v1TestEnvelope(t, w)
			if w.Code >= 500 || w.Code < 200 || w.Code >= 300 && w.Code < 400 {
				t.Errorf("allowed route returned %d %s", w.Code, w.Body.String())
			}
			if w.Code < 300 && env["data"] == nil {
				t.Errorf("missing data: %s", w.Body.String())
			}
			if strings.Contains(route.path, "{") && route.path != "/{$}" {
				foreign := v1TestCall(f, route.method, pathFor(route, true), allowed[route.scope], bodies[name], "")
				expectKeyStatus(t, foreign, 404, "not_found")
			}
		})
	}

	for _, tc := range []struct{ path, scope, body string }{
		{"/database-grants", apikeys.DatabasesWrite, fmt.Sprintf(`{"database_id":%q,"user_id":%q}`, strconv.FormatInt(db.ID, 10), strconv.FormatInt(dbUser.ID, 10))},
		{"/mailboxes", apikeys.MailWrite, fmt.Sprintf(`{"mailcow_domain_id":%q,"local_part":"test","password":"example-password"}`, strconv.FormatInt(mailDomain.ID, 10))},
		{"/forwarding-rules", apikeys.MailWrite, fmt.Sprintf(`{"domain_id":%q,"source":"test@foreign.example.test","destination":"dest@example.test"}`, strconv.FormatInt(domain.ID, 10))},
		{"/backups/restores?confirm=true", apikeys.BackupsWrite, strings.ReplaceAll(bodies["POST /backups/restores"], "99999", strconv.FormatInt(db.ID, 10))},
	} {
		expectKeyStatus(t, v1TestCall(f, POST, tc.path, allowed[tc.scope], tc.body, ""), 404, "not_found")
	}
	session := f.call(GET, v1Base+"/sites", &f.session, "", "", "")
	expectKeyStatus(t, session, 401, "unauthenticated")
	both := f.call(GET, v1Base+"/sites", &f.session, allowed[apikeys.Read], "", "")
	expectKeyStatus(t, both, 400, "ambiguous_credentials")
}

func TestV1AdminDiscovery(t *testing.T) {
	f := setupAPIKeyTest(t, false)
	_, customer := f.issue(t, f.user, f.session, []string{apikeys.Read}, 300, nil)
	for _, scope := range []string{apikeys.AdminRead, apikeys.AdminWrite} {
		_, admin := f.issue(t, f.admin, f.adminSession, []string{scope}, 300, nil)
		for _, path := range []string{"/account", "/admin/account"} {
			out := v1TestCall(f, GET, path, admin, "", "")
			expectKeyStatus(t, out, 200, "")
			data, _ := v1TestEnvelope(t, out)["data"].(map[string]any)
			if len(data) != 4 || data["id"] != "0" || data["object"] != "account" || data["links"] == nil || data["key"] == nil || !strings.Contains(out.Body.String(), scope) {
				t.Fatalf("%s leaked tenant account data or omitted key metadata: %s", path, out.Body.String())
			}
		}
		expectKeyStatus(t, v1TestCall(f, GET, "/sites", admin, "", ""), 403, "key_not_permitted")
	}
	expectKeyStatus(t, v1TestCall(f, GET, "/admin/account", customer, "", ""), 403, "key_not_permitted")
	expectKeyStatus(t, v1TestCall(f, GET, "/admin/billing/invoices", customer, "", ""), 403, "key_not_permitted")
}

func TestV1IdempotencyPaginationAndDryRun(t *testing.T) {
	for _, engine := range []string{"sqlite", "postgres"} {
		t.Run(engine, func(t *testing.T) {
			f := setupAPIKeyTest(t, engine == "postgres")
			_, key := f.issue(t, f.user, f.session, []string{apikeys.Read, apikeys.SitesWrite, apikeys.DatabasesWrite}, 300, nil)
			_, otherKey := f.issue(t, f.user, f.session, []string{apikeys.SitesWrite}, 300, nil)
			_, foreignKey := f.issue(t, f.other, f.otherSession, []string{apikeys.Read, apikeys.SitesWrite}, 300, nil)
			v1TestFeatures(t, f, *f.user.TenantID)
			body := `{"name":"first","runtime":"static"}`
			preview := v1TestCall(f, POST, "/sites?dry_run=true", key, body, "")
			expectKeyStatus(t, preview, 200, "")
			if !strings.Contains(preview.Body.String(), `"dry_run":true`) {
				t.Fatal(preview.Body.String())
			}
			expectKeyStatus(t, v1TestCall(f, POST, "/sites?dry_run=true", key, `{"name":"../bad"}`, ""), 400, "validation_failed")
			before := v1TestEnvelope(t, v1TestCall(f, GET, "/sites", key, "", ""))
			if len(before["data"].([]any)) != 0 {
				t.Fatal("dry run persisted site")
			}

			first := v1TestCall(f, POST, "/sites", key, body, "site-first")
			expectKeyStatus(t, first, 201, "")
			site := v1TestEnvelope(t, first)["data"].(map[string]any)
			id := site["id"].(string)
			replay := v1TestCall(f, POST, "/sites", key, body, "site-first")
			expectKeyStatus(t, replay, 201, "")
			if replay.Header().Get("Idempotent-Replay") != "true" || replay.Body.String() != first.Body.String() {
				t.Fatalf("replay differed: %s", replay.Body.String())
			}
			expectKeyStatus(t, v1TestCall(f, POST, "/sites", key, `{"name":"changed"}`, "site-first"), 422, "idempotency_key_reuse")
			expectKeyStatus(t, v1TestCall(f, POST, "/sites?dry_run=true", key, body, "site-first"), 422, "idempotency_key_reuse")
			expectKeyStatus(t, v1TestCall(f, POST, "/sites", otherKey, `{"name":"second"}`, "site-first"), 201, "")
			expectKeyStatus(t, v1TestCall(f, POST, "/sites", foreignKey, `{"name":"third"}`, "site-first"), 201, "")
			expectKeyStatus(t, v1TestCall(f, POST, "/sites", key, body, strings.Repeat("a", 256)), 400, "invalid_request")
			expectKeyStatus(t, v1TestCall(f, DELETE, "/sites/"+id, key, `{"confirm":"true"}`, ""), 400, "confirmation_required")
			expectKeyStatus(t, v1TestCall(f, PATCH, "/sites/"+id, key, `{"runtime":"static","tenant_id":"2"}`, ""), 400, "validation_failed")

			page := v1TestEnvelope(t, v1TestCall(f, GET, "/sites?limit=1", key, "", ""))
			next := page["next_cursor"].(string)
			expectKeyStatus(t, v1TestCall(f, GET, "/sites?cursor="+next+"X", key, "", ""), 400, "invalid_request")
			expectKeyStatus(t, v1TestCall(f, GET, "/sites?cursor="+next, foreignKey, "", ""), 400, "invalid_request")
			second := v1TestEnvelope(t, v1TestCall(f, GET, "/sites?limit=1&cursor="+next, key, "", ""))
			if second["has_more"] != false || second["data"].([]any)[0].(map[string]any)["id"] != id {
				t.Fatalf("unexpected second page: %v", second)
			}

			path := "/sites/" + id + "/domains"
			domainBody := `{"hostname":"app.example.test"}`
			expectKeyStatus(t, v1TestCall(f, POST, path+"?dry_run=true", key, domainBody, ""), 200, "")
			domain := v1TestCall(f, POST, path, key, domainBody, "domain-first")
			domainReplay := v1TestCall(f, POST, path, key, domainBody, "domain-first")
			for _, w := range []*httptest.ResponseRecorder{domain, domainReplay} {
				expectKeyStatus(t, w, 200, "")
			}
			if !strings.Contains(domain.Body.String(), `"verification_token":"`) ||
				strings.Contains(domainReplay.Body.String(), "verification_token") ||
				!strings.Contains(domainReplay.Body.String(), `"secret_redacted":true`) {
				t.Fatal("proof token replay policy failed")
			}
			expectKeyStatus(t, v1TestCall(f, POST, path+"?dry_run=true", key, domainBody, ""), 409, "conflict")
			expectKeyStatus(t, v1TestCall(f, POST, "/databases?dry_run=true", key, `{"name":"dry_run","engine":"postgres","size_limit_mb":32}`, ""), 200, "")
			dbs := v1TestEnvelope(t, v1TestCall(f, GET, "/databases", key, "", ""))
			if len(dbs["data"].([]any)) != 0 {
				t.Fatal("dry run persisted database")
			}
			if _, err := f.db.ExecContext(t.Context(), "UPDATE api_v1_idempotency SET expires_at=0"); err != nil {
				t.Fatal(err)
			}
			expired := v1TestCall(f, POST, "/sites", key, `{"name":"after-expiry"}`, "site-first")
			expectKeyStatus(t, expired, 201, "")
			if expired.Header().Get("Idempotent-Replay") != "" {
				t.Fatal("expired key was replayed")
			}

		})
	}
}

func TestV1JobsWaitAndSanitization(t *testing.T) {
	f := setupAPIKeyTest(t, false)
	tenant := *f.user.TenantID
	_, key := f.issue(t, f.user, f.session, []string{apikeys.Read, apikeys.Deploy}, 300, nil)
	site, err := f.store.Sites().Create(t.Context(), repository.Site{TenantID: tenant, Name: "wait", Runtime: "static"})
	site = v1TestValue(t, site, err)
	path := fmt.Sprintf("/sites/%d/stop?wait=5s", site.ID)
	finished := make(chan *httptest.ResponseRecorder, 1)
	go func() { finished <- v1TestCall(f, POST, path, key, "", "wait-key") }()
	var job repository.Job
	for deadline := time.Now().Add(3 * time.Second); time.Now().Before(deadline); {
		items, err := f.store.Jobs().ListTenantBefore(t.Context(), tenant, 1<<62, 1)
		if err != nil {
			t.Fatal(err)
		}
		if len(items) > 0 {
			job = items[0]
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if job.ID == 0 {
		t.Fatal("job was not queued")
	}
	expectKeyStatus(t, v1TestCall(f, POST, path, key, "", "wait-key"), 409, "idempotency_in_progress")
	jobPath := fmt.Sprintf("/jobs/%d", job.ID)
	timed := v1TestCall(f, GET, jobPath+"/wait?timeout=1ms", key, "", "")
	expectKeyStatus(t, timed, 200, "")
	if v1TestEnvelope(t, timed)["data"].(map[string]any)["done"] != false {
		t.Fatal(timed.Body.String())
	}
	expectKeyStatus(t, v1TestCall(f, GET, jobPath+"/wait?timeout=61s", key, "", ""), 400, "invalid_request")
	rawError := "CANARY raw agent error password"
	claimed, err := f.store.Jobs().ClaimNextPending(t.Context())
	if err != nil || claimed.ID != job.ID {
		t.Fatalf("claim job: %v", err)
	}
	if err := f.store.Jobs().Finish(repository.WithJobOwner(t.Context(), claimed), job.ID, repository.JobDead, "CANARY raw agent output", &rawError); err != nil {
		t.Fatal(err)
	}
	inline := <-finished
	expectKeyStatus(t, inline, 200, "")
	for _, out := range []*httptest.ResponseRecorder{inline, v1TestCall(f, GET, jobPath, key, "", ""), v1TestCall(f, GET, "/jobs?limit=1", key, "", "")} {
		if !strings.Contains(out.Body.String(), `"status":"failed"`) || !strings.Contains(out.Body.String(), `"code":"job_failed"`) || strings.Contains(out.Body.String(), "CANARY") {
			t.Fatal(out.Body.String())
		}
	}
}

func TestV1OpenAPIMatchesRouter(t *testing.T) {
	s := NewServer(nil, Config{})
	mux := s.routes()
	out := httptest.NewRecorder()
	s.Handler().ServeHTTP(out, httptest.NewRequest(GET, v1Base+"/openapi.json", nil))
	if out.Code != 200 || !strings.Contains(out.Header().Get("Cache-Control"), "max-age") {
		t.Fatal(out.Code)
	}
	var doc struct {
		OpenAPI string
		Info    struct{ Title, Version string }
		Servers []struct{ URL string }
		Paths   map[string]map[string]struct {
			Description  string
			Scope        string `json:"x-required-scope"`
			KeyMetadata  bool   `json:"x-key-metadata"`
			AdminKeyOnly bool   `json:"x-admin-key-only"`
			Responses    map[string]json.RawMessage
			Parameters   []struct {
				Name, In string
				Required bool
				Schema   map[string]any
			}
			Security json.RawMessage
		}
	}
	if err := json.Unmarshal(out.Body.Bytes(), &doc); err != nil {
		t.Fatal(err)
	}
	if doc.OpenAPI != "3.1.0" || doc.Info.Title == "" || doc.Info.Version == "" || len(doc.Servers) != 1 || doc.Servers[0].URL != v1Base {
		t.Fatalf("invalid OpenAPI metadata: %+v", doc.Info)
	}
	var count int
	for path, methods := range doc.Paths {
		if !strings.HasPrefix(path, "/") {
			t.Errorf("invalid path %s", path)
		}
		for method, operation := range methods {
			count++
			pattern := strings.ToUpper(method) + " " + v1Base + path
			if path == "/" {
				pattern += "{$}"
			}
			policy := mux.policies[pattern]
			if policy == nil {
				t.Errorf("unregistered operation %s", pattern)
				continue
			}
			if operation.Description == "" || len(operation.Responses) == 0 {
				t.Errorf("incomplete operation %s", pattern)
			}
			if operation.KeyMetadata {
				operation.Scope = keyIdentityScope
				if operation.AdminKeyOnly {
					operation.Scope = adminIdentityScope
				}
			}
			if operation.Scope != policy(httptest.NewRequest(strings.ToUpper(method), v1Base+"/", nil)) {
				t.Errorf("policy drift for %s", pattern)
			}
			if operation.Scope == "" && string(operation.Security) != "[]" {
				t.Errorf("missing public security override for %s", pattern)
			}
			for _, param := range operation.Parameters {
				if len(param.Schema) == 0 || param.In == "path" && (!param.Required || !strings.Contains(path, "{"+param.Name+"}")) {
					t.Errorf("invalid parameter %s on %s", param.Name, pattern)
				}
			}
			for _, name := range []string{"id", "site"} {
				if !strings.Contains(path, "{"+name+"}") {
					continue
				}
				found := false
				for _, p := range operation.Parameters {
					if p.Name == name && p.In == "path" {
						found = true
					}
				}
				if !found {
					t.Errorf("missing path parameter for %s", pattern)
				}
			}
		}
	}
	var routes int
	for pattern := range mux.patterns {
		if strings.Contains(pattern, " "+v1Base+"/") {
			routes++
		}
	}
	if routes != count {
		t.Errorf("router has %d operations but OpenAPI has %d", routes, count)
	}
	for _, path := range []string{"/llms.txt", v1Base + "/errors"} {
		out := httptest.NewRecorder()
		s.Handler().ServeHTTP(out, httptest.NewRequest(GET, path, nil))
		if out.Code != http.StatusOK || out.Body.Len() == 0 {
			t.Errorf("public discovery route %s: %d", path, out.Code)
		}
	}
}

func TestV1ErrorMapping(t *testing.T) {
	for _, tc := range []struct {
		status              int
		code, message, want string
	}{
		{401, "invalid_api_key", "", "unauthenticated"},
		{403, "tenant_unavailable", "", "tenant_suspended"},
		{403, "", "mail server is not enabled for this tenant", "feature_not_enabled"},
		{403, "", "site limit reached (1)", "quota_exceeded"},
		{429, "", "customer cleanup open limit reached", "rate_limited"},
		{400, "", "invalid hostname", "validation_failed"},
		{503, "", "raw upstream response", "unavailable"},
		{500, "unknown", "raw SQL error", "internal_error"},
	} {
		if got := v1ErrorCode(tc.status, tc.code, tc.message); got != tc.want {
			t.Errorf("%+v: %s", tc, got)
		}
	}
}

func TestV1MailboxPreviewAndQuota(t *testing.T) {
	f := setupAPIKeyTest(t, false)
	tenant := *f.user.TenantID
	v1TestFeatures(t, f, tenant)
	s := NewServer(f.store, Config{APIKeys: f.cfg, JobSecrets: jobTestKey(t)})
	f.handler = s.Handler()
	_, key := f.issue(t, f.user, f.session, []string{apikeys.Read, apikeys.MailWrite}, 300, nil)
	site, err := f.store.Sites().Create(t.Context(), repository.Site{TenantID: tenant, Name: "mail owner"})
	site = v1TestValue(t, site, err)
	domain, err := f.store.Domains().Create(t.Context(), repository.Domain{SiteID: site.ID, Active: true, Hostname: "owned.example.test"})
	domain = v1TestValue(t, domain, err)
	if _, err := f.db.ExecContext(t.Context(), "UPDATE domains SET verified=true, verification_status='verified' WHERE id=$1", domain.ID); err != nil {
		t.Fatal(err)
	}
	mail, err := f.store.MailcowDomains().Create(t.Context(), repository.MailcowDomain{
		TenantID: tenant, DomainName: domain.Hostname, MailcowActive: true, MaxMailboxes: 1, QuotaMB: 100,
	})
	mail = v1TestValue(t, mail, err)
	const canary = "secret-canary-preview-123"
	body := fmt.Sprintf(`{"mailcow_domain_id":"%d","local_part":"owner","password":%q,"quota_mb":10}`, mail.ID, canary)
	preview := v1TestCall(f, POST, "/mailboxes?dry_run=true", key, body, "")
	expectKeyStatus(t, preview, 200, "")
	view := v1TestEnvelope(t, preview)["data"].(map[string]any)
	if view["id"] != "preview" || view["quota_mb"] != float64(10) || strings.Contains(preview.Body.String(), canary) {
		t.Fatal(preview.Body.String())
	}
	boxes, err := f.store.MailcowMailboxes().CountByTenantID(t.Context(), tenant)
	if err != nil || boxes != 0 {
		t.Fatalf("preview changed mailboxes: %d %v", boxes, err)
	}
	expectKeyStatus(t, v1TestCall(f, POST, "/mailboxes?dry_run=true", key, strings.Replace(body, "owner", "../owner", 1), ""), 400, "validation_failed")
	created := v1TestCall(f, POST, "/mailboxes", key, body, "mailbox-1")
	expectKeyStatus(t, created, 202, "")
	replay := v1TestCall(f, POST, "/mailboxes", key, body, "mailbox-1")
	expectKeyStatus(t, replay, 202, "")
	if replay.Header().Get("Idempotent-Replay") != "true" || strings.Contains(replay.Body.String(), canary) {
		t.Fatal(replay.Body.String())
	}
	data := v1TestEnvelope(t, created)["data"].(map[string]any)
	jobID, _ := strconv.ParseInt(data["job"].(map[string]any)["id"].(string), 10, 64)
	job, err := f.store.Jobs().ByID(t.Context(), jobID)
	if err != nil || strings.Contains(job.Payload, canary) {
		t.Fatalf("queued job secrets were not encrypted: %v", err)
	}
	quota := v1TestCall(f, POST, "/mailboxes?dry_run=true", key, strings.Replace(body, "owner", "next", 1), "")
	expectKeyStatus(t, quota, 409, "quota_exceeded")
	details := v1TestEnvelope(t, quota)["error"].(map[string]any)
	if details["current"] != float64(1) || details["limit"] != float64(1) {
		t.Fatal(quota.Body.String())
	}
	usage := v1TestEnvelope(t, v1TestCall(f, GET, "/usage", key, "", ""))["data"].(map[string]any)
	if usage["mailboxes"].(map[string]any)["current"] != float64(1) ||
		usage["disk_bytes"].(map[string]any)["current"] != nil {
		t.Fatalf("unexpected usage: %v", usage)
	}
}

func TestV1RateLimitAndWaitCapacity(t *testing.T) {
	f := setupAPIKeyTest(t, false)
	_, key := f.issue(t, f.user, f.session, []string{apikeys.Read}, 1, nil)
	w := v1TestCall(f, GET, "/account", key, "", "")
	expectKeyStatus(t, w, 200, "")
	if w.Header().Get("X-RateLimit-Limit") != "1" || w.Header().Get("X-RateLimit-Remaining") != "0" {
		t.Fatal(w.Header())
	}
	throttled := v1TestCall(f, GET, "/account", key, "", "")
	expectKeyStatus(t, throttled, 429, "rate_limited")
	if throttled.Header().Get("Retry-After") != "60" ||
		v1TestEnvelope(t, throttled)["error"].(map[string]any)["retry_after_seconds"] != float64(60) {
		t.Fatal(throttled.Body.String())
	}
	s := NewServer(nil, Config{})
	for range 4 {
		release, ok := s.v1AcquireWait(1)
		if !ok {
			t.Fatal("wait slot unavailable")
		}
		defer release()
	}
	if _, ok := s.v1AcquireWait(1); ok {
		t.Fatal("per-key wait cap was not enforced")
	}
	release, ok := s.v1AcquireWait(2)
	if !ok {
		t.Fatal("wait cap affected an unrelated key")
	}
	release()
	release, ok = s.v1AcquireWait(2)
	if !ok {
		t.Fatal("wait slot was not released")
	}
	release()
}
