package actions

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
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
		case "/get/domain/example.test":
			_ = json.NewEncoder(w).Encode(map[string]string{"domain_name": "example.test", "description": inventoryDomainMarker(isolationTenant, 1)})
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
		"domain":"example.test","domain_id":1,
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

func TestPlanMailQuotaRequiresTenantMarker(t *testing.T) {
	var edits, domainEdits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/get/domain/owned.example.test":
			_ = json.NewEncoder(w).Encode(map[string]any{"domain_name": "owned.example.test", "description": inventoryDomainMarker(isolationTenant, 7), "mboxes_in_domain": 3, "aliases_in_domain": "2"})
		case "/get/mailbox/box@owned.example.test":
			fmt.Fprint(w, `{"username":"box@owned.example.test","active":1,"quota":67108864}`)
		case "/edit/domain":
			domainEdits.Add(1)
			var req mailcow.EditDomainRequest
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil || len(req.Items) != 1 || req.Items[0] != "owned.example.test" ||
				req.Attr["mailboxes"] != float64(3) || req.Attr["aliases"] != float64(2) || req.Attr["maxquota"] != float64(32) || req.Attr["quota"] != float64(120) || req.Attr["active"] != nil {
				t.Errorf("domain limits %+v %v", req, err)
			}
			fmt.Fprint(w, `[{"type":"success"}]`)
		case "/edit/mailbox":
			edits.Add(1)
			var req mailcow.EditMailboxRequest
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil || len(req.Items) != 1 ||
				req.Items[0] != "box@owned.example.test" || len(req.Attr) != 1 || req.Attr["quota"] != float64(32) {
				t.Errorf("quota operation %+v %v", req, err)
			}
			fmt.Fprint(w, `[{"type":"success"}]`)
		default:
			t.Errorf("unexpected Mailcow request %s", r.URL.Path)
			w.WriteHeader(400)
		}
	}))
	defer srv.Close()
	executor := NewExecutor(NewRegistry(), t.TempDir(), mailcow.NewClient(srv.URL, "key"))
	payload := []byte(`{"domain":"owned.example.test","domain_id":7,"mailbox":"box@owned.example.test","quota_mb":32,"phase":"lower"}`)
	if _, err := executor.Execute(ActionMailcowApplyPlanQuota, isolationTenant, payload); err != nil {
		t.Fatal(err)
	}
	domainPayload := []byte(`{"domain":"owned.example.test","domain_id":7,"quota_mb":120,"mailbox_quota_mb":32,"max_mailboxes":1,"max_aliases":0}`)
	if _, err := executor.Execute(ActionMailcowApplyPlanQuota, isolationTenant, domainPayload); err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		tenant  string
		payload []byte
	}{
		{backupOtherTenant, payload},
		{isolationTenant, bytes.Replace(payload, []byte(`"domain_id":7`), []byte(`"domain_id":8`), 1)},
		{isolationTenant, bytes.Replace(payload, []byte("box@owned.example.test"), []byte("box@foreign.example.test"), 1)},
		{isolationTenant, bytes.Replace(payload, []byte(`"quota_mb":32`), []byte(`"quota_mb":-1`), 1)},
	} {
		if _, err := executor.Execute(ActionMailcowApplyPlanQuota, test.tenant, test.payload); err == nil {
			t.Fatal("accepted invalid quota target")
		}
	}
	if edits.Load() != 1 || domainEdits.Load() != 1 {
		t.Fatalf("quota edit counts mailbox=%d domain=%d", edits.Load(), domainEdits.Load())
	}
}

func TestMailDomainDeletionRequiresReservationAndInventory(t *testing.T) {
	const host = "example.test"
	for _, tc := range []struct {
		name, marker, mailboxes, aliases, aliasDomains string
		force, wantDelete                              bool
	}{
		{"wrong tenant even with force", inventoryDomainMarker("t0000000000000002", 7), "[]", "[]", "[]", true, false},
		{"legacy marker", "HostKit domain 7", "[]", "[]", "[]", false, false},
		{"unmanaged mailbox", inventoryDomainMarker(isolationTenant, 7), `[{"username":"operator@example.test"}]`, "[]", "[]", false, false},
		{"unmanaged alias", inventoryDomainMarker(isolationTenant, 7), "[]", `[{"id":13,"address":"operator@example.test"}]`, "[]", false, false},
		{"unmanaged alias domain", inventoryDomainMarker(isolationTenant, 7), "[]", "[]", `[{"target_domain":"example.test"}]`, false, false},
		{"managed inventory", inventoryDomainMarker(isolationTenant, 7), `[{"username":"owned@example.test"}]`, `[{"id":12,"address":"owned@example.test"}]`, "[]", false, true},
		{"force skips unmanaged inventory", inventoryDomainMarker(isolationTenant, 7), `[{"username":"operator@example.test"}]`, "[]", "[]", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var deletions, deletedBoxes atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/get/domain/" + host:
					count := 0
					if tc.mailboxes != "[]" && deletedBoxes.Load() == 0 {
						count = 1
					}
					aliases := 0
					if tc.aliases != "[]" {
						aliases = 1
					}
					_ = json.NewEncoder(w).Encode(map[string]any{"domain_name": host, "description": tc.marker, "mboxes_in_domain": count, "aliases_in_domain": aliases})
				case "/get/mailbox/all/" + host:
					fmt.Fprint(w, tc.mailboxes)
				case "/get/alias/all/" + host:
					fmt.Fprint(w, tc.aliases)
				case "/get/alias-domain/all":
					fmt.Fprint(w, tc.aliasDomains)
				case "/delete/mailbox":
					deletedBoxes.Add(1)
					fmt.Fprint(w, `[{"type":"success"}]`)
				case "/delete/domain":
					if tc.mailboxes != "[]" && deletedBoxes.Load() != 1 {
						t.Error("domain deletion attempted with live mailboxes")
					}
					deletions.Add(1)
					fmt.Fprint(w, `[{"type":"success"}]`)
				default:
					t.Errorf("unexpected Mailcow request %s", r.URL.Path)
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			defer srv.Close()
			e := NewExecutor(NewRegistry(), t.TempDir(), mailcow.NewClient(srv.URL, "key"))
			payload := fmt.Sprintf(`{"domain":%q,"domain_id":7,"force":%t,"managed_mailboxes":["owned@example.test"],"managed_aliases":{"owned@example.test":12}}`, host, tc.force)
			_, err := e.Execute(ActionMailcowDeleteDomain, isolationTenant, []byte(payload))
			if (err == nil) != tc.wantDelete || (deletions.Load() == 1) != tc.wantDelete || (!tc.wantDelete && deletedBoxes.Load() != 0) {
				t.Fatalf("deletions = %d, error = %v", deletions.Load(), err)
			}
		})
	}
}

func TestMailMutationsRefuseForeignDomainMarker(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/get/domain/example.test" {
			t.Errorf("foreign action reached Mailcow: %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusForbidden)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"domain_name": "example.test", "description": inventoryDomainMarker("t0000000000000002", 7)})
	}))
	defer srv.Close()
	e := NewExecutor(NewRegistry(), t.TempDir(), mailcow.NewClient(srv.URL, "key"))
	for _, action := range []string{ActionMailcowAddMailbox, ActionMailcowEditMailbox,
		ActionMailcowDeleteMailbox, ActionMailcowSyncAliases, ActionMailcowDKIM, ActionMailcowApplyPlanQuota} {
		_, err := e.Execute(action, isolationTenant, []byte(`{"domain":"example.test","domain_id":7,"mailbox":"box@example.test","quota_mb":10}`))
		if err == nil {
			t.Errorf("%s accepted a foreign marker", action)
		}
	}
}

func TestAliasRecreationOnlyAddsTheMissingManagedAddress(t *testing.T) {
	var created atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/get/domain/example.test":
			_ = json.NewEncoder(w).Encode(map[string]string{"domain_name": "example.test", "description": inventoryDomainMarker(isolationTenant, 1)})
		case "/get/alias/all/example.test":
			fmt.Fprint(w, `[{"id":17,"address":"foreign@example.test","goto":"admin@example.net","active":1},{"id":18,"address":"keep@example.test","goto":"keep@example.net","active":1}]`)
		case "/add/alias":
			var req mailcow.AddAliasRequest
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Address != "owned@example.test" || req.GoTo != "recipient@example.net" || req.Active != 0 {
				t.Errorf("unexpected alias creation: %+v %v", req, err)
			}
			created.Add(1)
			fmt.Fprint(w, `[{"type":"success","msg":["alias_added","owned@example.test",21]}]`)
		default:
			t.Errorf("unexpected mail request: %s %s", r.Method, r.URL.Path)
			w.WriteHeader(400)
		}
	}))
	defer srv.Close()
	e := NewExecutor(NewRegistry(), t.TempDir(), mailcow.NewClient(srv.URL, "test"))
	for _, source := range []string{"foreign@example.test", "unmanaged@example.test", "owned@example.test"} {
		payload := fmt.Sprintf(`{"domain":"example.test","domain_id":1,"recreate_only":true,"recreate_source":%q,
  "managed_aliases":{"foreign@example.test":16,"keep@example.test":18,"owned@example.test":19},
  "aliases":[{"source":%q,"destination":"recipient@example.net","active":false}]}`, source, source)
		output, err := e.Execute(ActionMailcowSyncAliases, isolationTenant, []byte(payload))
		if source == "owned@example.test" {
			if err != nil || output != `{"managed_aliases":{"owned@example.test":21}}` {
				t.Fatalf("creation: %s %v", output, err)
			}
		} else if err == nil {
			t.Fatalf("created unmanaged alias %s", source)
		}
	}
	if created.Load() != 1 {
		t.Fatalf("mail mutations: %d", created.Load())
	}
}

func TestMailboxRecreationPreservesActivationAndRefusesExistingAccount(t *testing.T) {
	var exists atomic.Bool
	var adds atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/get/domain/example.test":
			_ = json.NewEncoder(w).Encode(map[string]string{"domain_name": "example.test", "description": inventoryDomainMarker(isolationTenant, 7)})
		case "/get/mailbox/box@example.test":
			if exists.Load() {
				fmt.Fprint(w, `{"username":"box@example.test","active":0,"quota":5242880}`)
			} else {
				fmt.Fprint(w, `{}`)
			}
		case "/add/mailbox":
			var req mailcow.AddMailboxRequest
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.LocalPart != "box" || req.Domain != "example.test" ||
				req.Password != "replacement-secret" || req.Password2 != req.Password || req.Quota != 5 || req.Active != 0 {
				t.Error("mailbox recreation did not preserve reservation or send the replacement credential")
			}
			adds.Add(1)
			exists.Store(true)
			fmt.Fprint(w, `[{"type":"success","msg":"mailbox_added"}]`)
		default:
			t.Errorf("unexpected mailbox write: %s %s", r.Method, r.URL.Path)
			w.WriteHeader(400)
		}
	}))
	defer srv.Close()
	e := NewExecutor(NewRegistry(), t.TempDir(), mailcow.NewClient(srv.URL, "test"))
	payload := []byte(`{"domain":"example.test","domain_id":7,"mailbox":"box@example.test","local_part":"box","recreate_only":true,
 "password":"replacement-secret","quota_mb":5,"active":false}`)
	output, err := e.Execute(ActionMailcowAddMailbox, isolationTenant, payload)
	if err != nil || strings.Contains(output, "replacement-secret") {
		t.Fatalf("mailbox creation failed or exposed credentials: %v", err)
	}
	if _, err := e.Execute(ActionMailcowAddMailbox, isolationTenant, payload); err == nil {
		t.Fatal("an existing mailbox could be recreated")
	}
	if adds.Load() != 1 {
		t.Fatalf("mailbox writes: %d", adds.Load())
	}
}
