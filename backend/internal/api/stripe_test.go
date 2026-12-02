package api

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/emanuele/hostkit/backend/internal/agentclient"
	"github.com/emanuele/hostkit/backend/internal/agenttest"
	"github.com/emanuele/hostkit/backend/internal/apikeys"
	"github.com/emanuele/hostkit/backend/internal/billing"
	"github.com/emanuele/hostkit/backend/internal/jobs"
	"github.com/emanuele/hostkit/backend/internal/notify"
	"github.com/emanuele/hostkit/backend/internal/storage/postgres"
	"github.com/emanuele/hostkit/backend/internal/storage/repository"
	"github.com/emanuele/hostkit/backend/internal/storage/sqlite"
	"github.com/emanuele/hostkit/backend/internal/storage/sqlite/migrator"
	stripe "github.com/stripe/stripe-go/v87"
	"github.com/stripe/stripe-go/v87/webhook"
)

const testStripeSecret = "webhook-secret-for-local-tests"

func TestStripeWebhookSignature(t *testing.T) {
	now := time.Now()
	payload := []byte(`{"id":"evt_test","object":"event","type":"invoice.paid","data":{"object":{}}}`)
	for _, tc := range []struct {
		name     string
		offset   time.Duration
		tampered bool
		valid    bool
	}{
		{"valid", 0, false, true},
		{"tampered", 0, true, false},
		{"expired", -6 * time.Minute, false, false},
		{"future", 6 * time.Minute, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			signed := webhook.GenerateTestSignedPayload(&webhook.UnsignedPayload{Payload: payload, Secret: testStripeSecret, Timestamp: now.Add(tc.offset)})
			body := payload
			if tc.tampered {
				body = []byte(strings.ReplaceAll(string(payload), "invoice.paid", "invoice.payment_failed"))
			}
			event, err := verifyStripeEvent(body, signed.Header, testStripeSecret, now)
			if (err == nil) != tc.valid || (tc.valid && event.ID != "evt_test") {
				t.Fatalf("event=%s error=%v", event.ID, err)
			}
		})
	}
}

func TestStripeCheckoutAndLifecycle(t *testing.T) {
	t.Run("SQLite", func(t *testing.T) {
		db := mustOpenTestDB(t)
		db.SetMaxOpenConns(1)
		if err := migrator.Apply(db, os.DirFS(filepath.Join("..", "..", "migrations")), false); err != nil {
			t.Fatal(err)
		}
		testStripeCheckoutAndLifecycle(t, db, sqlite.NewStore(db))
	})
	t.Run("PostgreSQL", func(t *testing.T) {
		dsn := os.Getenv("HOSTKIT_TEST_PG_DSN")
		if dsn == "" {
			t.Skip("requires disposable PostgreSQL")
		}
		admin, err := sql.Open("postgres", dsn)
		if err != nil {
			t.Fatal(err)
		}
		defer admin.Close()
		execSQL(t, admin, "CREATE SCHEMA hostkit_stripe_test")
		defer admin.Exec("DROP SCHEMA hostkit_stripe_test CASCADE")
		u, err := url.Parse(dsn)
		if err != nil {
			t.Fatal(err)
		}
		q := u.Query()
		q.Set("search_path", "hostkit_stripe_test")
		u.RawQuery = q.Encode()
		db, err := sql.Open("postgres", u.String())
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		db.SetMaxOpenConns(1)
		if err := migrator.Apply(db, os.DirFS(filepath.Join("..", "..", "migrations-pg")), true); err != nil {
			t.Fatal(err)
		}
		testStripeCheckoutAndLifecycle(t, db, postgres.NewStore(db))
	})
}

func testStripeCheckoutAndLifecycle(t *testing.T, db *sql.DB, store repository.Store) {
	ctx := t.Context()
	createTenant := func(name string) repository.Tenant {
		t.Helper()
		tenant, err := store.Tenants().Create(ctx, repository.Tenant{ClientName: name, Status: "active"})
		if err != nil {
			t.Fatal(err)
		}
		return tenant
	}
	owned, foreign := createTenant("stripe-owned"), createTenant("stripe-foreign")
	sessions := make(map[string]repository.Session)
	for _, input := range []struct {
		name string
		id   *int64
		role repository.Role
	}{{"owned", &owned.ID, repository.RoleClient}, {"foreign", &foreign.ID, repository.RoleClient}, {"admin", nil, repository.RoleAdmin}} {
		user, err := store.Users().Create(ctx, repository.User{Username: input.name, Role: input.role, TenantID: input.id, PasswordHash: "unused", Status: "active"})
		if err != nil {
			t.Fatal(err)
		}
		session, err := store.Sessions().Create(ctx, repository.Session{UserID: user.ID, TokenID: input.name, CSRFToken: "csrf-" + input.name, ExpiresAt: time.Now().Add(time.Hour)})
		if err != nil {
			t.Fatal(err)
		}
		sessions[input.name] = session
	}
	makePlan := func(name, price string) repository.Plan {
		t.Helper()
		plan, err := store.Plans().Save(ctx, repository.Plan{Name: name, Slug: name, Active: true, PriceCents: 1000, Currency: "USD", Interval: "monthly", Limits: repository.DefaultLimits(), StripePriceID: price})
		if err != nil {
			t.Fatal(err)
		}
		return plan
	}
	basic := makePlan("basic", "price_Basic")
	plus := makePlan("plus", "price_Plus")
	unlinked := makePlan("new", "")

	// Each API call is synchronous from the test's point of view. Use a channel
	// to make the fake's observations explicit across its HTTP goroutines.
	requests := make(chan string, 32)
	stripeReply := make(chan string, 1)
	var invoiceAttempt atomic.Int64
	var invoicePaid atomic.Bool
	var invoiceFetches atomic.Int64
	fake := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/customers":
			if r.Method != http.MethodPost || !strings.HasPrefix(r.Header.Get("Idempotency-Key"), "hostkit-customer-") {
				t.Errorf("invalid customer creation %s", r.Method)
			}
			requests <- "customer"
			_, _ = io.WriteString(w, `{"id":"cus_Owned"}`)
		case "/v1/checkout/sessions":
			if err := r.ParseForm(); err != nil || r.Method != http.MethodPost || r.Form.Get("customer") != "cus_Owned" ||
				r.Form.Get("mode") != "subscription" || r.Form.Get("line_items[0][price]") != "price_Basic" ||
				r.Form.Get("success_url") != "https://panel.example/billing" || r.Form.Get("automatic_tax[enabled]") != "true" ||
				r.Form.Get("allow_promotion_codes") != "true" || r.Form.Get("tax_id_collection[enabled]") != "true" ||
				r.Form.Get("billing_address_collection") != "required" || r.Form.Get("customer_update[address]") != "auto" ||
				r.Form.Get("customer_update[name]") != "auto" {
				t.Errorf("invalid checkout %v %v", r.Form, err)
			}
			key := r.Form.Get("subscription_data[metadata][hostkit_checkout]")
			if key == "" || r.Header.Get("Idempotency-Key") != "hostkit-checkout-"+key {
				t.Error("checkout lacked its durable idempotency key")
			}
			requests <- key
			_, _ = io.WriteString(w, `{"id":"cs_test","url":"https://checkout.stripe.com/c/pay/fake"}`)
		case "/v1/billing_portal/sessions":
			if err := r.ParseForm(); err != nil || r.Form.Get("customer") != "cus_Owned" || r.Header.Get("Idempotency-Key") == "" {
				t.Errorf("portal customer or idempotency key is invalid: %v", r.Form)
			}
			requests <- "portal"
			_, _ = io.WriteString(w, `{"url":"https://billing.stripe.com/p/session/fake"}`)
		case "/v1/invoices/in_Owned":
			invoiceFetches.Add(1)
			status := "open"
			if invoicePaid.Load() {
				status = "paid"
			}
			fmt.Fprintf(w, `{"id":"in_Owned","customer":"cus_Owned","status":%q,"attempt_count":%d,"number":"HK-100","created":1700000000,"subtotal":1000,"total":1050,"currency":"usd","total_taxes":[{"amount":100}],"total_discount_amounts":[{"amount":50}],"hosted_invoice_url":"https://invoice.stripe.com/i/test_link","invoice_pdf":"https://pay.stripe.com/invoice/test/pdf"}`, status, invoiceAttempt.Load())
		case "/v1/invoices":
			if r.URL.Query().Get("customer") != "cus_Owned" || r.URL.Query().Get("limit") != "100" {
				t.Errorf("invalid resync URL %s", r.URL)
			}
			switch r.URL.Query().Get("starting_after") {
			case "":
				io.WriteString(w, `{"has_more":true,"data":[{"id":"in_Owned","customer":"cus_Owned","status":"paid","number":"HK-100","created":1700000000,"currency":"usd"}]}`)
			case "in_Owned":
				io.WriteString(w, `{"has_more":false,"data":[{"id":"in_Older","customer":"cus_Owned","status":"void","number":"HK-099","created":1690000000,"currency":"usd"}]}`)
			default:
				t.Errorf("unexpected invoice page %s", r.URL)
			}
		case "/v1/subscriptions/sub_Owned":
			requests <- "subscription"
			select {
			case response := <-stripeReply:
				_, _ = io.WriteString(w, response)
			default:
				t.Error("unexpected subscription retrieval")
				http.Error(w, "unexpected", http.StatusBadRequest)
			}
		case "/v1/products":
			if err := r.ParseForm(); err != nil || r.Form.Get("name") != "new" ||
				r.Form.Get("default_price_data[unit_amount]") != "1000" || r.Form.Get("default_price_data[recurring][interval]") != "month" ||
				r.Form.Get("id") != r.Header.Get("Idempotency-Key") {
				t.Errorf("invalid Stripe product sync: %v", r.Form)
			}
			requests <- "product"
			_, _ = io.WriteString(w, `{"default_price":"price_New"}`)
		case "/v1/prices/price_New":
			requests <- "price"
			_, _ = io.WriteString(w, `{"id":"price_New","active":true,"unit_amount":1000,"currency":"usd","billing_scheme":"per_unit","recurring":{"interval":"month","interval_count":1,"usage_type":"licensed"}}`)
		default:
			t.Error("unexpected Stripe request", r.Method, r.URL.Path)
			http.Error(w, "unexpected", http.StatusBadRequest)
		}
	}))
	t.Cleanup(fake.Close)
	stripeBackend := stripe.GetBackendWithConfig(stripe.APIBackend, &stripe.BackendConfig{
		URL: stripe.String(fake.URL), HTTPClient: fake.Client(), MaxNetworkRetries: stripe.Int64(0),
	})
	config := &billing.Stripe{
		Client:       stripe.NewClient("stripe-sdk-test-placeholder", stripe.WithBackends(&stripe.Backends{API: stripeBackend})),
		StripeConfig: billing.StripeConfig{AutomaticTax: true, AllowPromotionCodes: true, WebhookSecret: testStripeSecret, SuccessURL: "https://panel.example/billing", CancelURL: "https://panel.example/billing", Grace: 7 * 24 * time.Hour},
	}
	notifications, _ := configureTestNotifications(t, keyFixture{store: store}, true)
	updateTestContact(t, keyFixture{store: store}, sessions["owned"].UserID, "owner@example.test")
	updateTestContact(t, keyFixture{store: store}, sessions["foreign"].UserID, "foreign@example.test")
	s := NewServer(store, Config{Stripe: config, DisableAdminMFA: true, Notifications: notifications})
	h := s.Handler()
	nextRequest := func(want string) {
		t.Helper()
		select {
		case got := <-requests:
			if got != want {
				t.Fatalf("stripe request %q, want %q", got, want)
			}
		default:
			t.Fatalf("missing Stripe request %q", want)
		}
	}
	call := func(who, method, path, body string, code int) string {
		t.Helper()
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		if session, ok := sessions[who]; ok {
			r.AddCookie(&http.Cookie{Name: sessionCookieName, Value: session.TokenID})
			r.Header.Set(csrfHeaderName, session.CSRFToken)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != code {
			t.Fatalf("%s %s as %s = %d, want %d (%s)", method, path, who, w.Code, code, w.Body)
		}
		return w.Body.String()
	}
	state := func(tenantID int64) repository.StripeState {
		t.Helper()
		b, err := store.Billing().StripeState(ctx, tenantID)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	availablePlan := fmt.Sprintf(`{"plan_id":%d}`, basic.ID)
	checkout := "/api/me/billing/checkout"
	portal := "/api/me/billing/portal"
	syncPath := fmt.Sprintf("/api/admin/plans/%d/stripe-sync", unlinked.ID)
	call("owned", http.MethodPost, syncPath, "", http.StatusForbidden)
	call("admin", http.MethodPost, syncPath, "", http.StatusOK)
	nextRequest("product")
	nextRequest("price")
	call("admin", http.MethodPost, syncPath, "", http.StatusOK)
	call("owned", http.MethodPost, checkout, fmt.Sprintf(`{"plan_id":%d,"tenant_id":%d}`, basic.ID, foreign.ID), http.StatusBadRequest)
	call("admin", http.MethodPost, checkout, availablePlan, http.StatusForbidden)
	call("foreign", http.MethodPost, portal, "", http.StatusConflict)
	if response := call("owned", http.MethodPost, checkout, availablePlan, http.StatusOK); !strings.Contains(response, "https://checkout.stripe.com/") {
		t.Fatal("missing hosted checkout URL")
	}
	b := state(owned.ID)
	if b.CustomerID != "cus_Owned" || b.Status != "" || b.Provider != "manual" || b.CheckoutKey == "" {
		t.Fatalf("unexpected checkout state %+v", b)
	}
	nextRequest("customer")
	nextRequest(b.CheckoutKey)
	call("owned", http.MethodPost, checkout, availablePlan, http.StatusOK)
	nextRequest(b.CheckoutKey)
	call("owned", http.MethodPost, checkout, fmt.Sprintf(`{"plan_id":%d}`, plus.ID), http.StatusConflict)
	call("owned", http.MethodPost, portal, "", http.StatusOK)
	nextRequest("portal")

	event := func(id, kind, object string, code int) {
		t.Helper()
		payload := fmt.Appendf(nil, `{"id":%q,"object":"event","type":%q,"data":{"object":%s}}`, id, kind, object)
		signed := webhook.GenerateTestSignedPayload(&webhook.UnsignedPayload{Payload: payload, Secret: testStripeSecret})
		r := httptest.NewRequest(http.MethodPost, "/api/billing/stripe/webhook", strings.NewReader(string(payload)))
		r.Header.Set("Stripe-Signature", signed.Header)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != code {
			t.Fatalf("webhook %s: %d, want %d", id, w.Code, code)
		}
	}
	subJSON := func(customer, status, price, key string) string {
		return fmt.Sprintf(`{"id":"sub_Owned","customer":%q,"status":%q,"metadata":{"hostkit_checkout":%q},
   "items":{"data":[{"price":%q,"quantity":1,"current_period_end":2000000000}],"has_more":false}}`, customer, status, key, price)
	}
	subObject := `{"id":"sub_Owned","customer":"cus_Owned"}`
	invoiceObject := `{"id":"in_Owned","hosted_invoice_url":"https://invoice.stripe.com/i/test_link","customer":"cus_Owned","parent":{"subscription_details":{"subscription":"sub_Owned"}}}`
	assigned := func(tenantID, planID int64) {
		t.Helper()
		plan, err := store.Plans().ForTenant(ctx, tenantID)
		if err != nil || plan.Plan.ID != planID {
			t.Fatalf("tenant %d plan=%d want %d: %v", tenantID, plan.Plan.ID, planID, err)
		}
	}
	stripeReply <- subJSON("cus_Foreign", "active", "price_Basic", b.CheckoutKey)
	event("evt_cross", "customer.subscription.created", subObject, http.StatusNoContent)
	nextRequest("subscription")
	assigned(owned.ID, 1)
	assigned(foreign.ID, 1)
	stripeReply <- subJSON("cus_Owned", "active", "price_Basic", "wrong-checkout")
	event("evt_unowned", "customer.subscription.created", subObject, http.StatusNoContent)
	nextRequest("subscription")
	assigned(owned.ID, 1)

	checkoutObject := `{"mode":"subscription","customer":"cus_Owned","subscription":"sub_Owned"}`
	stripeReply <- subJSON("cus_Owned", "active", "price_Basic", b.CheckoutKey)
	event("evt_checkout", "checkout.session.completed", checkoutObject, http.StatusNoContent)
	nextRequest("subscription")
	event("evt_checkout", "checkout.session.completed", checkoutObject, http.StatusNoContent)
	if len(requests) != 0 {
		t.Fatal("duplicate event contacted Stripe")
	}
	assigned(owned.ID, basic.ID)
	if b := state(owned.ID); b.Status != "active" || b.RenewalAt != 2000000000 {
		t.Fatalf("activated state %+v", b)
	}

	stripeReply <- subJSON("cus_Owned", "active", "price_Unknown", "")
	event("evt_change", "customer.subscription.updated", subObject, http.StatusInternalServerError)
	nextRequest("subscription")
	assigned(owned.ID, basic.ID)
	stripeReply <- subJSON("cus_Owned", "trialing", "price_Plus", "")
	event("evt_change", "customer.subscription.updated", subObject, http.StatusNoContent)
	nextRequest("subscription")
	assigned(owned.ID, plus.ID)
	assigned(foreign.ID, 1)

	for _, eventID := range []string{"evt_due", "evt_due_again"} {
		invoiceAttempt.Add(1)
		stripeReply <- subJSON("cus_Owned", "past_due", "price_Plus", "")
		event(eventID, "invoice.payment_failed", invoiceObject, http.StatusNoContent)
		nextRequest("subscription")
	}
	// A second event ID for the same payment attempt must not send twice.
	stripeReply <- subJSON("cus_Owned", "past_due", "price_Plus", "")
	event("evt_due_duplicate_attempt", "invoice.payment_failed", invoiceObject, http.StatusNoContent)
	nextRequest("subscription")

	due := state(owned.ID)
	if due.GraceUntil < time.Now().Add(7*24*time.Hour-time.Minute).Unix() || due.PendingJob != 0 {
		t.Fatalf("grace was not established: %+v", due)
	}
	if err := s.reconcileStripeBilling(ctx, time.Unix(due.GraceUntil-1, 0)); err != nil || state(owned.ID).PendingJob != 0 {
		t.Fatalf("grace suspended tenant early: %v", err)
	}
	execSQL(t, db, `UPDATE tenant_billing SET grace_until=$1 WHERE tenant_id=$2`, time.Now().Unix()-1, owned.ID)
	if err := s.reconcileStripeBilling(ctx, time.Now()); err != nil {
		t.Fatal(err)
	}
	suspended := make(chan bool, 4)
	agent := agenttest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request agentclient.ExecuteRequest
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil || request.Tenant != owned.SystemID ||
			request.Action != "set_tenant_suspension" || r.Header.Get("X-Agent-Signature") == "" {
			t.Errorf("incorrectly scoped service request %+v %v", request, err)
		}
		var body struct {
			Suspended bool
			UnixUID   int64 `json:"unix_uid"`
		}
		if err := json.Unmarshal(request.Payload, &body); err != nil || body.UnixUID != owned.UnixUID {
			t.Error("invalid tenant UID", err)
		}
		suspended <- body.Suspended
		_, _ = io.WriteString(w, `{"status":"ok","output":"applied"}`)
	}))
	t.Cleanup(agent.Close)
	worker := jobs.NewWorker(store, agentclient.New(agent.URL, "token"), slog.Default(), nil)
	worker.ConfigureNotifications(notifications)
	transition := func(want bool) {
		t.Helper()
		if err := worker.ProcessOnce(ctx); err != nil {
			t.Fatal(err)
		}
		select {
		case got := <-suspended:
			if got != want {
				t.Fatalf("suspended=%v want %v", got, want)
			}
		default:
			t.Fatal("agent operation missing")
		}
	}
	transition(true)
	call("owned", http.MethodGet, "/api/me", "", http.StatusForbidden)
	call("owned", http.MethodGet, "/api/me/billing", "", http.StatusOK)
	call("owned", http.MethodPost, portal, "", http.StatusOK)
	nextRequest("portal")

	invoicePaid.Store(true)
	stripeReply <- subJSON("cus_Owned", "active", "price_Plus", "")
	event("evt_paid", "invoice.paid", invoiceObject, http.StatusNoContent)
	nextRequest("subscription")
	transition(false)
	fetched := invoiceFetches.Load()
	event("evt_paid", "invoice.paid", invoiceObject, http.StatusNoContent)
	if invoiceFetches.Load() != fetched {
		t.Fatal("duplicate invoice event contacted Stripe")
	}
	stripeReply <- subJSON("cus_Owned", "active", "price_Plus", "")
	event("evt_paid_again", "invoice.paid", invoiceObject, http.StatusNoContent)
	nextRequest("subscription")

	// A delayed draft snapshot must not overwrite Stripe's current paid invoice.
	event("evt_old_draft", "invoice.created", `{"id":"in_Owned","customer":"cus_Owned","status":"draft"}`, http.StatusNoContent)
	event("evt_old_failed", "invoice.payment_failed", `{"id":"in_Owned","customer":"cus_Owned","status":"open"}`, http.StatusNoContent)
	event("evt_cross_customer", "invoice.updated", `{"id":"in_Owned","customer":"cus_Foreign"}`, http.StatusNoContent)
	list := call("owned", GET, "/api/me/billing/invoices?tenant_id="+strconv.FormatInt(foreign.ID, 10), "", http.StatusOK)
	if !strings.Contains(list, `"status":"paid"`) || !strings.Contains(list, `"tax":100`) ||
		!strings.Contains(list, `"discount":50`) || !strings.Contains(list, `"total":1050`) {
		t.Fatalf("invoice cache: %s", list)
	}
	foreignList := call("foreign", GET, "/api/me/billing/invoices?tenant_id="+strconv.FormatInt(owned.ID, 10), "", http.StatusOK)
	if strings.Contains(foreignList, "in_Owned") {
		t.Fatal("foreign invoice leaked")
	}
	call("foreign", GET, "/api/admin/billing/invoices", "", http.StatusForbidden)
	path := fmt.Sprintf("/api/admin/tenants/%d/billing/invoices", owned.ID)
	if got := call("admin", POST, path+"/resync", "{}", 200); !strings.Contains(got, `"synced":2`) {
		t.Fatal(got)
	}
	if got := call("admin", GET, "/api/admin/billing/invoices", "", 200); !strings.Contains(got, "HK-099") {
		t.Fatal(got)
	}
	if got := call("admin", GET, path, "", 200); !strings.Contains(got, "HK-100") {
		t.Fatal(got)
	}

	adminStatus := fmt.Sprintf(`{"tenant_id":%d,"status":"suspended"}`, owned.ID)
	call("admin", http.MethodPost, "/api/admin/tenants/status", adminStatus, http.StatusAccepted)
	transition(true)
	stripeReply <- subJSON("cus_Owned", "active", "price_Plus", "")
	event("evt_after_admin", "customer.subscription.updated", subObject, http.StatusNoContent)
	nextRequest("subscription")
	tenant, err := store.Tenants().ByID(ctx, owned.ID)
	if err != nil || tenant.Status != "suspended" || state(owned.ID).BillingSuspended(tenant) {
		t.Fatalf("payment overrode administrative suspension: %+v %v", tenant, err)
	}
	call("owned", http.MethodPost, portal, "", http.StatusForbidden)
	call("admin", http.MethodPatch, fmt.Sprintf("/api/admin/tenants/%d/plan", owned.ID), availablePlan, http.StatusOK)
	event("evt_after_manual", "customer.subscription.deleted", subObject, http.StatusNoContent)
	if len(requests) != 0 || state(owned.ID).Provider != "manual" {
		t.Fatal("manual billing was re-enabled by Stripe")
	}
	assigned(owned.ID, basic.ID)
	assigned(foreign.ID, 1)
	deliveries, err := store.Notifications().Recent(ctx)
	if err != nil {
		t.Fatal(err)
	}
	counts := map[string]int{}
	for _, delivery := range deliveries {
		if delivery.Recipient != "owner@example.test" || delivery.Status != "pending" {
			t.Fatalf("unexpected delivery %+v", delivery)
		}
		counts[delivery.Template]++
	}
	for template, want := range map[string]int{notify.InvoicePaid: 1, notify.PaymentFailed: 2, notify.BillingGrace: 1, notify.Suspended: 2, notify.Restored: 1} {
		if got := counts[template]; got != want {
			t.Errorf("%s deliveries: %d, want %d", template, got, want)
		}
	}
	var deduped, confirmed int
	if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM stripe_events WHERE id='evt_checkout'`).Scan(&deduped); err != nil || deduped != 1 {
		t.Fatalf("checkout dedupe = %d %v", deduped, err)
	}
	if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM billing_outbox WHERE event_type='billing.service.confirmed' AND tenant_id=$1`, owned.ID).Scan(&confirmed); err != nil || confirmed != 2 {
		t.Fatalf("confirmed billing transitions = %d %v", confirmed, err)
	}
}

func TestStripeInvoiceAccessByTenantStatus(t *testing.T) {
	f := setupAPIKeyTest(t, false)
	_, key := f.issue(t, f.user, f.session, []string{apikeys.BillingRead}, 300, nil)
	s := NewServer(f.store, Config{APIKeys: f.cfg, Stripe: &billing.Stripe{}, DisableAdminMFA: true})
	f.handler = s.Handler()
	id := *f.user.TenantID
	if err := f.store.Billing().SaveStripeState(t.Context(), repository.StripeState{TenantID: id, Provider: "stripe", CustomerID: "cus_Deleting", SuspensionJob: 42}); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		status string
		code   int
	}{
		{"suspended", http.StatusOK},
		{"deleting", http.StatusForbidden},
		{"deletion_failed", http.StatusForbidden},
		{"deleted", http.StatusForbidden},
	} {
		t.Run(tc.status, func(t *testing.T) {
			// Keep the key and session live to exercise the status guard itself.
			if _, err := f.db.Exec("UPDATE tenants SET status=$1, service_status_job_id=42 WHERE id=$2", tc.status, id); err != nil {
				t.Fatal(err)
			}
			expectKeyStatus(t, v1TestCall(f, GET, "/billing/invoices", key, "", ""), tc.code, "")
			expectKeyStatus(t, f.call(GET, "/api/me/billing/invoices", &f.session, "", "", ""), tc.code, "")
			if repository.TenantDeleting(tc.status) {
				path := fmt.Sprintf("/api/admin/tenants/%d/billing", id)
				expectKeyStatus(t, f.call(POST, path+"/invoices/resync", &f.adminSession, "", "", ""), http.StatusConflict, "")
				expectKeyStatus(t, f.call(POST, path+"/apply-coupon", &f.adminSession, "", `{"coupon_id":"offer","confirm":true}`, ""), http.StatusConflict, "")
				event := stripe.Event{ID: "evt_LateInvoice", Type: stripe.EventType("invoice.updated"), Data: &stripe.EventData{
					Raw: json.RawMessage(`{"id":"in_Late","customer":"cus_Deleting"}`),
				}}
				if err := s.syncInvoiceEvent(t.Context(), event); err != nil {
					t.Fatal(err)
				}
			}
		})
	}
}

func TestStripeServiceDecision(t *testing.T) {
	const now int64 = 100
	for _, tc := range []struct {
		name, provider, status, service string
		grace, confirmedJob             int64
		want                            string
	}{
		{"past due in grace", "stripe", "past_due", "active", now + 1, 0, ""},
		{"past due on deadline", "stripe", "past_due", "active", now, 0, "suspended"},
		{"unpaid", "stripe", "unpaid", "active", 0, 0, "suspended"},
		{"canceled", "stripe", "canceled", "active", 0, 0, "suspended"},
		{"new subscription incomplete", "stripe", "incomplete", "active", 0, 0, ""},
		{"trialing recovery", "stripe", "trialing", "suspended", 0, 3, "active"},
		{"active after admin suspension", "stripe", "active", "suspended", 0, 2, ""},
		{"manual tenant exempt", "manual", "unpaid", "active", 0, 0, ""},
		{"manual assignment releases billing suspension", "manual", "", "suspended", 0, 3, "active"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			state := repository.StripeState{Provider: tc.provider, Status: tc.status, GraceUntil: tc.grace, SuspensionJob: tc.confirmedJob}
			tenant := repository.Tenant{Status: tc.service, ServiceStatusJobID: 3}
			if got := state.DesiredServiceStatus(tenant, now); got != tc.want {
				t.Fatalf("service status %q, want %q", got, tc.want)
			}
		})
	}
}
