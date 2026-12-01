package mailcow

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestAddDomain(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-API-Key") != "test-key" {
			t.Errorf("expected X-API-Key header, got %q", r.Header.Get("X-API-Key"))
		}
		if r.URL.Path != "/add/domain" {
			t.Errorf("expected /add/domain, got %s", r.URL.Path)
		}
		var req AddDomainRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Fatalf("decode request: %v", err)
		}
		if req.Domain != "example.com" {
			t.Errorf("expected domain example.com, got %s", req.Domain)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`[{"type":"success","msg":"domain_added"}]`))
	}))
	t.Cleanup(srv.Close)

	client := NewClient(srv.URL, "test-key")
	err := client.AddDomain(context.Background(), AddDomainRequest{
		Domain:       "example.com",
		MaxMailboxes: 10,
		MaxAliases:   50,
		DefQuota:     256,
		MaxQuota:     1024,
		Active:       1,
	})
	if err != nil {
		t.Fatalf("AddDomain: %v", err)
	}
}

func TestAddDomainError(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`[{"type":"danger","msg":"domain_exists"}]`))
	}))
	t.Cleanup(srv.Close)

	client := NewClient(srv.URL, "test-key")
	err := client.AddDomain(context.Background(), AddDomainRequest{Domain: "dup.com"})
	if err == nil {
		t.Fatal("expected error for duplicate domain")
	}
}

func TestAddMailbox(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/add/mailbox" {
			t.Errorf("expected /add/mailbox, got %s", r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`[{"type":"success","msg":"mailbox_added"}]`))
	}))
	t.Cleanup(srv.Close)

	client := NewClient(srv.URL, "test-key")
	err := client.AddMailbox(context.Background(), AddMailboxRequest{
		LocalPart: "admin",
		Domain:    "example.com",
		Name:      "Admin",
		Password:  "securepassword123",
		Quota:     256,
		Active:    1,
	})
	if err != nil {
		t.Fatalf("AddMailbox: %v", err)
	}
}

func TestGetAliases(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/get/alias/all/example.com" {
			t.Errorf("expected /get/alias/all/example.com, got %s", r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`[{"id":1,"address":"info@example.com","goto":"admin@example.com","active":1}]`))
	}))
	t.Cleanup(srv.Close)

	client := NewClient(srv.URL, "test-key")
	aliases, err := client.GetAliases(context.Background(), "example.com")
	if err != nil {
		t.Fatalf("GetAliases: %v", err)
	}
	if len(aliases) != 1 {
		t.Fatalf("expected 1 alias, got %d", len(aliases))
	}
	if aliases[0].Address != "info@example.com" {
		t.Errorf("expected info@example.com, got %s", aliases[0].Address)
	}
}

func TestAddAlias(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/add/alias" {
			t.Errorf("expected /add/alias, got %s", r.URL.Path)
		}
		var req AddAliasRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Fatalf("decode: %v", err)
		}
		if req.Address != "sales@example.com" {
			t.Errorf("expected sales@example.com, got %s", req.Address)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`[{"type":"success","msg":["alias_added","sales@example.com",41]}]`))
	}))
	t.Cleanup(srv.Close)

	client := NewClient(srv.URL, "test-key")
	id, err := client.AddAlias(context.Background(), AddAliasRequest{
		Address: "sales@example.com",
		GoTo:    "alice@example.com,bob@example.com",
		Active:  1,
	})
	if err != nil || id != 41 {
		t.Fatalf("AddAlias id=%d error=%v", id, err)
	}
}

func TestPing(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"type":"success"}`))
	}))
	t.Cleanup(srv.Close)

	client := NewClient(srv.URL, "test-key")
	if err := client.Ping(context.Background()); err != nil {
		t.Fatalf("Ping: %v", err)
	}
}

func TestServerError(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`internal error`))
	}))
	t.Cleanup(srv.Close)

	client := NewClient(srv.URL, "test-key")
	err := client.AddDomain(context.Background(), AddDomainRequest{Domain: "fail.com"})
	if err == nil {
		t.Fatal("expected error for 500 response")
	}
}
