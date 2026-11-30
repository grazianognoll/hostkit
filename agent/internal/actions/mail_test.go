package actions

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/emanuele/hostkit/agent/internal/mailcow"
)

func TestMailDomainQuotasAreDistinctAndRetryDoesNotAdoptForeign(t *testing.T) {
	var added atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/get/domain/owned.example.test":
			if added.Load() == 0 {
				fmt.Fprint(w, `{}`)
			} else {
				_ = json.NewEncoder(w).Encode(map[string]string{"domain_name": "owned.example.test", "description": inventoryDomainMarker(isolationTenant, 7)})
			}
		case "/get/domain/foreign.example.test":
			fmt.Fprint(w, `{"domain_name":"foreign.example.test","description":"operator-managed"}`)
		case "/add/domain":
			added.Add(1)
			var req mailcow.AddDomainRequest
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.MaxQuota != 70 || req.DefQuota != 70 ||
				req.Quota != 125 || req.MaxAliases != 0 || req.Description != inventoryDomainMarker(isolationTenant, 7) {
				t.Errorf("invalid Mailcow quota request: %+v %v", req, err)
			}
			fmt.Fprint(w, `[{"type":"success"}]`)
		default:
			t.Errorf("unexpected route: %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	executor := NewExecutor(NewRegistry(), t.TempDir(), mailcow.NewClient(srv.URL, "key"))
	req := []byte(`{"domain":"owned.example.test","domain_id":7,"max_mailboxes":2,"max_aliases":0,"quota_mb":125,"mailbox_quota_mb":70}`)
	for range 2 {
		if _, err := executor.Execute(ActionMailcowAddDomain, isolationTenant, req); err != nil {
			t.Fatal(err)
		}
	}
	foreign := bytes.Replace(req, []byte("owned.example.test"), []byte("foreign.example.test"), 1)
	if _, err := executor.Execute(ActionMailcowAddDomain, isolationTenant, foreign); err == nil {
		t.Fatal("adopted an independent domain")
	}
	if added.Load() != 1 {
		t.Fatalf("expected a single add, got %d", added.Load())
	}
}

func TestMailInspectionScopeRejectsForeignAndMalformedMailboxPaths(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("invalid request reached Mailcow: %s", r.URL.Path)
		w.WriteHeader(http.StatusBadRequest)
	}))
	defer srv.Close()
	t.Setenv("HOSTKIT_MAIL_HOST", "mail.example.test")
	e := NewExecutor(NewRegistry(), t.TempDir(), mailcow.NewClient(srv.URL, "key"))
	for _, testcase := range []struct{ action, tenant, payload string }{
		{ActionMailcowUsage, isolationTenant, `{"domain":"example.test","mailbox":"other@foreign.test"}`},
		{ActionMailcowUsage, isolationTenant, `{"domain":"example.test","mailbox":"../admin@example.test"}`},
		{ActionMailcowHealth, isolationTenant, `{}`},
	} {
		if _, err := e.Execute(testcase.action, testcase.tenant, []byte(testcase.payload)); err == nil {
			t.Fatalf("accepted %s %s", testcase.action, testcase.payload)
		}
	}
}

func TestAliasSyncKeepsForeignAliasAndReturnsNewOwnership(t *testing.T) {
	var created atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/get/alias/all/example.test":
			fmt.Fprint(w, `[{"id":17,"address":"operator@example.test","goto":"admin@example.net","active":1}]`)
		case "/add/alias":
			var req mailcow.AddAliasRequest
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Address != "owned@example.test" {
				t.Errorf("unexpected alias add %+v: %v", req, err)
			}
			created.Add(1)
			fmt.Fprint(w, `[{"type":"success","msg":["alias_added","owned@example.test",21]}]`)
		default:
			t.Errorf("unexpected alias mutation: %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	e := NewExecutor(NewRegistry(), t.TempDir(), mailcow.NewClient(srv.URL, "key"))
	result, err := e.Execute(ActionMailcowSyncAliases, isolationTenant, []byte(`{
		"domain":"example.test",
		"managed_aliases":{"operator@example.test":16},
		"aliases":[
			{"source":"operator@example.test","destination":"other@example.net","active":true},
			{"source":"owned@example.test","destination":"other@example.net","active":true}
		]
	}`))
	want := `{"errors":["alias already exists outside HostKit: operator@example.test"],"managed_aliases":{"owned@example.test":21}}`
	if err != nil || result != want || created.Load() != 1 {
		t.Fatalf("got %s, %v", result, err)
	}
}

func TestMailUsageRequiresSignedTenantReservation(t *testing.T) {
	const host = "owned.example.test"
	var mailboxReads atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/get/domain/" + host:
			_ = json.NewEncoder(w).Encode(map[string]string{"domain_name": host, "description": inventoryDomainMarker(isolationTenant, 7)})
		case "/get/mailbox/box@" + host:
			mailboxReads.Add(1)
			fmt.Fprint(w, `{"username":"box@owned.example.test","quota_used":42}`)
		default:
			t.Errorf("unexpected request %s", r.URL.Path)
			w.WriteHeader(404)
		}
	}))
	defer srv.Close()
	e := NewExecutor(NewRegistry(), t.TempDir(), mailcow.NewClient(srv.URL, "key"))
	for _, tc := range []struct {
		tenant, id string
		ok         bool
	}{
		{"t0000000000000002", "7", false}, {isolationTenant, "8", false}, {isolationTenant, "-1", false},
		{isolationTenant, "7", true},
	} {
		body := fmt.Sprintf(`{"domain":%q,"domain_id":%q,"mailbox":%q}`, host, tc.id, "box@"+host)
		got, err := e.Execute(ActionMailcowUsage, tc.tenant, []byte(body))
		if (err == nil) != tc.ok || (tc.ok && got != `{"username":"box@owned.example.test","bytes":42}`) {
			t.Fatalf("got %s (%v) for %+v", got, err, tc)
		}
	}
	if mailboxReads.Load() != 1 {
		t.Fatal("foreign mailbox read")
	}
}
