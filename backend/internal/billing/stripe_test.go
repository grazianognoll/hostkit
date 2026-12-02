package billing

import (
	"io"
	"net/http"
	"net/http/httptest"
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
