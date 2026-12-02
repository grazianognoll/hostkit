package dnsprovider

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
)

func TestCloudflareCutoverBatchTTLPublishAndRollback(t *testing.T) {
	ctx := t.Context()
	const zone = "example.org"
	original := Record{ID: strings.Repeat("a", 32), Name: zone, Type: "A", Content: "192.0.2.10", TTL: 3600, Comment: managedComment}
	manual := Record{ID: strings.Repeat("b", 32), Name: zone, Type: "TXT", Content: `"manual verification"`, TTL: 3600}
	var mu sync.Mutex
	records := []Record{original, manual}
	var writes int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		var result any
		if r.Header.Get("Authorization") != "Bearer scoped-token" {
			t.Error("missing auth")
		}
		switch r.Method + " " + r.URL.Path {
		case "GET /zones":
			result = []map[string]string{{"id": "zone", "name": zone}}
		case "GET /zones/zone/dns_records":
			result = records
		case "POST /zones/zone/dns_records/batch":
			writes++
			var batch struct{ Deletes, Patches, Posts []Record }
			if err := json.NewDecoder(r.Body).Decode(&batch); err != nil {
				t.Error(err)
			}
			for _, record := range batch.Deletes {
				if record.ID == manual.ID {
					t.Error("attempted to delete unmanaged record")
				}
				records = slices.DeleteFunc(records, func(seen Record) bool { return seen.ID == record.ID })
			}
			for _, patch := range batch.Patches {
				if patch.ID != original.ID || patch.TTL != 120 {
					t.Errorf("unexpected TTL patch: %+v", patch)
				}
				for i := range records {
					if records[i].ID == patch.ID {
						records[i].TTL = patch.TTL
					}
				}
			}
			for _, record := range batch.Posts {
				if record.Comment != managedComment {
					t.Error("new record missing ownership marker")
				}
				record.ID = fmt.Sprintf("%032d", writes)
				records = append(records, record)
			}
			result = map[string]any{}
		default:
			t.Errorf("unexpected provider request: %s %s", r.Method, r.URL.Path)
			w.WriteHeader(404)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"success": true, "result": result})
	}))
	defer server.Close()
	provider := NewCloudflare("scoped-token")
	provider.baseURL = server.URL
	list := func() []Record {
		t.Helper()
		got, err := provider.ListRecords(ctx, zone)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}

	if err := provider.ApplyCutover(ctx, zone, CutoverChanges{Expected: list(), TTL: []CutoverTTL{{Before: original, TTL: 120}}}); err != nil {
		t.Fatal(err)
	}
	current := list()
	lowered := current[0]
	if lowered.TTL != 120 {
		t.Fatal("TTL unchanged")
	}
	target := Record{Name: zone, Type: "A", Content: "192.0.2.20", TTL: 300}
	if err := provider.ApplyCutover(ctx, zone, CutoverChanges{Expected: []Record{original, manual}, Delete: []Record{lowered}, Create: []Record{target}}); !errors.Is(err, ErrUnmanagedConflict) {
		t.Fatal("stale diff was accepted")
	}
	if err := provider.ApplyCutover(ctx, zone, CutoverChanges{Expected: current, Delete: []Record{manual}}); !errors.Is(err, ErrUnmanagedConflict) {
		t.Fatal("unmanaged delete accepted")
	}
	if err := provider.ApplyCutover(ctx, zone, CutoverChanges{Expected: current, Delete: []Record{lowered}, Create: []Record{target}}); err != nil {
		t.Fatal(err)
	}
	current = list()
	if len(current) != 2 || current[0].ID != manual.ID || current[1].Content != target.Content {
		t.Fatalf("unexpected published zone %+v", current)
	}
	if err := provider.ApplyCutover(ctx, zone, CutoverChanges{Expected: current, Delete: []Record{current[1]}, Create: []Record{lowered}}); err != nil {
		t.Fatal(err)
	}
	current = list()
	if len(current) != 2 || current[0].ID != manual.ID || current[1].Content != original.Content || current[1].TTL != 120 {
		t.Fatalf("unexpected rolled-back zone %+v", current)
	}
	mu.Lock()
	defer mu.Unlock()
	if writes != 3 {
		t.Fatalf("got %d mutations", writes)
	}
}
