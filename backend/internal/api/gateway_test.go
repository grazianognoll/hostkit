package api

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"

	"github.com/emanuele/hostkit/backend/internal/billing"
	"github.com/emanuele/hostkit/backend/internal/storage/repository"
	"github.com/emanuele/hostkit/backend/internal/storage/sqlite"
)

func TestPaymentGatewayCheckoutWebhookAndIdempotency(t *testing.T) {
	db := mustOpenMigratedDB(t)
	store := sqlite.NewStore(db)
	ctx := t.Context()
	tenant, err := store.Tenants().Create(ctx, repository.Tenant{ClientName: "gateway-owned", Status: "active"})
	if err != nil {
		t.Fatal(err)
	}
	user, err := store.Users().Create(ctx, repository.User{Username: "gw-client", Role: repository.RoleClient, TenantID: &tenant.ID, PasswordHash: "unused", Status: "active"})
	if err != nil {
		t.Fatal(err)
	}
	session, err := store.Sessions().Create(ctx, repository.Session{UserID: user.ID, TokenID: "gw-session", CSRFToken: "csrf-gw", ExpiresAt: time.Now().Add(time.Hour), ExpectedPasswordHash: "unused"})
	if err != nil {
		t.Fatal(err)
	}
	plan, err := store.Plans().Save(ctx, repository.Plan{Name: "Launch", Slug: "launch", Active: true, PriceCents: 1000, Currency: "USD", Interval: "monthly", Limits: repository.DefaultLimits()})
	if err != nil {
		t.Fatal(err)
	}

	var invoices int
	gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer test-key" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/invoices":
			invoices++
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id": "inv-1", "short_code": "INV-TEST01", "status": "pending",
				"payment_url": "http://pay.example/invoice/INV-TEST01", "currency": "USD", "total": "10.00",
				"metadata": map[string]any{"tenant_id": tenant.ID, "plan_id": plan.ID},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/invoices/inv-1":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id": "inv-1", "status": "paid", "currency": "USD", "total": "10.00",
				"metadata": map[string]any{"tenant_id": tenant.ID, "plan_id": plan.ID},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/invoices":
			_ = json.NewEncoder(w).Encode(map[string]any{"items": []map[string]any{{
				"id": "inv-1", "short_code": "INV-TEST01", "status": "paid", "currency": "USD", "total": "10.00",
				"payment_url": "http://pay.example/invoice/INV-TEST01", "metadata": map[string]any{"tenant_id": tenant.ID},
			}}})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(gateway.Close)
	client, err := billing.NewGateway(billing.GatewayConfig{BaseURL: gateway.URL, APIKey: "test-key", WebhookSecret: "hook-secret", Grace: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	server := NewServer(store, Config{PaymentGateway: client, SessionTTL: time.Hour, CookieSecure: false, DisableAdminMFA: true})
	ts := httptest.NewServer(server.Handler())
	t.Cleanup(ts.Close)

	req, _ := http.NewRequest(http.MethodGet, ts.URL+"/api/me/billing", nil)
	req.AddCookie(&http.Cookie{Name: "hostkit_session", Value: session.TokenID})
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	var billingPage map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&billingPage)
	resp.Body.Close()
	if billingPage["payment_gateway_enabled"] != true || billingPage["stripe_enabled"] != false {
		t.Fatalf("billing page=%v", billingPage)
	}

	checkout, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/me/billing/checkout", bytes.NewReader([]byte(`{"plan_id":`+strconv.FormatInt(plan.ID, 10)+`}`)))
	checkout.Header.Set("Content-Type", "application/json")
	checkout.Header.Set("X-CSRF-Token", session.CSRFToken)
	checkout.AddCookie(&http.Cookie{Name: "hostkit_session", Value: session.TokenID})
	checkoutResp, err := http.DefaultClient.Do(checkout)
	if err != nil {
		t.Fatal(err)
	}
	var dest map[string]string
	_ = json.NewDecoder(checkoutResp.Body).Decode(&dest)
	checkoutResp.Body.Close()
	if checkoutResp.StatusCode != http.StatusOK || dest["url"] == "" || invoices != 1 {
		t.Fatalf("checkout status=%d dest=%v invoices=%d", checkoutResp.StatusCode, dest, invoices)
	}

	body := []byte(`{"event":"invoice.paid","invoice_id":"inv-1","status":"paid","timestamp":"2026-12-23T00:00:00Z","metadata":{"tenant_id":` + strconv.FormatInt(tenant.ID, 10) + `,"plan_id":` + strconv.FormatInt(plan.ID, 10) + `}}`)
	if code := postGatewayWebhook(t, ts.URL, body, "hook-secret", true); code != http.StatusNoContent {
		t.Fatalf("webhook status=%d", code)
	}
	if code := postGatewayWebhook(t, ts.URL, body, "hook-secret", true); code != http.StatusNoContent {
		t.Fatalf("duplicate webhook status=%d", code)
	}
	if code := postGatewayWebhook(t, ts.URL, body, "wrong-secret", true); code != http.StatusBadRequest {
		t.Fatalf("bad signature status=%d", code)
	}
	state, err := store.Billing().StripeState(ctx, tenant.ID)
	if err != nil || state.Provider != "payment_gateway" || state.Status != "active" {
		t.Fatalf("state=%+v err=%v", state, err)
	}
	assigned, err := store.Plans().ForTenant(ctx, tenant.ID)
	if err != nil || assigned.Plan.ID != plan.ID {
		t.Fatalf("plan=%+v err=%v", assigned, err)
	}

	overdue := []byte(`{"event":"invoice.overdue","invoice_id":"inv-1","status":"overdue","timestamp":"2026-12-24T00:00:00Z","metadata":{"tenant_id":` + strconv.FormatInt(tenant.ID, 10) + `}}`)
	if code := postGatewayWebhook(t, ts.URL, overdue, "hook-secret", true); code != http.StatusNoContent {
		t.Fatalf("overdue status=%d", code)
	}
	state, err = store.Billing().StripeState(ctx, tenant.ID)
	if err != nil || state.Status != "past_due" || state.GraceUntil == 0 {
		t.Fatalf("overdue state=%+v err=%v", state, err)
	}
}

func TestPaymentGatewayDisabledByDefault(t *testing.T) {
	db := mustOpenMigratedDB(t)
	server := NewServer(sqlite.NewStore(db), Config{SessionTTL: time.Hour, CookieSecure: false})
	ts := httptest.NewServer(server.Handler())
	t.Cleanup(ts.Close)
	resp, err := http.Post(ts.URL+"/api/billing/payment-gateway/webhook", "application/json", bytes.NewReader([]byte(`{}`)))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("disabled webhook status=%d", resp.StatusCode)
	}
}

func postGatewayWebhook(t *testing.T, base string, body []byte, secret string, withTimestamp bool) int {
	t.Helper()
	now := time.Now()
	ts := strconv.FormatInt(now.Unix(), 10)
	mac := hmac.New(sha256.New, []byte(secret))
	if withTimestamp {
		_, _ = mac.Write([]byte(ts + "." + string(body)))
	} else {
		_, _ = mac.Write(body)
	}
	req, _ := http.NewRequest(http.MethodPost, base+"/api/billing/payment-gateway/webhook", bytes.NewReader(body))
	req.Header.Set("X-Neonix-Signature", "sha256="+hex.EncodeToString(mac.Sum(nil)))
	if withTimestamp {
		req.Header.Set("X-Neonix-Timestamp", ts)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	return resp.StatusCode
}
