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

func TestConnectCheckoutUsesAccountAndApplicationFee(t *testing.T) {
	fake := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Stripe-Account") != "acct_Reseller" {
			t.Errorf("missing connected account header: %s", r.Header.Get("Stripe-Account"))
		}
		if err := r.ParseForm(); err != nil || r.URL.Path != "/v1/checkout/sessions" ||
			r.Form.Get("subscription_data[application_fee_percent]") != "2.5000" ||
			r.Form.Get("line_items[0][price]") != "price_Reseller" {
			t.Errorf("connect checkout: %s %v %v", r.URL, r.Form, err)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"cs_Connect","url":"https://checkout.stripe.com/c/pay/connect"}`)
	}))
	t.Cleanup(fake.Close)
	cfg := StripeConfig{SecretKey: "sk_test_example", WebhookSecret: "whsec_example", ConnectWebhookSecret: "whsec_connect", SuccessURL: "https://example.test/billing", CancelURL: "https://example.test/billing"}
	integration, err := NewStripe(cfg)
	if err != nil {
		t.Fatal(err)
	}
	backend := stripe.GetBackendWithConfig(stripe.APIBackend, &stripe.BackendConfig{URL: stripe.String(fake.URL), HTTPClient: fake.Client(), MaxNetworkRetries: stripe.Int64(0)})
	integration.Client = stripe.NewClient(cfg.SecretKey, stripe.WithBackends(&stripe.Backends{API: backend}))
	url, err := integration.CheckoutOnAccount(t.Context(), "acct_Reseller", repository.StripeState{CustomerID: "cus_Reseller", CheckoutKey: "connect", CheckoutUntil: time.Now().Add(time.Hour).Unix()}, "price_Reseller", 250)
	if err != nil || url != "https://checkout.stripe.com/c/pay/connect" {
		t.Fatalf("checkout url=%s err=%v", url, err)
	}
}

func TestConnectOnboardingCreatesExpressAccount(t *testing.T) {
	fake := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/accounts":
			if err := r.ParseForm(); err != nil || r.Form.Get("type") != "express" || r.Form.Get("capabilities[card_payments][requested]") != "true" {
				t.Errorf("express account: %v %v", r.Form, err)
			}
			_, _ = io.WriteString(w, `{"id":"acct_Reseller","charges_enabled":false,"payouts_enabled":false,"details_submitted":false}`)
		case "/v1/account_links":
			if err := r.ParseForm(); err != nil || r.Form.Get("account") != "acct_Reseller" || r.Form.Get("type") != "account_onboarding" {
				t.Errorf("account link: %v %v", r.Form, err)
			}
			_, _ = io.WriteString(w, `{"url":"https://connect.stripe.com/setup/e/acct_Reseller"}`)
		default:
			t.Errorf("unexpected %s", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(fake.Close)
	cfg := StripeConfig{SecretKey: "sk_test_example", WebhookSecret: "whsec_example", ConnectWebhookSecret: "whsec_connect", SuccessURL: "https://example.test/billing", CancelURL: "https://example.test/billing"}
	integration, err := NewStripe(cfg)
	if err != nil {
		t.Fatal(err)
	}
	backend := stripe.GetBackendWithConfig(stripe.APIBackend, &stripe.BackendConfig{URL: stripe.String(fake.URL), HTTPClient: fake.Client(), MaxNetworkRetries: stripe.Int64(0)})
	integration.Client = stripe.NewClient(cfg.SecretKey, stripe.WithBackends(&stripe.Backends{API: backend}))
	id, err := integration.CreateExpressAccount(t.Context(), "alpha", "Alpha Hosting")
	if err != nil || id != "acct_Reseller" {
		t.Fatalf("account=%s err=%v", id, err)
	}
	link, err := integration.CreateAccountLink(t.Context(), id, "https://example.test/reseller", "https://example.test/reseller")
	if err != nil || link != "https://connect.stripe.com/setup/e/acct_Reseller" {
		t.Fatalf("link=%s err=%v", link, err)
	}
}
