package mailcow

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestDKIMGenerationAndUsage(t *testing.T) {
	added := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/get/dkim/example.test":
			if added == 0 {
				_, _ = fmt.Fprint(w, `{}`)
			} else {
				_, _ = fmt.Fprint(w, `{"dkim_selector":"dkim","dkim_txt":"\"v=DKIM1;k=rsa;\" \"p=abcd\"","privkey":"private"}`)
			}
		case "/add/dkim":
			added++
			var req struct {
				Domains string
				KeySize int `json:"key_size"`
			}
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Domains != "example.test" || req.KeySize != 2048 {
				t.Errorf("unexpected DKIM request: %+v: %v", req, err)
			}
			_, _ = fmt.Fprint(w, `[{"type":"success"}]`)
		case "/get/mailbox/box@example.test":
			_, _ = fmt.Fprint(w, `{"username":"box@example.test","quota_used":42}`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	client := NewClient(srv.URL, "key")
	ctx := context.Background()
	for range 2 {
		record, err := client.EnsureDKIM(ctx, "example.test")
		if err != nil || record.Selector != "dkim" || record.TXT != "v=DKIM1;k=rsa;p=abcd" {
			t.Fatalf("invalid public DKIM: %+v %v", record, err)
		}
	}
	if added != 1 {
		t.Fatalf("generated %d keys", added)
	}
	usage, err := client.MailboxUsage(ctx, "box@example.test")
	if err != nil || usage.Bytes != 42 {
		t.Fatalf("got %+v %v", usage, err)
	}
	if _, err := client.MailboxUsage(ctx, "foreign@example.test"); err == nil {
		t.Fatal("missing mailbox usage accepted")
	}
}

func TestHealthReportsMailcowFailures(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/get/status/version":
			w.WriteHeader(http.StatusBadGateway)
		case "/get/status/containers":
			_, _ = fmt.Fprint(w, `{"rspamd":{"state":"exited"},"postfix":{"state":"running"}}`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	h := NewClient(srv.URL, "key").Health(context.Background(), "")
	if h.Version != "" || !strings.Contains(h.Checks["version"], "502") || h.Checks["container:rspamd"] != "state: exited" {
		t.Fatalf("got %+v", h)
	}
	for _, check := range []string{"tcp:25", "tcp:587", "tcp:993"} {
		if h.Checks[check] == "" || h.Checks[check] == "ok" {
			t.Fatalf("missing TCP failure: %+v", h)
		}
	}
}
