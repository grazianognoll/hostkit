package billing

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/emanuele/hostkit/backend/internal/storage/repository"
	stripe "github.com/stripe/stripe-go/v87"
)

func TestStripeManualTaxCheckout(t *testing.T) {
	fake := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil || r.URL.Path != "/v1/checkout/sessions" ||
			r.Form.Get("line_items[0][tax_rates][0]") != "txr_First" || r.Form.Get("line_items[0][tax_rates][1]") != "txr_Second" ||
			r.Form.Get("automatic_tax[enabled]") != "" || r.Form.Get("allow_promotion_codes") != "false" {
			t.Errorf("manual rate checkout: %s %v %v", r.URL, r.Form, err)
		}
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"id":"cs_Test","url":"https://checkout.stripe.com/c/pay/example"}`)
	}))
	t.Cleanup(fake.Close)
	cfg := StripeConfig{SecretKey: "sk_test_example", WebhookSecret: "whsec_example", SuccessURL: "https://example.test/billing", CancelURL: "https://example.test/billing", TaxRateIDs: []string{"txr_First", "txr_Second"}}
	integration, err := NewStripe(cfg)
	if err != nil {
		t.Fatal(err)
	}
	backend := stripe.GetBackendWithConfig(stripe.APIBackend, &stripe.BackendConfig{URL: stripe.String(fake.URL), HTTPClient: fake.Client(), MaxNetworkRetries: stripe.Int64(0)})
	integration.Client = stripe.NewClient(cfg.SecretKey, stripe.WithBackends(&stripe.Backends{API: backend}))
	if _, err := integration.Checkout(t.Context(), repository.StripeState{CustomerID: "cus_Test", CheckoutKey: "test", CheckoutUntil: time.Now().Add(time.Hour).Unix()}, "price_Test"); err != nil {
		t.Fatal(err)
	}

	cfg.AutomaticTax = true
	if _, err := NewStripe(cfg); err == nil {
		t.Fatal("enabled both tax modes")
	}
	cfg.AutomaticTax = false
	cfg.TaxRateIDs = []string{"txr_../Other"}
	if _, err := NewStripe(cfg); err == nil {
		t.Fatal("accepted invalid rate ID")
	}
}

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
