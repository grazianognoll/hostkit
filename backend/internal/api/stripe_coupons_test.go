package api

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/emanuele/hostkit/backend/internal/apikeys"
	"github.com/emanuele/hostkit/backend/internal/billing"
	"github.com/emanuele/hostkit/backend/internal/storage/repository"
	stripe "github.com/stripe/stripe-go/v87"
)

func TestStripeCouponValidation(t *testing.T) {
	now := time.Now()
	for _, in := range []couponInput{
		{Duration: "once"},
		{Duration: "once", PercentOff: 101},
		{Duration: "once", PercentOff: 10, AmountOff: 1, Currency: "usd"},
		{Duration: "once", AmountOff: 10, Currency: "USD/"},
		{Duration: "forever", PercentOff: 10, Months: 1},
		{Duration: "repeating", PercentOff: 10},
		{Duration: "other", PercentOff: 10},
		{Duration: "once", PercentOff: 10, MaxRedemptions: -1},
		{Duration: "once", PercentOff: 10, ExpiresAt: now.Unix()},
	} {
		if _, err := couponParams(in, now); err == nil {
			t.Errorf("accepted %+v", in)
		}
	}
	p, err := couponParams(couponInput{Duration: "repeating", Months: 2, AmountOff: 100, Currency: "EUR", MaxRedemptions: 4, ExpiresAt: now.Add(time.Hour).Unix()}, now)
	if err != nil || *p.Currency != "eur" || *p.DurationInMonths != 2 || *p.AmountOff != 100 || *p.MaxRedemptions != 4 {
		t.Fatalf("params %+v %v", p, err)
	}
	for _, raw := range []string{"javascript:alert(1)", "https://invoice.stripe.com.evil.test/i/x", "https://invoice.stripe.com@evil.test/i/x", "http://invoice.stripe.com/i/x", "//invoice.stripe.com/i/x", "https://invoice.stripe.com:444/i/x"} {
		if invoiceLink(raw) != "" {
			t.Errorf("accepted invoice link %s", raw)
		}
	}
}

func TestStripeAdminOffers(t *testing.T) {
	f := setupAPIKeyTest(t, false)
	ctx := t.Context()
	tenant := *f.user.TenantID
	plan, err := f.store.Plans().Save(ctx, repository.Plan{Name: "Coupon plan", Slug: "coupon-plan", Active: true, PriceCents: 1200, Currency: "USD", Interval: "monthly", Limits: repository.DefaultLimits(), StripePriceID: "price_One"})
	if err != nil {
		t.Fatal(err)
	}
	state := repository.StripeState{TenantID: tenant, Provider: "stripe", CustomerID: "cus_Owned", SubscriptionID: "sub_Owned"}
	if err := f.store.Billing().SaveStripeState(ctx, state); err != nil {
		t.Fatal(err)
	}
	var foreignProduct, foreignSubscription atomic.Bool
	var createCalls, updateCalls atomic.Int64
	keys := make(chan string, 2)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.Method + " " + r.URL.Path {
		case "GET /v1/coupons":
			io.WriteString(w, `{"data":[{"id":"Launch","percent_off":12.5,"duration":"once","valid":true}],"has_more":false}`)
		case "GET /v1/prices/price_One":
			io.WriteString(w, `{"id":"price_One","active":true,"product":"prod_One"}`)
		case "GET /v1/prices":
			if r.URL.Query().Get("product") != "prod_One" {
				t.Errorf("price query: %s", r.URL)
			}
			if foreignProduct.Load() {
				io.WriteString(w, `{"data":[{"id":"price_One"},{"id":"price_Unselected"}]}`)
			} else {
				io.WriteString(w, `{"data":[{"id":"price_One"}]}`)
			}
		case "POST /v1/coupons":
			createCalls.Add(1)
			keys <- r.Header.Get("Idempotency-Key")
			if err := r.ParseForm(); err != nil || r.Form.Get("percent_off") != "12.5000" || r.Form.Get("applies_to[products][0]") != "prod_One" {
				t.Errorf("coupon request %s %v", r.Form, err)
			}
			io.WriteString(w, `{"id":"Launch","valid":true}`)
		case "GET /v1/coupons/Launch":
			io.WriteString(w, `{"id":"Launch","valid":true,"percent_off":12.5}`)

		case "DELETE /v1/coupons/Launch":
			io.WriteString(w, `{"id":"Launch","deleted":true}`)
		case "POST /v1/promotion_codes":
			if err := r.ParseForm(); err != nil || r.Form.Get("promotion[coupon]") != "Launch" ||
				r.Form.Get("promotion[type]") != "coupon" || r.Form.Get("code") != "LAUNCH-10" || r.Header.Get("Idempotency-Key") == "" {
				t.Errorf("promotion request %v %v", r.Form, err)
			}
			io.WriteString(w, `{"id":"promo_Launch","code":"LAUNCH-10","active":true}`)
		case "GET /v1/promotion_codes":
			io.WriteString(w, `{"data":[{"id":"promo_Launch","code":"LAUNCH-10","active":true}],"has_more":false}`)
		case "POST /v1/promotion_codes/promo_Launch":
			if err := r.ParseForm(); err != nil || r.Form.Get("active") != "false" || r.Header.Get("Idempotency-Key") == "" {
				t.Errorf("archive promotion %v %v", r.Form, err)
			}
			io.WriteString(w, `{"id":"promo_Launch","active":false}`)
		case "GET /v1/subscriptions/sub_Owned":
			customer := "cus_Owned"
			if foreignSubscription.Load() {
				customer = "cus_Foreign"
			}
			if r.URL.Query().Get("expand[0]") != "discounts.source.coupon" {
				t.Errorf("missing discount expansion: %s", r.URL)
			}
			fmt.Fprintf(w, `{"id":"sub_Owned","customer":%q,"status":"active","discounts":[{"id":"di_Old","source":{"type":"coupon","coupon":{"id":"Old","name":"Previous","percent_off":5}}}]}`, customer)
		case "POST /v1/subscriptions/sub_Owned":
			updateCalls.Add(1)
			if err := r.ParseForm(); err != nil || r.Form.Get("discounts[0][discount]") != "di_Old" ||
				r.Form.Get("discounts[1][coupon]") != "Launch" || r.Header.Get("Idempotency-Key") == "" {
				t.Errorf("apply coupon %v %v", r.Form, err)
			}
			io.WriteString(w, `{"id":"sub_Owned"}`)
		case "GET /v1/customers/cus_Owned/tax_ids":
			io.WriteString(w, `{"data":[{"id":"txi_Owned","customer":"cus_Owned","type":"eu_vat","value":"DE123456789","verification":{"status":"verified"}}]}`)
		default:
			t.Errorf("unexpected Stripe request %s %s", r.Method, r.URL)
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(upstream.Close)
	api := stripe.GetBackendWithConfig(stripe.APIBackend, &stripe.BackendConfig{URL: stripe.String(upstream.URL), HTTPClient: upstream.Client(), MaxNetworkRetries: stripe.Int64(0)})
	cfg := Config{APIKeys: f.cfg, WebAuthnOrigin: mcpOrigin, Stripe: &billing.Stripe{Client: stripe.NewClient("sk_test_example", stripe.WithBackends(&stripe.Backends{API: api}))}}
	f.handler = NewServer(f.store, cfg).Handler()
	_, read := f.issue(t, f.admin, f.adminSession, []string{apikeys.AdminRead}, 300, nil)
	_, write := f.issue(t, f.admin, f.adminSession, []string{apikeys.AdminWrite}, 300, nil)
	_, client := f.issue(t, f.user, f.session, []string{apikeys.BillingRead}, 300, nil)
	const coupons = "/api/v1/admin/billing/coupons"
	const promotions = "/api/v1/admin/billing/promotion-codes"
	request := func(method, path, token, body, idempotency string, status int, want string) {
		t.Helper()
		w := v1TestCall(f, method, strings.TrimPrefix(path, v1Base), token, body, idempotency)
		if w.Code != status || !strings.Contains(w.Body.String(), want) {
			t.Fatalf("%s %s: %d %s", method, path, w.Code, w.Body.String())
		}
	}
	preflight := httptest.NewRequest(http.MethodOptions, "/api/admin/billing/coupons", nil)
	preflight.Header.Set("Origin", mcpOrigin)
	preflight.Header.Set("Access-Control-Request-Method", POST)
	preflight.Header.Set("Access-Control-Request-Headers", "content-type,idempotency-key,x-csrf-token")
	options := httptest.NewRecorder()
	f.handler.ServeHTTP(options, preflight)
	if options.Code != http.StatusNoContent || !strings.Contains(options.Header().Get("Access-Control-Allow-Headers"), "Idempotency-Key") {
		t.Fatalf("checkout offers preflight: %d %v", options.Code, options.Header())
	}

	create := fmt.Sprintf(`{"duration":"once","percent_off":12.5,"plan_ids":["%d"]}`, plan.ID)
	request(GET, coupons, read, "", "", 200, "Launch")
	request(GET, coupons, client, "", "", 403, "")
	request(GET, "/api/v1/billing/invoices", read, "", "", 403, "")
	request(POST, coupons, read, create, "", 403, "scope_forbidden")
	request(POST, coupons, write, `{"percent_off":150,"duration":"once"}`, "", 400, "validation_failed")
	foreignProduct.Store(true)
	request(POST, coupons, write, create, "", 409, "")
	foreignProduct.Store(false)
	for range 2 {
		request(POST, coupons, write, create, "stable-coupon-request", 200, "Launch")
	}
	a, b := <-keys, <-keys
	if a == "" || a != b || createCalls.Load() != 2 {
		t.Fatal("Stripe idempotency key changed across retries")
	}
	request(POST, coupons+"/archive", write, `{"id":"Launch"}`, "", 400, "confirmation_required")
	request(POST, coupons+"/archive", write, `{"id":"Launch","confirm":true}`, "archive-offer", 200, "archived")
	request(POST, promotions, write, `{"coupon_id":"../Launch","code":"unsafe"}`, "", 400, "")
	request(POST, promotions, write, `{"coupon_id":"Launch","code":"LAUNCH-10"}`, "promo-create", 200, "LAUNCH-10")
	request(GET, promotions, read, "", "", 200, "promo_Launch")
	request(POST, promotions+"/archive", write, `{"id":"promo_Launch","confirm":true}`, "promo-archive", 200, "archived")
	path := fmt.Sprintf("/api/v1/admin/tenants/%d/billing/apply-coupon", tenant)
	request(POST, path, write, `{"coupon_id":"Launch"}`, "", 400, "confirmation_required")
	foreignSubscription.Store(true)
	request(POST, path, write, `{"coupon_id":"Launch","confirm":true}`, "apply-offer", 409, "")
	if updateCalls.Load() != 0 {
		t.Fatal("attempted to write a foreign subscription")
	}
	foreignSubscription.Store(false)
	request(POST, path, write, `{"coupon_id":"Launch","confirm":true}`, "apply-offer", 200, "sub_Owned")
	if updateCalls.Load() != 1 {
		t.Fatal("missing coupon apply")
	}

	details := httptest.NewRequest(GET, "/api/me/billing/details", nil)
	details.AddCookie(&http.Cookie{Name: sessionCookieName, Value: f.session.TokenID})
	w := httptest.NewRecorder()
	f.handler.ServeHTTP(w, details)
	if w.Code != 200 || !strings.Contains(w.Body.String(), "DE123456789") || !strings.Contains(w.Body.String(), "Previous") {
		t.Fatalf("details: %d %s", w.Code, w.Body.String())
	}
	audit, err := f.store.AuditLogs().ListRecent(ctx, 100)
	if err != nil {
		t.Fatal(err)
	}
	for _, action := range []string{"billing.coupon.created", "billing.coupon.archived", "billing.promotion_code.created", "billing.promotion_code.archived", "billing.coupon.applied"} {
		found := false
		for _, entry := range audit {
			found = found || (entry.Action == action && entry.Result == "success" && entry.ActorID == f.admin.ID)
		}
		if !found {
			t.Errorf("missing audit %s", action)
		}
	}

	cfg.Stripe = nil
	f.handler = NewServer(f.store, cfg).Handler()
	request(GET, "/api/v1/billing/invoices", client, "", "", 404, "not_found")
	request(GET, coupons, read, "", "", 404, "not_found")
	request(POST, coupons, write, create, "", 404, "not_found")
}
