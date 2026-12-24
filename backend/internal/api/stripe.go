package api

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/emanuele/hostkit/backend/internal/billing"
	"github.com/emanuele/hostkit/backend/internal/storage/repository"
	stripe "github.com/stripe/stripe-go/v87"
	"github.com/stripe/stripe-go/v87/webhook"
)

var stripePriceID = regexp.MustCompile(`^price_[A-Za-z0-9]{1,120}$`)

func (s *Server) handleClientBilling(w http.ResponseWriter, r *http.Request) {
	method := http.MethodPost
	if r.URL.Path == "/api/me/billing" {
		method = http.MethodGet
	}
	if r.Method != method {
		w.Header().Set("Allow", method)
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	p := principalFromContext(r.Context())
	if p.User.TenantID == nil {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "tenant required"})
		return
	}
	id := *p.User.TenantID
	ctx := r.Context()
	if r.Method == http.MethodGet {
		current, err := s.store.Plans().ForTenant(ctx, id)
		if writePlanError(w, err) {
			return
		}
		state, err := s.store.Billing().StripeState(ctx, id)
		if writePlanError(w, err) {
			return
		}
		resellerID, account, _, connectActive, routeErr := s.tenantConnectRoute(ctx, id)
		if writePlanError(w, routeErr) {
			return
		}
		plans := []repository.Plan{}
		connectCheckout := resellerID != repository.OperatorResellerID && connectActive
		hosted := s.hostedBillingEnabled() && (resellerID == repository.OperatorResellerID || connectCheckout)
		if hosted {
			var catalog []repository.Plan
			if resellerID == repository.OperatorResellerID {
				catalog, err = s.store.Plans().List(ctx)
				catalog = s.operatorPlans(ctx, catalog)
			} else {
				catalog, err = s.store.Resellers().ListPlans(ctx, resellerID)
			}
			if writePlanError(w, err) {
				return
			}
			for _, plan := range catalog {
				if !plan.Active {
					continue
				}
				if s.stripe() != nil && plan.StripePriceID != "" || s.cfg.PaymentGateway != nil && plan.PriceCents > 0 && resellerID == repository.OperatorResellerID {
					plans = append(plans, plan)
				}
			}
		}
		provider := "manual"
		if connectCheckout {
			provider = "stripe_connect"
		} else if resellerID == repository.OperatorResellerID && s.stripe() != nil {
			provider = "stripe"
		} else if resellerID == repository.OperatorResellerID && s.cfg.PaymentGateway != nil {
			provider = "payment_gateway"
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"stripe_enabled": s.stripe() != nil && resellerID == repository.OperatorResellerID, "payment_gateway_enabled": s.cfg.PaymentGateway != nil && resellerID == repository.OperatorResellerID,
			"stripe_connect_enabled": connectCheckout, "connect_account_id": account.StripeAccountID,
			"billing_provider": provider, "plan": current.Plan, "billing": state, "plans": plans,
			"portal_available": hosted && (state.CustomerID != "" || state.SubscriptionID != ""),
			"checkout_available": hosted && s.stripe() != nil && (state.Provider != "stripe" || state.Status == "canceled" || state.Status == "incomplete_expired") ||
				resellerID == repository.OperatorResellerID && s.cfg.PaymentGateway != nil && (state.Provider != "payment_gateway" || state.Status == "canceled" || state.Status == "incomplete" || state.Status == ""),
			"publishable_key": s.stripePublicKey(),
		})
		return
	}
	resellerID, _, _, connectActive, routeErr := s.tenantConnectRoute(ctx, id)
	if writePlanError(w, routeErr) {
		return
	}
	if resellerID != repository.OperatorResellerID {
		if !connectActive {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "hosted billing is disabled"})
			return
		}
	} else if !s.hostedBillingEnabled() {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "hosted billing is disabled"})
		return
	}
	if p.Session.Impersonate {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "billing actions require a direct tenant session"})
		return
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	var destination string
	var err error
	switch r.URL.Path {
	case "/api/me/billing/checkout":
		var input struct {
			PlanID int64 `json:"plan_id"`
		}
		if decodeJSON(r, s.cfg.MaxBodyBytes, &input) != nil || input.PlanID < 1 {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "provide a valid plan_id"})
			return
		}
		if resellerID != repository.OperatorResellerID {
			_, account, branding, _, routeErr := s.tenantConnectRoute(ctx, id)
			if routeErr != nil {
				err = routeErr
			} else {
				destination, err = s.startConnectCheckout(ctx, p.User, id, input.PlanID, account, branding)
			}
		} else if s.cfg.PaymentGateway != nil {
			destination, err = s.startGatewayCheckout(ctx, p.User, id, input.PlanID)
		} else {
			destination, err = s.startStripeCheckout(ctx, p.User, id, input.PlanID)
		}
	case "/api/me/billing/portal":
		state, loadErr := s.store.Billing().StripeState(ctx, id)
		err = loadErr
		if err == nil {
			if state.StripeAccountID != "" {
				if state.CustomerID == "" {
					err = mailRequestError{http.StatusConflict, "no Stripe customer"}
				} else {
					destination, err = s.stripe().PortalOnAccount(ctx, state.StripeAccountID, state.CustomerID, rand.Text())
				}
			} else if s.cfg.PaymentGateway != nil {
				destination, err = s.cfg.PaymentGateway.Portal(ctx, state.SubscriptionID)
			} else if state.CustomerID == "" {
				err = mailRequestError{http.StatusConflict, "no Stripe customer"}
			} else {
				destination, err = s.stripe().Portal(ctx, state.CustomerID, rand.Text())
			}
		}
	}
	if !writeStripeError(w, err) {
		writeJSON(w, http.StatusOK, map[string]string{"url": destination})
	}
}

func (s *Server) stripe() *billing.Stripe {
	s.runtimeMu.RLock()
	defer s.runtimeMu.RUnlock()
	return s.cfg.Stripe
}

func (s *Server) stripePublicKey() string {
	if stripe := s.stripe(); stripe != nil {
		return stripe.PublishableKey
	}
	return ""
}

func writeStripeError(w http.ResponseWriter, err error) bool {
	if errors.Is(err, repository.ErrTenantDeletionConflict) {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "customer deletion is in progress or complete"})
		return true
	}
	var upstream *stripe.Error
	if errors.As(err, &upstream) {
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": "Stripe could not complete the request"})
		return true
	}
	return writePlanError(w, err)
}

func (s *Server) startStripeCheckout(ctx context.Context, user repository.User, id, planID int64) (string, error) {
	store := s.store.Billing()
	var key string
	// Commit the reservation before creating Stripe resources so retries reuse the same key.
	err := s.store.WithDatabaseTransaction(ctx, id, func(ctx context.Context) error {
		if err := s.requireTenantMutation(ctx, id); err != nil {
			return mailRequestError{http.StatusConflict, "customer deletion is in progress"}
		}
		state, err := store.StripeState(ctx, id)
		if err != nil {
			return err
		}
		plan, err := s.store.Plans().ByID(ctx, planID)
		if err != nil {
			return err
		}
		if s.planOwner(ctx, plan.ID) != repository.OperatorResellerID {
			return mailRequestError{http.StatusNotFound, "plan not found"}
		}
		if !plan.Active || plan.StripePriceID == "" {
			return mailRequestError{http.StatusConflict, "plan is unavailable for checkout"}
		}
		now := time.Now()
		if state.CheckoutUntil > now.Unix() {
			if state.CheckoutPlan != planID {
				return mailRequestError{http.StatusConflict, "another checkout is pending"}
			}
			key = state.CheckoutKey
			return nil
		}
		if state.CustomerID != "" {
			open, err := s.stripe().HasOpenSubscription(ctx, state.CustomerID)
			if err != nil {
				return err
			}
			if open {
				return mailRequestError{http.StatusConflict, "manage the existing subscription in the customer portal"}
			}
		}
		key = rand.Text()
		state.CheckoutKey, state.CheckoutPlan, state.CheckoutUntil = key, planID, now.Add(2*time.Hour).Unix()
		if err := store.SaveStripeState(ctx, state); err != nil {
			return err
		}
		return s.recordStripeChange(ctx, id, user.ID, user.Role, "billing.checkout.reserved", now, map[string]int64{
			"plan_id": planID, "expires_at": state.CheckoutUntil,
		})
	})
	if err != nil {
		return "", err
	}
	var destination string
	err = s.store.WithDatabaseTransaction(ctx, id, func(ctx context.Context) error {
		if err := s.requireTenantMutation(ctx, id); err != nil {
			return mailRequestError{http.StatusConflict, "customer deletion is in progress"}
		}
		state, err := store.StripeState(ctx, id)
		if err != nil {
			return err
		}
		if state.CheckoutKey != key || state.CheckoutUntil <= time.Now().Unix() {
			return mailRequestError{http.StatusConflict, "checkout was superseded"}
		}
		plan, err := s.store.Plans().ByID(ctx, state.CheckoutPlan)
		if err != nil {
			return err
		}
		if !plan.Active || plan.StripePriceID == "" {
			return mailRequestError{http.StatusConflict, "plan is unavailable for checkout"}
		}
		if state.CustomerID == "" {
			state.CustomerID, err = s.stripe().Customer(ctx, key)
			if err != nil {
				return err
			}
			if err := store.SaveStripeState(ctx, state); err != nil {
				return err
			}
			if err := s.recordStripeChange(ctx, id, user.ID, user.Role, "billing.customer.linked", time.Now(), struct{}{}); err != nil {
				return err
			}
		}
		destination, err = s.stripe().Checkout(ctx, state, plan.StripePriceID)
		return err
	})
	return destination, err
}

func (s *Server) handleStripePlanSync(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	if s.stripe() == nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "Stripe billing is disabled"})
		return
	}
	id, err := strconv.ParseInt(r.PathValue("plan"), 10, 64)
	if err != nil || id < 1 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid plan ID"})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	plans := s.store.Plans()
	key, err := plans.ReserveStripeSync(ctx, id, rand.Text())
	if writeStripeError(w, err) {
		return
	}
	var plan repository.Plan
	err = plans.WithCatalogTransaction(ctx, func(ctx context.Context) error {
		var err error
		plan, err = plans.ByID(ctx, id)
		if err != nil || plan.StripePriceID != "" {
			return err
		}
		if billing.RecurringInterval(plan.Interval) == "" {
			return mailRequestError{http.StatusConflict, "plan must have a recurring price"}
		}
		plan.StripePriceID, err = s.stripe().SyncPlan(ctx, plan, key)
		if err != nil {
			return err
		}
		user := principalFromContext(ctx).User
		plan, err = s.savePlanAndPublish(ctx, user, plan)
		if err != nil {
			return err
		}
		return s.audit(ctx, &user, "billing.plan.synced", fmt.Sprintf("plan:%d", id), "success", "{}")
	})
	if !writeStripeError(w, err) {
		writeJSON(w, http.StatusOK, plan)
	}
}

func (s *Server) handleStripeWebhook(w http.ResponseWriter, r *http.Request) {
	if s.stripe() == nil {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, s.cfg.MaxBodyBytes))
	if err != nil {
		s.countStripeWebhookFailure("body")
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	// Only stable object references are read from snapshots. Subscription state is read
	// through the pinned SDK API, so a delayed event cannot roll back a newer state.
	event, err := verifyStripeEvent(body, r.Header.Get("Stripe-Signature"), s.stripe().WebhookSecret, time.Now())
	if err != nil || event.ID == "" || event.Data == nil {
		s.countStripeWebhookFailure("verification")
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	if err := s.processStripeEvent(ctx, event); err != nil {
		s.countStripeWebhookFailure("processing")
		slog.Warn("Stripe webhook processing failed", "event_id", event.ID, "type", event.Type)
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) countStripeWebhookFailure(stage string) {
	if s.operations != nil {
		s.operations.stripeWebhookFailures.WithLabelValues(stage).Inc()
	}
}

func verifyStripeEvent(body []byte, signature, secret string, now time.Time) (stripe.Event, error) {
	const tolerance = 5 * time.Minute
	event, err := webhook.ConstructEventWithOptions(body, signature, secret,
		webhook.ConstructEventOptions{Tolerance: tolerance, IgnoreAPIVersionMismatch: true})
	if err != nil {
		return event, err
	}
	// The SDK checks age. Bound future timestamps as well.
	for part := range strings.SplitSeq(signature, ",") {
		if value, ok := strings.CutPrefix(part, "t="); ok {
			timestamp, err := strconv.ParseInt(value, 10, 64)
			if err != nil || time.Unix(timestamp, 0).After(now.Add(tolerance)) {
				return stripe.Event{}, errors.New("invalid Stripe signature timestamp")
			}
		}
	}
	return event, nil
}

func stripeEventReferences(event stripe.Event) (customer, subscription string, err error) {
	switch event.Type {
	case "checkout.session.completed":
		var session stripe.CheckoutSession
		err = json.Unmarshal(event.Data.Raw, &session)
		if session.Mode == stripe.CheckoutSessionModeSubscription && session.Customer != nil && session.Subscription != nil {
			customer, subscription = session.Customer.ID, session.Subscription.ID
		}
	case "customer.subscription.created", "customer.subscription.updated", "customer.subscription.deleted":
		var sub stripe.Subscription
		err = json.Unmarshal(event.Data.Raw, &sub)
		if sub.Customer != nil {
			customer, subscription = sub.Customer.ID, sub.ID
		}
	case "invoice.paid", "invoice.payment_failed":
		var invoice struct {
			stripe.Invoice
			Subscription *stripe.Subscription `json:"subscription"`
		}
		err = json.Unmarshal(event.Data.Raw, &invoice)
		if invoice.Parent != nil && invoice.Parent.SubscriptionDetails != nil {
			invoice.Subscription = invoice.Parent.SubscriptionDetails.Subscription
		}
		if invoice.Customer != nil && invoice.Subscription != nil {
			customer, subscription = invoice.Customer.ID, invoice.Subscription.ID
		}
	}
	return
}

func (s *Server) processStripeEvent(ctx context.Context, event stripe.Event) error {
	if err := s.syncInvoiceEvent(ctx, event); err != nil {
		return err
	}
	customer, subscription, err := stripeEventReferences(event)
	if err != nil || customer == "" || subscription == "" {
		return err
	}
	store := s.store.Billing()
	id, err := store.ByStripeCustomer(ctx, customer)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	return s.store.Plans().WithCatalogTransaction(ctx, func(ctx context.Context) error {
		return s.store.WithDatabaseTransaction(ctx, id, func(ctx context.Context) error {
			if err := s.requireTenantMutation(ctx, id); err != nil {
				if errors.Is(err, repository.ErrTenantDeletionConflict) {
					return nil
				}
				return err
			}
			now := time.Now()
			fresh, err := store.ClaimStripeEvent(ctx, event.ID, now.Unix())
			if err != nil || !fresh {
				return err
			}
			state, err := store.StripeState(ctx, id)
			if err != nil || state.CustomerID != customer || state.StripeAccountID != "" {
				return err
			}
			bound := state.Provider == "stripe" && state.SubscriptionID == subscription
			if !bound && (state.CheckoutKey == "" || state.SubscriptionID == subscription) {
				return nil
			}
			sub, err := s.stripe().Client.V1Subscriptions.Retrieve(ctx, subscription, nil)
			if err != nil {
				return err
			}
			if sub.ID != subscription || sub.Customer == nil || sub.Customer.ID != customer {
				return nil
			}
			if !bound && sub.Metadata[billing.CheckoutMetadata] != state.CheckoutKey {
				return nil
			}
			return s.applyStripeSubscription(ctx, state, sub, bound, now)
		})
	})
}

func (s *Server) allowSuspendedBilling(r *http.Request, tenant repository.Tenant) bool {
	switch r.URL.Path {
	case "/api/me/billing", "/api/me/billing/checkout", "/api/me/billing/portal", "/api/me/billing/invoices", "/api/me/billing/details", "/api/v1/billing/invoices":
		if s.hostedBillingEnabled() {
			state, err := s.store.Billing().StripeState(r.Context(), tenant.ID)
			return err == nil && state.BillingSuspended(tenant)
		}
	}
	return false
}

func (s *Server) allowPendingPaymentBilling(r *http.Request, tenant repository.Tenant) bool {
	if tenant.Status != "pending_payment" || !s.hostedBillingEnabled() {
		return false
	}
	switch r.URL.Path {
	case "/api/me", "/api/me/billing", "/api/me/billing/checkout", "/api/me/billing/portal", "/api/me/billing/invoices", "/api/me/billing/details", "/api/v1/billing/invoices":
		return true
	}
	return false
}

func (s *Server) handleAdminStripeBilling(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	tenants, err := s.store.Tenants().List(ctx)
	if writePlanError(w, err) {
		return
	}
	type billingRow struct {
		ID   int64  `json:"tenant_id"`
		Name string `json:"name"`
		repository.StripeState
	}
	rows := make([]billingRow, 0, len(tenants))
	for _, tenant := range tenants {
		state, err := s.store.Billing().StripeState(ctx, tenant.ID)
		if writePlanError(w, err) {
			return
		}
		rows = append(rows, billingRow{tenant.ID, tenant.ClientName, state})
	}
	writeJSON(w, http.StatusOK, map[string]any{"subscriptions": rows, "stripe_enabled": s.stripe() != nil, "payment_gateway_enabled": s.cfg.PaymentGateway != nil})
}
