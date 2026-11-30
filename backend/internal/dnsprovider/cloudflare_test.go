package dnsprovider

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func TestCloudflarePaginatesAndProtectsUnmanagedRecords(t *testing.T) {
	var calls []string
	var updated Record
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls = append(calls, r.Method+" "+r.URL.Path)
		if r.Header.Get("Authorization") != "Bearer scoped-token" {
			t.Error("missing scoped token")
		}
		var result any
		info := map[string]any{}
		switch r.URL.Path {
		case "/zones":
			if r.URL.Query().Get("name") != "example.test" {
				t.Error("wrong zone lookup")
			}
			info["total_pages"] = 2
			result = []map[string]string{{"id": "foreign", "name": "other.test"}}
			if r.URL.Query().Get("page") == "2" {
				result = []map[string]string{{"id": "zone1", "name": "example.test"}}
			}
		case "/zones/zone1/dns_records":
			if r.Method != http.MethodGet {
				t.Errorf("unexpected %s", r.Method)
			}
			if r.URL.Query().Get("cursor") == "" {
				info["next_cursor"] = "next"
				result = []Record{{ID: "external", Type: "TXT", Name: "example.test", Content: `"unrelated data"`}}
			} else {
				result = []Record{
					{ID: "mine", Type: "TXT", Name: "example.test", Content: `"v=spf1 mx -all"`, Comment: managedComment},
					{ID: "foreign-mx", Type: "MX", Name: "example.test", Content: "mx.foreign.test", Priority: 10},
				}
			}
		case "/zones/zone1/dns_records/mine":
			if r.Method != http.MethodPatch {
				t.Errorf("unexpected %s", r.Method)
			}
			if err := json.NewDecoder(r.Body).Decode(&updated); err != nil {
				t.Error(err)
			}
			result = updated
		case "/zones/zone1/dns_records/foreign-mx":
			if r.Method != http.MethodGet {
				t.Errorf("unexpected mutation of foreign record: %s", r.Method)
			}
			result = Record{ID: "foreign-mx", Name: "example.test", Type: "MX"}
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"success": true, "result": result, "result_info": info})
	}))
	defer srv.Close()
	c := NewCloudflare("scoped-token")
	c.baseURL = srv.URL
	ctx := context.Background()
	got, err := c.ListRecords(ctx, "example.test")
	if err != nil || len(got) != 3 {
		t.Fatalf("list: %+v %v", got, err)
	}
	if err := c.UpsertRecord(ctx, "example.test", Record{Name: "EXAMPLE.TEST.", Type: "TXT", Content: "v=spf1 mx -all"}); err != nil {
		t.Fatal(err)
	}
	if err := c.UpsertRecord(ctx, "example.test", Record{Name: "example.test", Type: "TXT", Content: "v=spf1 -all"}); err != nil {
		t.Fatal(err)
	}
	if updated.Comment != managedComment || CanonicalContent("TXT", updated.Content) != "v=spf1 -all" {
		t.Fatalf("wrong update: %+v", updated)
	}
	if err := c.UpsertRecord(ctx, "example.test", Record{Name: "example.test", Type: "MX", Content: "mx.host.test", Priority: 10}); err == nil {
		t.Fatal("overwrote conflicting foreign MX")
	}
	if err := c.DeleteRecord(ctx, "example.test", "foreign-mx"); err == nil {
		t.Fatal("deleted untagged record")
	}
	if err := c.UpsertRecord(ctx, "example.test", Record{Name: "example.test.other.test", Type: "A", Content: "192.0.2.1"}); err == nil {
		t.Fatal("accepted an out-of-zone name")
	}
	mutations := 0
	for _, call := range calls {
		if !strings.HasPrefix(call, "GET ") {
			mutations++
		}
	}
	if mutations != 1 {
		t.Fatalf("unexpected mutations: %v", calls)
	}
}

func TestCloudflareReportsProviderErrors(t *testing.T) {
	for _, tc := range []struct {
		status int
		body   string
	}{
		{http.StatusForbidden, `{"success":false,"errors":[{"message":"sensitive upstream data"}]}`},
		{http.StatusOK, `{"success":false,"result":[]}`},
		{http.StatusOK, `invalid`},
	} {
		t.Run(fmt.Sprint(tc), func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tc.status)
				_, _ = fmt.Fprint(w, tc.body)
			}))
			defer srv.Close()
			c := NewCloudflare("token")
			c.baseURL = srv.URL
			if _, err := c.ListRecords(context.Background(), "example.test"); err == nil || strings.Contains(err.Error(), "sensitive upstream") {
				t.Fatalf("unexpected upstream error: %v", err)
			}
		})
	}
}

func TestCloudflareHealthChecksTokenOrZoneAccess(t *testing.T) {
	var active atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.Header.Get("Authorization") != "Bearer scoped-token" {
			t.Error("unexpected probe request")
		}
		switch r.URL.Path {
		case "/user/tokens/verify":
			status := "disabled"
			if active.Load() {
				status = "active"
			}
			fmt.Fprintf(w, `{"success":true,"result":{"status":%q}}`, status)
		case "/zones":
			fmt.Fprint(w, `{"success":true,"result":[{"id":"zone1","name":"example.test"}]}`)
		case "/zones/zone1/dns_records":
			if r.URL.Query().Get("per_page") != "5" {
				t.Error("expected bounded page")
			}
			fmt.Fprint(w, `{"success":true,"result":[]}`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	client := NewCloudflare("scoped-token")
	client.baseURL = srv.URL
	if client.CheckAccess(t.Context(), "") == nil {
		t.Fatal("accepted inactive token")
	}
	active.Store(true)
	for _, zone := range []string{"", "example.test"} {
		if err := client.CheckAccess(t.Context(), zone); err != nil {
			t.Fatal(err)
		}
	}
	if client.CheckAccess(t.Context(), "foreign.test") == nil {
		t.Fatal("accepted foreign zone")
	}
}
