package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/emanuele/hostkit/backend/internal/auth"
	"github.com/emanuele/hostkit/backend/internal/billing"
	"github.com/emanuele/hostkit/backend/internal/oidc"
	"github.com/emanuele/hostkit/backend/internal/storage/repository"
	"github.com/emanuele/hostkit/backend/internal/storage/sqlite"
)

func TestOIDCRejectsUnverifiedAndPartialAccountMatches(t *testing.T) {
	db := mustOpenMigratedDB(t)
	store := sqlite.NewStore(db)
	hash, err := auth.HashPassword("secret-client1")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Users().Create(t.Context(), repository.User{Username: "client1", Role: repository.RoleClient, PasswordHash: hash, Status: "active"}); err != nil {
		t.Fatal(err)
	}
	idp := newAPITestIDP(t)
	client, err := oidc.New(oidc.Config{
		Enabled: true, Issuer: idp.URL, ClientID: "hostkit", ClientSecret: "secret",
		RedirectURL: "http://panel.example/api/auth/oidc/callback", Audience: "hostkit",
		FrontendURL: "http://panel.example", Scopes: []string{"openid", "email", "roles"},
	}, idp.Client())
	if err != nil {
		t.Fatal(err)
	}
	server := NewServer(store, Config{SessionTTL: time.Hour, CookieSecure: false, DisableAdminMFA: true, OIDC: client, WebAuthnOrigin: "http://panel.example"})
	ts := httptest.NewServer(server.Handler())
	t.Cleanup(ts.Close)
	httpClient := newTestClient(t)
	httpClient.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	start, err := httpClient.Get(ts.URL + "/api/auth/oidc/start")
	if err != nil {
		t.Fatal(err)
	}
	start.Body.Close()
	authURL, err := url.Parse(start.Header.Get("Location"))
	if err != nil {
		t.Fatal(err)
	}
	idp.nonce = authURL.Query().Get("nonce")
	idp.challenge = authURL.Query().Get("code_challenge")
	cb, err := httpClient.Get(ts.URL + "/api/auth/oidc/callback?code=ok&state=" + authURL.Query().Get("state"))
	if err != nil {
		t.Fatal(err)
	}
	cb.Body.Close()
	if !strings.Contains(cb.Header.Get("Location"), "sso_error=unlinked_account") {
		t.Fatalf("expected unlinked account, got %s", cb.Header.Get("Location"))
	}
}

func TestOIDCRequiresLocalMFA(t *testing.T) {
	db := mustOpenMigratedDB(t)
	store := sqlite.NewStore(db)
	hash, err := auth.HashPassword("secret-client1")
	if err != nil {
		t.Fatal(err)
	}
	user, err := store.Users().Create(t.Context(), repository.User{Username: "client1@example.test", Role: repository.RoleClient, PasswordHash: hash, Status: "active"})
	if err != nil {
		t.Fatal(err)
	}
	secret := "JBSWY3DPEHPK3PXP"
	if _, err := store.AuthFactors().Create(t.Context(), repository.AuthFactor{UserID: user.ID, Type: "totp", Secret: &secret, Enabled: true}); err != nil {
		t.Fatal(err)
	}
	idp := newAPITestIDP(t)
	client, err := oidc.New(oidc.Config{
		Enabled: true, Issuer: idp.URL, ClientID: "hostkit", ClientSecret: "secret",
		RedirectURL: "http://panel.example/api/auth/oidc/callback", Audience: "hostkit",
		FrontendURL: "http://panel.example",
	}, idp.Client())
	if err != nil {
		t.Fatal(err)
	}
	server := NewServer(store, Config{SessionTTL: time.Hour, CookieSecure: false, DisableAdminMFA: true, OIDC: client, WebAuthnOrigin: "http://panel.example"})
	ts := httptest.NewServer(server.Handler())
	t.Cleanup(ts.Close)
	httpClient := newTestClient(t)
	httpClient.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	start, err := httpClient.Get(ts.URL + "/api/auth/oidc/start")
	if err != nil {
		t.Fatal(err)
	}
	start.Body.Close()
	authURL, err := url.Parse(start.Header.Get("Location"))
	if err != nil {
		t.Fatal(err)
	}
	idp.nonce = authURL.Query().Get("nonce")
	idp.challenge = authURL.Query().Get("code_challenge")
	cb, err := httpClient.Get(ts.URL + "/api/auth/oidc/callback?code=ok&state=" + authURL.Query().Get("state"))
	if err != nil {
		t.Fatal(err)
	}
	cb.Body.Close()
	if !strings.Contains(cb.Header.Get("Location"), "sso_mfa=1") {
		t.Fatalf("expected MFA challenge redirect, got %s", cb.Header.Get("Location"))
	}
	me, err := httpClient.Get(ts.URL + "/api/me")
	if err != nil {
		t.Fatal(err)
	}
	me.Body.Close()
	if me.StatusCode == http.StatusOK {
		t.Fatal("OIDC must not create a fully authenticated session before local MFA")
	}
}

func TestOIDCCallbackRejectsMissingBrowserStateCookie(t *testing.T) {
	db := mustOpenMigratedDB(t)
	store := sqlite.NewStore(db)
	idp := newAPITestIDP(t)
	client, err := oidc.New(oidc.Config{
		Enabled: true, Issuer: idp.URL, ClientID: "hostkit", ClientSecret: "secret",
		RedirectURL: "http://panel.example/api/auth/oidc/callback", Audience: "hostkit",
		FrontendURL: "http://panel.example",
	}, idp.Client())
	if err != nil {
		t.Fatal(err)
	}
	server := NewServer(store, Config{SessionTTL: time.Hour, CookieSecure: false, DisableAdminMFA: true, OIDC: client, WebAuthnOrigin: "http://panel.example"})
	ts := httptest.NewServer(server.Handler())
	t.Cleanup(ts.Close)
	noFollow := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	start, err := noFollow.Get(ts.URL + "/api/auth/oidc/start")
	if err != nil {
		t.Fatal(err)
	}
	start.Body.Close()
	authURL, err := url.Parse(start.Header.Get("Location"))
	if err != nil {
		t.Fatal(err)
	}
	cb, err := noFollow.Get(ts.URL + "/api/auth/oidc/callback?code=ok&state=" + authURL.Query().Get("state"))
	if err != nil {
		t.Fatal(err)
	}
	cb.Body.Close()
	if !strings.Contains(cb.Header.Get("Location"), "sso_error=invalid_state") {
		t.Fatalf("expected browser-bound state rejection, got %s", cb.Header.Get("Location"))
	}
}

func TestPaidSignupDoesNotGrantSessionOrPlan(t *testing.T) {
	token := "setup-token-paid-1"
	server, ts := setupServer(t, token)
	client := newTestClient(t)
	_ = postJSON(t, client, ts.URL+"/api/setup/unlock", map[string]any{"token": token})
	_ = postJSON(t, client, ts.URL+"/api/setup/admin", map[string]any{"email": "owner@example.com", "password": "CorrectHorse1"})
	_ = postJSON(t, client, ts.URL+"/api/setup/integrations", map[string]any{"signup_enabled": true, "signup_allow_free": true, "signup_require_stripe": true})
	complete := postJSON(t, client, ts.URL+"/api/setup/complete", map[string]any{})
	if complete.StatusCode != http.StatusOK {
		t.Fatalf("complete: %d", complete.StatusCode)
	}
	plan, err := server.store.Plans().Save(t.Context(), repository.Plan{Name: "Paid", Slug: "paid", Active: true, PriceCents: 1500, Currency: "USD", Interval: "monthly", StripePriceID: "price_paid", Limits: repository.DefaultLimits()})
	if err != nil {
		t.Fatal(err)
	}
	signupClient := newTestClient(t)
	resp := postJSON(t, signupClient, ts.URL+"/api/signup", map[string]any{"name": "Paid User", "email": "paid@example.com", "password": "CorrectHorse1", "plan_id": plan.ID})
	if resp.StatusCode == http.StatusCreated {
		var body map[string]any
		decodeBody(t, resp, &body)
		if body["csrf_token"] != nil {
			t.Fatalf("paid signup granted a session: %#v", body)
		}
	} else if resp.StatusCode != http.StatusConflict && resp.StatusCode != http.StatusBadGateway {
		t.Fatalf("paid signup status=%d", resp.StatusCode)
	} else {
		resp.Body.Close()
	}
	me := get(t, signupClient, ts.URL+"/api/me")
	if me.StatusCode == http.StatusOK {
		t.Fatal("paid signup must not authenticate the customer before payment")
	}
}

func TestGatewayWebhookRequiresTimestampAndBoundInvoice(t *testing.T) {
	db := mustOpenMigratedDB(t)
	store := sqlite.NewStore(db)
	ctx := t.Context()
	tenant, err := store.Tenants().Create(ctx, repository.Tenant{ClientName: "gateway-bound", Status: "pending_payment"})
	if err != nil {
		t.Fatal(err)
	}
	plan, err := store.Plans().Save(ctx, repository.Plan{Name: "Launch", Slug: "launch-bound", Active: true, PriceCents: 1000, Currency: "USD", Interval: "monthly", Limits: repository.DefaultLimits()})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Users().Create(ctx, repository.User{Username: "bound@example.test", Role: repository.RoleClient, TenantID: &tenant.ID, PasswordHash: "unused", Status: "active"}); err != nil {
		t.Fatal(err)
	}
	if err := store.Billing().SaveStripeState(ctx, repository.StripeState{TenantID: tenant.ID, Provider: "payment_gateway", SubscriptionID: "inv-bound", CheckoutPlan: plan.ID, Status: "incomplete"}); err != nil {
		t.Fatal(err)
	}
	gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id": "inv-bound", "status": "paid", "currency": "USD", "total": "10.00",
			"metadata": map[string]any{"tenant_id": 999, "plan_id": 999},
		})
	}))
	t.Cleanup(gateway.Close)
	client, err := billing.NewGateway(billing.GatewayConfig{BaseURL: gateway.URL, APIKey: "test-key", WebhookSecret: "hook-secret", Grace: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	server := NewServer(store, Config{PaymentGateway: client, SessionTTL: time.Hour, CookieSecure: false, DisableAdminMFA: true})
	ts := httptest.NewServer(server.Handler())
	t.Cleanup(ts.Close)
	body := []byte(`{"event":"invoice.paid","invoice_id":"inv-bound","status":"paid","metadata":{"tenant_id":999,"plan_id":999}}`)
	if code := postGatewayWebhook(t, ts.URL, body, "hook-secret", false); code != http.StatusBadRequest {
		t.Fatalf("missing timestamp status=%d", code)
	}
	if code := postGatewayWebhook(t, ts.URL, body, "hook-secret", true); code != http.StatusNoContent {
		t.Fatalf("bound invoice webhook status=%d", code)
	}
	updated, err := store.Tenants().ByID(ctx, tenant.ID)
	if err != nil || updated.Status == "pending_payment" {
		t.Fatalf("tenant=%+v err=%v", updated, err)
	}
	assigned, err := store.Plans().ForTenant(ctx, tenant.ID)
	if err != nil || assigned.Plan.ID != plan.ID {
		t.Fatalf("plan=%+v err=%v", assigned, err)
	}
}

func TestSetupMFAVerifyRejectsForeignFactor(t *testing.T) {
	token := "setup-token-mfa-1"
	server, ts := setupServer(t, token)
	client := newTestClient(t)
	_ = postJSON(t, client, ts.URL+"/api/setup/unlock", map[string]any{"token": token})
	_ = postJSON(t, client, ts.URL+"/api/setup/admin", map[string]any{"email": "owner@example.com", "password": "CorrectHorse1"})
	other, err := server.store.Users().Create(t.Context(), repository.User{Username: "other@example.com", Role: repository.RoleClient, PasswordHash: "unused", Status: "active"})
	if err != nil {
		t.Fatal(err)
	}
	secret := "JBSWY3DPEHPK3PXP"
	factor, err := server.store.AuthFactors().Create(t.Context(), repository.AuthFactor{UserID: other.ID, Type: "totp", Secret: &secret, Enabled: false})
	if err != nil {
		t.Fatal(err)
	}
	resp := postJSON(t, client, ts.URL+"/api/setup/mfa/verify", map[string]any{"factor_id": factor.ID, "code": "123456"})
	if resp.StatusCode == http.StatusOK {
		t.Fatal("setup MFA verify accepted a factor owned by another user")
	}
}

func TestAdminCreatedTenantRequiresStrongPassword(t *testing.T) {
	if err := strongPassword("short"); err == nil {
		t.Fatal("expected weak password rejection")
	}
	if err := strongPassword("CorrectHorse1"); err != nil {
		t.Fatal(err)
	}
}
