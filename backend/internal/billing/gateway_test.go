package billing

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestGatewayWebhookSignature(t *testing.T) {
	secret := "gateway-secret"
	body := []byte(`{"event":"invoice.paid","invoice_id":"inv-1","status":"paid"}`)
	now := time.Unix(1_700_000_000, 0)
	sig, ts := signGateway(secret, body, now)
	if err := VerifyGatewaySignature(body, sig, ts, secret, now); err != nil {
		t.Fatal(err)
	}
	if err := VerifyGatewaySignature(body, "sha256=00", ts, secret, now); err == nil {
		t.Fatal("expected tampered signature to fail")
	}
	if err := VerifyGatewaySignature([]byte(`{"event":"invoice.paid"}`), sig, ts, secret, now); err == nil {
		t.Fatal("expected tampered body to fail")
	}
	if err := VerifyGatewaySignature(body, sig, ts, secret, now.Add(6*time.Minute)); err == nil {
		t.Fatal("expected expired timestamp to fail")
	}
}

func TestGatewayStatusMapping(t *testing.T) {
	cases := map[string]string{
		"paid": "active", "active": "active", "trialing": "trialing",
		"overdue": "past_due", "past_due": "past_due", "pending": "incomplete",
		"cancelled": "canceled", "canceled": "canceled", "refunded": "canceled",
		"unpaid": "unpaid", "paused": "paused", "draft": "incomplete",
	}
	for in, want := range cases {
		if got := MapGatewayStatus(in); got != want {
			t.Fatalf("%s -> %s, want %s", in, got, want)
		}
	}
	if MapGatewayEvent("invoice.paid", "pending") != "active" {
		t.Fatal("invoice.paid should activate")
	}
	if MapGatewayEvent("invoice.overdue", "paid") != "past_due" {
		t.Fatal("invoice.overdue should enter grace")
	}
	if MapGatewayEvent("invoice.cancelled", "paid") != "canceled" {
		t.Fatal("invoice.cancelled should cancel")
	}
	if MapGatewayEvent("invoice.refunded", "paid") != "canceled" {
		t.Fatal("invoice.refunded should cancel")
	}
}

func TestGatewayCheckoutAndInvoiceLookup(t *testing.T) {
	var created map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer nxpay_test_key" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/invoices":
			body, _ := io.ReadAll(r.Body)
			_ = json.Unmarshal(body, &created)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id": "inv-1", "short_code": "INV-TEST01", "status": "pending",
				"payment_url": serverURL(r) + "/invoice/INV-TEST01", "currency": "USD", "total": "10.00",
			})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/invoices/inv-1":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id": "inv-1", "short_code": "INV-TEST01", "status": "paid",
				"payment_url": serverURL(r) + "/invoice/INV-TEST01", "currency": "USD", "total": "10.00",
			})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/invoices":
			_ = json.NewEncoder(w).Encode(map[string]any{"items": []map[string]any{{
				"id": "inv-1", "short_code": "INV-TEST01", "status": "paid",
				"payment_url": serverURL(r) + "/invoice/INV-TEST01", "currency": "USD", "total": "10.00",
				"metadata": map[string]any{"tenant_id": 7},
			}}})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)
	gw, err := NewGateway(GatewayConfig{BaseURL: server.URL, APIKey: "nxpay_test_key", WebhookSecret: "secret", SuccessURL: server.URL + "/billing"})
	if err != nil {
		t.Fatal(err)
	}
	invoice, err := gw.Checkout(t.Context(), CheckoutRequest{
		TenantID: 7, PlanID: 3, PlanName: "Launch", AmountCents: 1000, Currency: "USD",
		CustomerEmail: "client@example.test", CustomerName: "client", IdempotencyKey: "chk-1",
	})
	if err != nil {
		t.Fatal(err)
	}
	if invoice.PaymentURL == "" || created["status"] != "pending" {
		t.Fatalf("invoice=%+v created=%v", invoice, created)
	}
	got, err := gw.Invoice(t.Context(), "inv-1")
	if err != nil || got.Status != "paid" {
		t.Fatalf("lookup=%+v err=%v", got, err)
	}
	list, err := gw.Invoices(t.Context(), 7)
	if err != nil || len(list) != 1 || list[0].ID != "inv-1" {
		t.Fatalf("list=%+v err=%v", list, err)
	}
}

func TestGatewayConfigAndErrors(t *testing.T) {
	if _, err := NewGateway(GatewayConfig{}); err == nil {
		t.Fatal("expected missing gateway configuration to fail")
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "nope", http.StatusBadGateway)
	}))
	t.Cleanup(server.Close)
	gw, err := NewGateway(GatewayConfig{BaseURL: server.URL, APIKey: "key", WebhookSecret: "secret"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := gw.Checkout(t.Context(), CheckoutRequest{TenantID: 1, PlanID: 1, AmountCents: 100, Currency: "USD"}); err == nil {
		t.Fatal("expected upstream error")
	}
}

func signGateway(secret string, body []byte, now time.Time) (string, string) {
	ts := strconv.FormatInt(now.Unix(), 10)
	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = mac.Write([]byte(ts + "." + string(body)))
	return "sha256=" + hex.EncodeToString(mac.Sum(nil)), ts
}

func serverURL(r *http.Request) string {
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	}
	return scheme + "://" + r.Host
}

func TestGatewaySignatureRejectsBodyOnlyFallback(t *testing.T) {
	secret := "gateway-secret"
	body := []byte(`{"event":"invoice.paid"}`)
	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = mac.Write(body)
	sig := "sha256=" + hex.EncodeToString(mac.Sum(nil))
	if err := VerifyGatewaySignature(body, sig, "", secret, time.Now()); err == nil {
		t.Fatal("expected missing timestamp to fail")
	}
	if strings.Contains(sig, " ") {
		t.Fatal("signature format")
	}
}
