package dnsprovider

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func TestCloudflareZoneEditsKeepMailOwnership(t *testing.T) {
	id := strings.Repeat("a", 32)
	foreign := strings.Repeat("b", 32)
	managed := strings.Repeat("c", 32)
	var writes atomic.Int32
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer test-token" {
			t.Error("provider did not authenticate")
		}
		path := r.URL.Path
		if path == "/zones" {
			if r.URL.Query().Get("name") != "example.test" {
				t.Error("zone lookup was not exact")
			}
			fmt.Fprint(w, `{"success":true,"result":[{"id":"zone","name":"example.test"}]}`)
			return
		}
		base := "/zones/zone/dns_records"
		if r.Method == "GET" {
			record := Record{ID: strings.TrimPrefix(path, base+"/"), Type: "TXT", Name: "app.example.test"}
			switch record.ID {
			case foreign:
				record.Name = "another.test"
			case managed:
				record.Comment = managedComment
			case id:
			default:
				http.NotFound(w, r)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"success": true, "result": record})
			return
		}
		writes.Add(1)
		switch r.Method {
		case http.MethodPost:
			var body map[string]any
			if json.NewDecoder(r.Body).Decode(&body) != nil || path != base || body["type"] != "SRV" ||
				body["ttl"] != float64(300) || body["data"].(map[string]any)["target"] != "app.example.test" {
				t.Error("unexpected provider create body")
			}
		case http.MethodPatch, http.MethodDelete:
			if path != base+"/"+id {
				t.Error("provider did not scope record ID")
			}
		default:
			t.Errorf("unexpected method %s", r.Method)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"success": true, "result": Record{ID: id, Name: "app.example.test"}})
	}))
	defer s.Close()
	c := &Cloudflare{baseURL: s.URL, token: "test-token", client: s.Client()}
	ctx := t.Context()
	check := func(Record) error { return nil }
	for _, candidate := range []string{foreign, managed, "../../zones", strings.Repeat("d", 32)} {
		if _, err := c.ChangeRecord(ctx, "example.test", candidate, nil, check); !errors.Is(err, ErrRecordNotFound) {
			t.Errorf("invalid or protected ID accepted: %v", err)
		}
	}
	if writes.Load() != 0 {
		t.Fatal("attempted to mutate a protected record")
	}
	create := Record{Type: "SRV", Name: "_test._tcp.example.test", TTL: 300, Data: map[string]any{"priority": 10, "weight": 5, "port": 443, "target": "app.example.test"}}
	if _, err := c.ChangeRecord(ctx, "example.test", "", &create, check); err != nil {
		t.Fatal(err)
	}
	edit := Record{Type: "TXT", Name: "app.example.test", Content: "change", TTL: 300}
	if _, err := c.ChangeRecord(ctx, "example.test", id, &edit, check); err != nil {
		t.Fatal(err)
	}
	if _, err := c.ChangeRecord(ctx, "example.test", id, nil, check); err != nil {
		t.Fatal(err)
	}
	if writes.Load() != 3 {
		t.Fatal("missing provider writes")
	}
}
