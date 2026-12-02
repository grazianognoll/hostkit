package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/emanuele/hostkit/backend/internal/apikeys"
	"github.com/emanuele/hostkit/backend/internal/auth"
	"github.com/emanuele/hostkit/backend/internal/mcp"
	"github.com/emanuele/hostkit/backend/internal/storage/repository"
)

const mcpOrigin = "https://panel.example.test"

func mcpRequest(handler http.Handler, method, key, origin, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, mcpOrigin+"/mcp", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	if origin != "" {
		req.Header.Set("Origin", origin)
	}
	out := httptest.NewRecorder()
	handler.ServeHTTP(out, req)
	return out
}

func mcpCall(name, args string) string {
	return fmt.Sprintf(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":%q,"arguments":%s}}`, name, args)
}

func TestMCPRegistryCoverage(t *testing.T) {
	s := NewServer(nil, Config{})
	routes := s.v1Routes()
	catalog, err := mcp.ParseCatalog(v1Document(routes))
	if err != nil {
		t.Fatal(err)
	}
	covered := map[string]bool{}
	for _, tool := range catalog.Tools {
		op := tool.Operation()
		if covered[op] {
			t.Fatalf("duplicate tool for %s", op)
		}
		covered[op] = true
	}
	for _, route := range routes {
		op := route.method + " " + strings.TrimSuffix(route.path, "{$}")
		if covered[op] == (catalog.Excluded[op] != "") {
			t.Errorf("%s needs exactly one tool or exclusion", op)
		}
		if !covered[op] && route.scope != keyIdentityScope && route.scope != adminIdentityScope && !route.artifact && route.path != "/admin/tenants/deletion" && !wordpressPasswordRoute(route.path) {
			t.Errorf("unexpected exclusion for %s", op)
		}
	}
	for _, discovery := range v1DiscoveryEndpoints {
		if strings.HasPrefix(discovery.path, v1Base) && catalog.Excluded["GET "+strings.TrimPrefix(discovery.path, v1Base)] == "" {
			t.Errorf("public route %s has no MCP exclusion", discovery.path)
		}
	}
	req := httptest.NewRequest(POST, "/mcp", nil)
	mux := s.routes()
	_, pattern := mux.Handler(req)
	if policy := mux.policies[pattern]; policy == nil || policy(req) != mcpIdentityScope {
		t.Fatal("MCP has no bearer-key policy")
	}
}

func TestMCPHTTP(t *testing.T) {
	f := setupAPIKeyTest(t, false)
	s := NewServer(f.store, Config{APIKeys: f.cfg, WebAuthnOrigin: mcpOrigin})
	s.apiLimiter = auth.NewAPIRateLimiter(500, 5)
	handler := s.Handler()
	readInfo, readKey := f.issue(t, f.user, f.session, []string{apikeys.Read}, 300, nil)
	_, writeKey := f.issue(t, f.user, f.session, []string{apikeys.SitesWrite}, 300, nil)
	_, adminKey := f.issue(t, f.admin, f.adminSession, []string{apikeys.AdminRead}, 300, nil)
	_, adminWrite := f.issue(t, f.admin, f.adminSession, []string{apikeys.AdminWrite}, 300, nil)
	_, billingRead := f.issue(t, f.user, f.session, []string{apikeys.BillingRead}, 300, nil)
	_, restricted := f.issue(t, f.user, f.session, []string{apikeys.Read}, 300, nil, "198.51.100.0/24")
	_, expired := f.issue(t, f.user, f.session, []string{apikeys.Read}, 300, ptr(time.Now().Add(-time.Hour)))
	_, rateKey := f.issue(t, f.user, f.session, []string{apikeys.Read}, 1, nil)
	ping := `{"jsonrpc":"2.0","id":1,"method":"ping"}`
	list := `{"jsonrpc":"2.0","id":"list","method":"tools/list"}`
	owned, err := f.store.Sites().Create(t.Context(), repository.Site{TenantID: *f.user.TenantID, Name: "mcp-owned", Runtime: "static"})
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name, key, origin, method, body string
		status                          int
		includes, excludes              string
	}{
		{"initialize", readKey, mcpOrigin, POST, `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","clientInfo":{"name":"test","version":"1"},"capabilities":{}}}`, 200, `"protocolVersion":"2025-06-18"`, ""},
		{"notification", readKey, "", POST, `{"jsonrpc":"2.0","method":"notifications/initialized"}`, 202, "", "jsonrpc"},
		{"scope read", readKey, "", POST, list, 200, `"name":"list_sites"`, `"name":"create_site"`},
		{"scope write without read", writeKey, "", POST, list, 200, `"name":"create_site"`, `"name":"list_sites"`},
		{"own site", readKey, "", POST, mcpCall("get_site", fmt.Sprintf(`{"id":"%d"}`, owned.ID)), 200, "mcp-owned", "foreign"},
		{"cross-tenant read", readKey, "", POST, mcpCall("get_site", fmt.Sprintf(`{"id":"%d"}`, f.foreignSite)), 200, "not_found", "foreign"},
		{"WordPress update confirmation", writeKey, "", POST, mcpCall("update_wordpress", fmt.Sprintf(`{"id":"%d","core":"minor"}`, owned.ID)), 200, "confirmation_required", ""},
		{"WordPress update scope", writeKey, "", POST, mcpCall("update_wordpress", fmt.Sprintf(`{"id":"%d","core":"minor","confirm":true,"wait_seconds":0}`, f.foreignSite)), 200, "not_found", "invalid_arguments"},
		{"WordPress staging push confirmation", writeKey, "", POST, mcpCall("push_wordpress_staging", fmt.Sprintf(`{"id":"%d","name":"mcp-owned","scope":"both"}`, owned.ID)), 200, "confirmation_required", ""},
		{"WordPress staging delete scope", writeKey, "", POST, mcpCall("delete_wordpress_staging", fmt.Sprintf(`{"id":"%d","confirm":true,"wait_seconds":0}`, f.foreignSite)), 200, "not_found", ""},
		{"cross-tenant delete", writeKey, "", POST, mcpCall("delete_site", fmt.Sprintf(`{"id":"%d","confirm":true,"wait_seconds":0}`, f.foreignSite)), 200, "not_found", "foreign"},
		{"scope call enforcement", writeKey, "", POST, mcpCall("list_sites", `{}`), 200, "scope_forbidden", "mcp-owned"},
		{"create site", writeKey, "", POST, mcpCall("create_site", `{"name":"mcp-created","runtime":"static"}`), 200, "mcp-created", "isError\":true"},
		{"invalid ID", readKey, "", POST, mcpCall("get_site", `{"id":"../1"}`), 200, "invalid_arguments", ""},
		{"forged tenant", writeKey, "", POST, mcpCall("create_site", `{"name":"bad","tenant_id":"2"}`), 200, "invalid_arguments", ""},
		{"wrong Origin", readKey, "https://rebind.example.test", POST, ping, 403, "", ""},
		{"missing key", "", "", POST, ping, 401, "unauthenticated", ""},
		{"invalid key", "hk_live_invalid_canary", "", POST, ping, 401, "invalid_api_key", "hk_live_invalid_canary"},
		{"expired key", expired, "", POST, ping, 401, "key_expired", ""},
		{"billing read", billingRead, "", POST, list, 200, `"name":"list_invoices"`, `"name":"list_coupons"`},
		{"admin coupon confirmation", adminWrite, "", POST, mcpCall("create_coupon", `{"duration":"once","percent_off":12.5}`), 200, "confirmation_required", ""},
		{"admin coupon execution", adminWrite, "", POST, mcpCall("create_coupon", `{"duration":"once","percent_off":12.5,"confirm":true}`), 200, "not_found", "invalid_arguments"},
		{"customer cannot call admin coupons", billingRead, "", POST, mcpCall("list_coupons", `{}`), 200, "scope_forbidden", ""},

		{"admin key", adminKey, "", POST, list, 200, `"name":"list_coupons"`, `"name":"list_invoices"`},
		{"admin cannot call customer invoices", adminKey, "", POST, mcpCall("list_invoices", `{}`), 200, "scope_forbidden", ""},
		{"IP-restricted key", restricted, "", POST, ping, 403, "ip_not_allowed", ""},
		{"get without streaming", readKey, "", GET, "", 405, "", ""},
		{"parse error", readKey, "", POST, `{"jsonrpc":`, 400, "-32700", ""},
		{"invalid JSON-RPC", readKey, "", POST, `{"jsonrpc":"1.0","id":1,"method":"ping"}`, 400, "-32600", ""},
		{"oversized", readKey, "", POST, strings.Repeat(" ", mcp.MaxRequest+1), 413, "", ""},
		{"credential canary", readKey, "", POST, fmt.Sprintf(`{"jsonrpc":"2.0","id":%q,"method":"ping"}`, readKey), 400, "", ""},
		{"escaped credential canary", readKey, "", POST, fmt.Sprintf(`{"ignored":1e309,"jsonrpc":"2.0","id":"\u0068%s","method":"ping"}`, readKey[1:]), 400, "", ""},
		{"rate limit first", rateKey, "", POST, ping, 200, "result", ""},
		{"rate limit second", rateKey, "", POST, ping, 429, "rate_limited", ""},
		{"guide resource", readKey, "", POST, `{"jsonrpc":"2.0","id":1,"method":"resources/read","params":{"uri":"hostkit://docs/agent-guide"}}`, 200, "HostKit customer API", ""},
		{"OpenAPI resource", readKey, "", POST, `{"jsonrpc":"2.0","id":1,"method":"resources/read","params":{"uri":"hostkit://docs/openapi.json"}}`, 200, "/deployments", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			out := mcpRequest(handler, tc.method, tc.key, tc.origin, tc.body)
			response := out.Body.String()
			if out.Code != tc.status || !strings.Contains(response, tc.includes) || tc.excludes != "" && strings.Contains(response, tc.excludes) {
				t.Fatalf("status=%d includes wanted content=%t forbidden content present=%t", out.Code, strings.Contains(response, tc.includes), tc.excludes != "" && strings.Contains(response, tc.excludes))
			}
			if tc.key != "" && strings.Contains(response, tc.key) {
				t.Fatal("response leaked bearer key")
			}
		})
	}
	t.Run("account key metadata", func(t *testing.T) {
		f.handler = handler
		result := v1TestEnvelope(t, v1TestCall(f, GET, "/account", writeKey, "", ""))
		data := result["data"].(map[string]any)
		if data["key"] == nil || data["plan"] != nil || data["name"] != nil {
			t.Fatal("non-read key did not get metadata-only account response")
		}
		result = v1TestEnvelope(t, v1TestCall(f, GET, "/account", readKey, "", ""))
		key := result["data"].(map[string]any)["key"].(map[string]any)
		if key["prefix"] != readInfo.Prefix || key["scopes"].([]any)[0] != apikeys.Read {
			t.Fatal("account returned incorrect key metadata")
		}
	})
	t.Run("audit attribution", func(t *testing.T) {
		out := mcpRequest(handler, POST, readKey, "", mcpCall("get_site", fmt.Sprintf(`{"id":"%d"}`, owned.ID)))
		if out.Code != 200 || !strings.Contains(out.Body.String(), "mcp-owned") {
			t.Fatal("could not read the site through MCP")
		}
		entries, err := f.store.AuditLogs().ListRecent(t.Context(), 100)
		if err != nil {
			t.Fatal(err)
		}
		attributed := false
		for _, entry := range entries {
			encoded, _ := json.Marshal(entry)
			if strings.Contains(string(encoded), readKey) || strings.Contains(string(encoded), writeKey) {
				t.Fatal("audit leaked bearer key")
			}
			if entry.Target == "GET /api/v1/sites/{id}" && strings.Contains(entry.Metadata, `"via":"mcp"`) && strings.Contains(entry.Metadata, readInfo.Prefix) {
				attributed = true
			}
		}
		if !attributed {
			t.Fatal("v1 operation audit lacks MCP attribution")
		}
	})
}

func TestMCPDestructiveToolsRequireConfirmation(t *testing.T) {
	f := setupAPIKeyTest(t, false)
	s := NewServer(f.store, Config{APIKeys: f.cfg})
	s.apiLimiter = auth.NewAPIRateLimiter(500, 5)
	handler := s.Handler()
	_, token := f.issue(t, f.user, f.session, []string{apikeys.Read}, 300, nil)
	catalog, err := mcp.ParseCatalog(v1Document(s.v1Routes()))
	if err != nil {
		t.Fatal(err)
	}
	for _, tool := range catalog.Tools {
		if !tool.Annotations["destructiveHint"] {
			if strings.HasPrefix(tool.Operation(), "DELETE ") || tool.Name == "rollback_site" {
				t.Errorf("%s lacks a destructive annotation", tool.Name)
			}
			continue
		}
		t.Run(tool.Name, func(t *testing.T) {
			for _, args := range []string{`{}`, `{"confirm":false}`, `{"confirm":"true"}`, `{"confirm":[]}`} {
				out := mcpRequest(handler, POST, token, "", mcpCall(tool.Name, args))
				if out.Code != 200 || !strings.Contains(out.Body.String(), "confirmation_required") || !strings.Contains(out.Body.String(), `"isError":true`) {
					t.Fatalf("unexpected confirmation response %d %s", out.Code, out.Body.String())
				}
			}
		})
	}
}
