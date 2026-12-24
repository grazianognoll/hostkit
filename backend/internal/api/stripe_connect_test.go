package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/emanuele/hostkit/backend/internal/auth"
	"github.com/emanuele/hostkit/backend/internal/billing"
	"github.com/emanuele/hostkit/backend/internal/panelsettings"
	"github.com/emanuele/hostkit/backend/internal/storage/repository"
	"github.com/emanuele/hostkit/backend/internal/storage/sqlite"
	stripe "github.com/stripe/stripe-go/v87"
	"github.com/stripe/stripe-go/v87/webhook"
)

const testConnectSecret = "connect-webhook-secret-for-local-tests"

func TestStripeConnectDisabledKeepsOfflineBilling(t *testing.T) {
	_, ts, _ := resellerTestServer(t)
	admin := resellerLogin(t, ts, "panel-admin", "AdminPass-12")
	createReseller(t, ts, admin, "alpha", 2, 20480, 2048)
	addMember(t, ts, admin, "alpha", "alpha-owner", "ResellerA-12")
	alpha := resellerLogin(t, ts, "alpha-owner", "ResellerA-12")
	status := resellerJSON(t, ts, alpha, http.MethodGet, "/api/reseller/connect", nil)
	if status.StatusCode != http.StatusOK {
		t.Fatalf("connect status=%d", status.StatusCode)
	}
	var body connectStatusView
	decodeBody(t, status, &body)
	if body.ConnectAvailable || body.OnboardingStatus != "offline" {
		t.Fatalf("expected offline billing: %+v", body)
	}
	onboard := resellerJSON(t, ts, alpha, http.MethodPost, "/api/reseller/connect/onboard", map[string]any{})
	if onboard.StatusCode != http.StatusNotFound {
		t.Fatalf("disabled onboard status=%d", onboard.StatusCode)
	}
}

func TestStripeConnectOnboardingCheckoutWebhookAndIsolation(t *testing.T) {
	_, store := resellerTestStore(t)
	createConnectAdmin(t, store)

	var mu sync.Mutex
	chargesEnabled := false
	checkoutKey := ""
	fake := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/v1/accounts" && r.Method == http.MethodPost:
			_, _ = io.WriteString(w, `{"id":"acct_Alpha","charges_enabled":false,"payouts_enabled":false,"details_submitted":false}`)
		case r.URL.Path == "/v1/accounts/acct_Alpha":
			mu.Lock()
			enabled := chargesEnabled
			mu.Unlock()
			fmt.Fprintf(w, `{"id":"acct_Alpha","charges_enabled":%t,"payouts_enabled":%t,"details_submitted":true}`, enabled, enabled)
		case r.URL.Path == "/v1/account_links":
			_, _ = io.WriteString(w, `{"url":"https://connect.stripe.com/setup/e/acct_Alpha"}`)
		case r.URL.Path == "/v1/accounts/acct_Alpha/login_links":
			_, _ = io.WriteString(w, `{"url":"https://connect.stripe.com/express/acct_Alpha"}`)
		case r.URL.Path == "/v1/prices/price_Alpha":
			if r.Header.Get("Stripe-Account") != "acct_Alpha" {
				t.Errorf("price lookup missing connected account")
			}
			_, _ = io.WriteString(w, `{"id":"price_Alpha","active":true,"unit_amount":1500,"currency":"usd","billing_scheme":"per_unit","recurring":{"interval":"month","interval_count":1,"usage_type":"licensed"}}`)
		case r.URL.Path == "/v1/customers":
			if r.Header.Get("Stripe-Account") != "acct_Alpha" {
				t.Errorf("customer create missing connected account")
			}
			_, _ = io.WriteString(w, `{"id":"cus_Alpha"}`)
		case r.URL.Path == "/v1/checkout/sessions":
			if err := r.ParseForm(); err != nil || r.Header.Get("Stripe-Account") != "acct_Alpha" || r.Form.Get("subscription_data[application_fee_percent]") != "1.5000" {
				t.Errorf("connect checkout form=%v account=%s err=%v", r.Form, r.Header.Get("Stripe-Account"), err)
			}
			mu.Lock()
			checkoutKey = r.Form.Get("subscription_data[metadata][hostkit_checkout]")
			mu.Unlock()
			_, _ = io.WriteString(w, `{"id":"cs_Alpha","url":"https://checkout.stripe.com/c/pay/alpha"}`)
		case r.URL.Path == "/v1/subscriptions/sub_Alpha":
			if r.Header.Get("Stripe-Account") != "acct_Alpha" {
				t.Errorf("subscription retrieve missing connected account")
			}
			mu.Lock()
			key := checkoutKey
			mu.Unlock()
			fmt.Fprintf(w, `{"id":"sub_Alpha","customer":"cus_Alpha","status":"active","metadata":{"hostkit_checkout":%q},"items":{"data":[{"price":"price_Alpha","quantity":1,"current_period_end":2000000000}],"has_more":false}}`, key)
		case r.URL.Path == "/v1/subscriptions":
			_, _ = io.WriteString(w, `{"data":[],"has_more":false}`)
		default:
			t.Errorf("unexpected Stripe %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(fake.Close)

	ts := connectTestServer(t, store, fake)
	admin := resellerLogin(t, ts, "panel-admin", "AdminPass-12")
	createReseller(t, ts, admin, "alpha", 4, 40960, 4096)
	createReseller(t, ts, admin, "bravo", 4, 40960, 4096)
	addMember(t, ts, admin, "alpha", "alpha-owner", "ResellerA-12")
	addMember(t, ts, admin, "bravo", "bravo-owner", "ResellerB-12")
	alpha := resellerLogin(t, ts, "alpha-owner", "ResellerA-12")
	bravo := resellerLogin(t, ts, "bravo-owner", "ResellerB-12")

	fee := resellerJSON(t, ts, admin, http.MethodPut, "/api/admin/resellers/alpha/billing", map[string]any{
		"billing_mode": "stripe", "wholesale_currency": "USD", "wholesale_monthly_cents": 0, "application_fee_bps": 150,
	})
	if fee.StatusCode != http.StatusOK {
		t.Fatalf("fee update status=%d", fee.StatusCode)
	}

	foreign := resellerJSON(t, ts, bravo, http.MethodGet, "/api/admin/resellers/alpha/connect", nil)
	if foreign.StatusCode != http.StatusForbidden && foreign.StatusCode != http.StatusNotFound {
		t.Fatalf("cross-reseller admin connect status=%d", foreign.StatusCode)
	}
	onboard := resellerJSON(t, ts, alpha, http.MethodPost, "/api/reseller/connect/onboard", map[string]any{})
	if onboard.StatusCode != http.StatusOK {
		t.Fatalf("onboard status=%d", onboard.StatusCode)
	}
	var onboardBody map[string]any
	decodeBody(t, onboard, &onboardBody)
	if onboardBody["url"] != "https://connect.stripe.com/setup/e/acct_Alpha" {
		t.Fatalf("onboard url: %#v", onboardBody)
	}

	mu.Lock()
	chargesEnabled = true
	mu.Unlock()
	postConnectEvent(t, ts, "evt_acct_alpha", "account.updated", "acct_Alpha", `{"id":"acct_Alpha","charges_enabled":true,"payouts_enabled":true,"details_submitted":true}`, testConnectSecret, http.StatusNoContent)
	postConnectEvent(t, ts, "evt_acct_alpha", "account.updated", "acct_Alpha", `{"id":"acct_Alpha","charges_enabled":true,"payouts_enabled":true,"details_submitted":true}`, testConnectSecret, http.StatusNoContent)
	postConnectEvent(t, ts, "evt_bad_sig", "account.updated", "acct_Alpha", `{"id":"acct_Alpha"}`, "wrong-secret", http.StatusBadRequest)
	postConnectEvent(t, ts, "evt_unknown", "account.updated", "acct_Unknown", `{"id":"acct_Unknown"}`, testConnectSecret, http.StatusNoContent)
	postConnectEvent(t, ts, "evt_mismatch", "account.updated", "acct_Alpha", `{"id":"acct_Bravo"}`, testConnectSecret, http.StatusInternalServerError)

	status := resellerJSON(t, ts, alpha, http.MethodGet, "/api/reseller/connect", nil)
	var view connectStatusView
	decodeBody(t, status, &view)
	if !view.ChargesEnabled || view.OnboardingStatus != "complete" || view.ApplicationFeeBPS != 150 {
		t.Fatalf("connect status after webhook: %+v", view)
	}

	planID := saveResellerPlanPrice(t, ts, store, alpha, "alpha-paid", "price_Alpha")
	customerID := createResellerCustomer(t, ts, alpha, "alpha-buyer", planID)
	if _, err := store.Users().Create(t.Context(), repository.User{TenantID: &customerID, Role: repository.RoleClient, Username: "alpha-buyer-login", PasswordHash: mustHash(t, "CustomerPw-12"), Status: "active"}); err != nil {
		t.Fatal(err)
	}
	buyer := resellerLogin(t, ts, "alpha-buyer-login", "CustomerPw-12")
	checkout := resellerJSON(t, ts, buyer, http.MethodPost, "/api/me/billing/checkout", map[string]any{"plan_id": planID})
	if checkout.StatusCode != http.StatusOK {
		var errBody map[string]any
		decodeBody(t, checkout, &errBody)
		t.Fatalf("connect checkout status=%d body=%#v", checkout.StatusCode, errBody)
	}

	state, err := store.Billing().StripeState(t.Context(), customerID)
	if err != nil || state.CustomerID != "cus_Alpha" || state.StripeAccountID != "acct_Alpha" {
		t.Fatalf("connect checkout state: %+v %v", state, err)
	}

	postConnectEvent(t, ts, "evt_sub_alpha", "customer.subscription.created", "acct_Alpha", `{"id":"sub_Alpha","customer":"cus_Alpha"}`, testConnectSecret, http.StatusNoContent)
	postConnectEvent(t, ts, "evt_cross_account", "customer.subscription.created", "acct_Unknown", `{"id":"sub_Alpha","customer":"cus_Alpha"}`, testConnectSecret, http.StatusNoContent)

	updated, err := store.Billing().StripeState(t.Context(), customerID)
	if err != nil || updated.Status != "active" || updated.SubscriptionID != "sub_Alpha" {
		t.Fatalf("connect subscription state: %+v %v", updated, err)
	}

	login := resellerJSON(t, ts, alpha, http.MethodPost, "/api/reseller/connect/login", map[string]any{})
	if login.StatusCode != http.StatusOK {
		t.Fatalf("login link status=%d", login.StatusCode)
	}
}

func TestResellerPaidSignupStaysPendingUntilConnectWebhook(t *testing.T) {
	_, store := resellerTestStore(t)
	createConnectAdmin(t, store)
	var mu sync.Mutex
	checkoutKey := ""
	fake := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/prices/price_Alpha":
			_, _ = io.WriteString(w, `{"id":"price_Alpha","active":true,"unit_amount":1500,"currency":"usd","billing_scheme":"per_unit","recurring":{"interval":"month","interval_count":1,"usage_type":"licensed"}}`)
		case "/v1/customers":
			_, _ = io.WriteString(w, `{"id":"cus_Signup"}`)
		case "/v1/checkout/sessions":
			_ = r.ParseForm()
			mu.Lock()
			checkoutKey = r.Form.Get("subscription_data[metadata][hostkit_checkout]")
			mu.Unlock()
			_, _ = io.WriteString(w, `{"id":"cs_Signup","url":"https://checkout.stripe.com/c/pay/signup"}`)
		case "/v1/subscriptions/sub_Signup":
			mu.Lock()
			key := checkoutKey
			mu.Unlock()
			fmt.Fprintf(w, `{"id":"sub_Signup","customer":"cus_Signup","status":"active","metadata":{"hostkit_checkout":%q},"items":{"data":[{"price":"price_Alpha","quantity":1,"current_period_end":2000000000}],"has_more":false}}`, key)
		case "/v1/subscriptions":
			_, _ = io.WriteString(w, `{"data":[],"has_more":false}`)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(fake.Close)
	if err := store.Setup().Complete(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := store.PanelSettings().Put(t.Context(), repository.PanelSetting{Key: panelsettings.SignupEnabled, Value: "1"}); err != nil {
		t.Fatal(err)
	}
	ts := connectTestServer(t, store, fake)

	admin := resellerLogin(t, ts, "panel-admin", "AdminPass-12")
	createReseller(t, ts, admin, "alpha", 4, 40960, 4096)
	addMember(t, ts, admin, "alpha", "alpha-owner", "ResellerA-12")
	alpha := resellerLogin(t, ts, "alpha-owner", "ResellerA-12")
	if resp := resellerJSON(t, ts, admin, http.MethodPut, "/api/admin/resellers/alpha/branding", map[string]any{"custom_domain": "panel.alpha.test", "brand_name": "Alpha Hosting"}); resp.StatusCode != http.StatusOK {
		t.Fatalf("branding status=%d", resp.StatusCode)
	}
	if _, err := store.Resellers().SaveConnectAccount(t.Context(), repository.ResellerConnectAccount{
		ResellerID: "alpha", StripeAccountID: "acct_Alpha", OnboardingStatus: "complete", ChargesEnabled: true, PayoutsEnabled: true, DetailsSubmitted: true,
	}); err != nil {
		t.Fatal(err)
	}
	planID := saveResellerPlanPrice(t, ts, store, alpha, "alpha-paid", "price_Alpha")

	req, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/signup", bytes.NewReader(mustJSON(map[string]any{
		"name": "Paid Reseller", "email": "paid-reseller@example.test", "password": "CorrectHorse1", "plan_id": planID,
	})))
	req.Host = "panel.alpha.test"
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusCreated {
		raw, _ := io.ReadAll(resp.Body)
		t.Fatalf("reseller paid signup status=%d body=%s", resp.StatusCode, raw)
	}
	var body map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		t.Fatal(err)
	}
	if body["payment_required"] != true {
		t.Fatalf("paid reseller signup: %#v", body)
	}
	tenantID := int64(body["tenant_id"].(float64))
	tenant, err := store.Tenants().ByID(t.Context(), tenantID)
	if err != nil || tenant.Status != "pending_payment" {
		t.Fatalf("tenant status=%s err=%v", tenant.Status, err)
	}
	postConnectEvent(t, ts, "evt_signup_paid", "customer.subscription.created", "acct_Alpha", `{"id":"sub_Signup","customer":"cus_Signup"}`, testConnectSecret, http.StatusNoContent)
	tenant, err = store.Tenants().ByID(t.Context(), tenantID)
	if err != nil || tenant.Status == "pending_payment" {
		t.Fatalf("webhook should activate paid signup, status=%s err=%v", tenant.Status, err)
	}
}

func createConnectAdmin(t *testing.T, store *sqlite.Store) {
	t.Helper()
	if _, err := store.Users().Create(t.Context(), repository.User{Role: repository.RoleAdmin, Username: "panel-admin", PasswordHash: mustHash(t, "AdminPass-12"), Status: "active"}); err != nil {
		t.Fatal(err)
	}
}

func connectTestServer(t *testing.T, store *sqlite.Store, fake *httptest.Server) *httptest.Server {
	t.Helper()
	backend := stripe.GetBackendWithConfig(stripe.APIBackend, &stripe.BackendConfig{URL: stripe.String(fake.URL), HTTPClient: fake.Client(), MaxNetworkRetries: stripe.Int64(0)})
	server := NewServer(store, Config{Stripe: &billing.Stripe{
		Client: stripe.NewClient("sk_test_connect", stripe.WithBackends(&stripe.Backends{API: backend})),
		StripeConfig: billing.StripeConfig{
			WebhookSecret: testStripeSecret, ConnectWebhookSecret: testConnectSecret,
			SuccessURL: "https://panel.example/billing", CancelURL: "https://panel.example/billing", Grace: 7 * 24 * time.Hour,
		},
	}, SessionTTL: time.Hour, CookieSecure: false, DisableAdminMFA: true, JobSecrets: jobTestKey(t)})
	if err := server.BootstrapSetup(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := server.ApplyRuntimeSettings(t.Context()); err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(server.Handler())
	t.Cleanup(ts.Close)
	return ts
}

func saveResellerPlanPrice(t *testing.T, ts *httptest.Server, store *sqlite.Store, session resellerSession, slug, price string) int64 {
	t.Helper()
	resp := resellerJSON(t, ts, session, http.MethodPost, "/api/reseller/plans", map[string]any{
		"name": slug, "slug": slug, "price_cents": 1500, "currency": "USD", "interval": "monthly",
		"limits": map[string]int64{"max_sites": 2, "max_disk_mb": 1024, "max_memory_mb": 512, "max_cpu_cores": 1, "max_database_size_mb": 512, "mailcow_quota_mb": 256},
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("create paid plan status=%d", resp.StatusCode)
	}
	var plan repository.Plan
	decodeBody(t, resp, &plan)
	plan.StripePriceID = price
	saved, err := store.Resellers().SavePlan(t.Context(), "alpha", plan)
	if err != nil {
		t.Fatal(err)
	}
	return saved.ID
}

func mustHash(t *testing.T, password string) string {
	t.Helper()
	hash, err := auth.HashPassword(password)
	if err != nil {
		t.Fatal(err)
	}
	return hash
}

func postConnectEvent(t *testing.T, ts *httptest.Server, id, kind, account, object, secret string, code int) {
	t.Helper()
	payload := fmt.Appendf(nil, `{"id":%q,"object":"event","account":%q,"type":%q,"data":{"object":%s}}`, id, account, kind, object)
	signed := webhook.GenerateTestSignedPayload(&webhook.UnsignedPayload{Payload: payload, Secret: secret})
	req, err := http.NewRequest(http.MethodPost, ts.URL+"/api/billing/stripe/connect/webhook", strings.NewReader(string(payload)))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Stripe-Signature", signed.Header)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != code {
		raw, _ := io.ReadAll(resp.Body)
		t.Fatalf("connect webhook %s: %d, want %d (%s)", id, resp.StatusCode, code, raw)
	}
}
