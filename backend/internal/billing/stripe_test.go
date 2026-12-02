package billing

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/emanuele/hostkit/backend/internal/storage/repository"
	stripe "github.com/stripe/stripe-go/v87"
)

func TestCancelTenantSubscription(t *testing.T) {
	for _, tc := range []struct {
		name, owner string
		periodEnd   bool
		want        string
	}{
		{"immediate", "cus_tenant", false, "DELETE"},
		{"period end", "cus_tenant", true, "POST"},
		{"wrong customer", "cus_other", false, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var mu sync.Mutex
			var writeMethod string
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				defer mu.Unlock()
				if r.URL.Path != "/v1/subscriptions/sub_tenant" {
					t.Errorf("unexpected Stripe resource: %s", r.URL.Path)
					w.WriteHeader(404)
					return
				}
				if r.Method != "GET" {
					if writeMethod != "" {
						t.Error("already-canceled or scheduled subscription was mutated again")
					}
					writeMethod = r.Method
				}
				if r.Method == "POST" && r.FormValue("cancel_at_period_end") != "true" {
					t.Error("Stripe update did not request period-end cancellation")
				}
				state := "active"
				if writeMethod == "DELETE" {
					state = "canceled"
				}
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(map[string]any{"id": "sub_tenant", "object": "subscription", "status": state, "customer": tc.owner, "cancel_at_period_end": writeMethod == "POST"})
			}))
			defer server.Close()
			backend := stripe.GetBackendWithConfig(stripe.APIBackend, &stripe.BackendConfig{
				URL: stripe.String(server.URL), HTTPClient: server.Client(), MaxNetworkRetries: stripe.Int64(0),
				LeveledLogger: &stripe.LeveledLogger{Level: stripe.LevelNull},
			})
			provider := &Stripe{Client: stripe.NewClient("stripe-fixture", stripe.WithBackends(&stripe.Backends{API: backend}))}
			state := repository.StripeState{CustomerID: "cus_tenant", SubscriptionID: "sub_tenant"}
			for range 2 {
				err := provider.CancelTenantSubscription(t.Context(), state, tc.periodEnd)
				if (err != nil) != (tc.want == "") {
					t.Fatal(fmt.Errorf("unexpected cancellation result: %w", err))
				}
			}
			mu.Lock()
			if writeMethod != tc.want {
				t.Errorf("expected write %q, got %q", tc.want, writeMethod)
			}
			mu.Unlock()
		})
	}
}
