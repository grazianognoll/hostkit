package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/emanuele/hostkit/backend/internal/agentclient"
	"github.com/emanuele/hostkit/backend/internal/agenttest"
	"github.com/emanuele/hostkit/backend/internal/apikeys"
	"github.com/emanuele/hostkit/backend/internal/storage/repository"
)

func TestSiteFilesTenantOwnership(t *testing.T) {
	f := setupAPIKeyTest(t, false)
	ctx := t.Context()
	tenant, err := f.store.Tenants().ByID(ctx, *f.user.TenantID)
	tenant = v1TestValue(t, tenant, err)
	create := func(tenantID int64) repository.Site {
		site, err := f.store.Sites().Create(ctx, repository.Site{TenantID: tenantID, Name: "uploads", Runtime: "static"})
		return v1TestValue(t, site, err)
	}
	owned, foreign := create(tenant.ID), create(*f.other.TenantID)
	var calls atomic.Int32
	agent := agenttest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		var req agentclient.ExecuteRequest
		var in struct {
			Tenant string `json:"tenant_linux_user"`
			UID    int64  `json:"unix_uid"`
			Site   int64  `json:"site_id"`
			siteFileInput
		}
		if json.NewDecoder(r.Body).Decode(&req) != nil || json.Unmarshal(req.Payload, &in) != nil ||
			req.Tenant != tenant.SystemID || req.Action != "site_files" ||
			in.Tenant != tenant.SystemID || in.UID != tenant.UnixUID || in.Site != owned.ID || in.Operation != "list" ||
			r.Header.Get("X-Agent-Signature") == "" {
			t.Errorf("invalid file action scope")
			w.WriteHeader(400)
			return
		}
		_ = json.NewEncoder(w).Encode(agentclient.ExecuteResponse{Status: "ok", Output: `{"entries":[],"truncated":false}`})
	}))
	s := NewServer(f.store, Config{APIKeys: f.cfg, AgentClient: agentclient.New(agent.URL, "token")})
	f.handler = s.Handler()
	_, key := f.issue(t, f.user, f.session, []string{apikeys.SitesWrite}, 100, nil)
	_, read := f.issue(t, f.user, f.session, []string{apikeys.Read}, 100, nil)
	const list = `{"operation":"list","path":"."}`
	check := func(id int64, want int) {
		t.Helper()
		path := fmt.Sprintf("/sites/%d/files", id)
		out := f.call(POST, "/api/me"+path, &f.session, "", list, "")
		if out.Code != want {
			t.Fatalf("session got %d: %s", out.Code, out.Body.String())
		}
		out = v1TestCall(f, POST, path, key, list, "")
		if out.Code != want {
			t.Fatalf("v1 got %d: %s", out.Code, out.Body.String())
		}
		args := fmt.Sprintf(`{"id":"%d","operation":"list","path":"."}`, id)
		mcp := mcpRequest(f.handler, POST, key, "", mcpCall("post_sites_id_files", args))
		match := "site_files"
		if want == 404 {
			match = "not_found"
		}
		if mcp.Code != 200 || !strings.Contains(mcp.Body.String(), match) {
			t.Fatalf("MCP got %d: %s", mcp.Code, mcp.Body.String())
		}
	}
	check(foreign.ID, 404)
	if calls.Load() != 0 {
		t.Fatal("cross-tenant request reached the agent")
	}
	check(owned.ID, 200)
	p := fmt.Sprintf("/sites/%d/files", owned.ID)
	for _, test := range []struct {
		key, body, idem string
		status          int
	}{
		{read, list, "", 403},
		{key, `{"operation":"delete","path":"index.html"}`, "", 400},
		{key, `{"operation":"list","path":".","unix_uid":0}`, "", 400},
		{key, list, "do-not-cache", 400},
	} {
		out := v1TestCall(f, POST, p, test.key, test.body, test.idem)
		if out.Code != test.status {
			t.Fatalf("got %d, want %d: %s", out.Code, test.status, out.Body.String())
		}
	}
	if calls.Load() != 3 {
		t.Fatalf("expected only the three owned requests, got %d", calls.Load())
	}
}
