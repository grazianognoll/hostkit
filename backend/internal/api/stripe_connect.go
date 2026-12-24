package api

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/emanuele/hostkit/backend/internal/billing"
	"github.com/emanuele/hostkit/backend/internal/storage/repository"
	stripe "github.com/stripe/stripe-go/v87"
)

func (s *Server) stripeConnectEnabled() bool {
	stripeBilling := s.stripe()
	return stripeBilling != nil && stripeBilling.ConnectEnabled()
}

func (s *Server) registerStripeConnect(mux *routeMux) {
	reseller := func(handler http.HandlerFunc) http.Handler {
		return s.withAuth(s.withCSRF(s.requireRoles(s.requireActiveReseller(handler), repository.RoleReseller)))
	}
	mux.Handle("/api/reseller/connect", reseller(s.handleResellerConnect), sessionOnly)
	mux.Handle("/api/reseller/connect/onboard", reseller(s.handleResellerConnectOnboard), sessionOnly)
	mux.Handle("/api/reseller/connect/login", reseller(s.handleResellerConnectLogin), sessionOnly)
	mux.Handle("/api/reseller/connect/ledger", reseller(s.handleResellerConnectLedger), sessionOnly)
	mux.HandleFunc("POST /api/billing/stripe/connect/webhook", s.handleStripeConnectWebhook, sessionOnly)
}

type connectStatusView struct {
	Enabled           bool                                  `json:"enabled"`
	ResellerID        string                                `json:"reseller_id"`
	StripeAccountID   string                                `json:"stripe_account_id,omitempty"`
	OnboardingStatus  string                                `json:"onboarding_status"`
	ChargesEnabled    bool                                  `json:"charges_enabled"`
	PayoutsEnabled    bool                                  `json:"payouts_enabled"`
	DetailsSubmitted  bool                                  `json:"details_submitted"`
	ApplicationFeeBPS int64                                 `json:"application_fee_bps"`
	BillingMode       string                                `json:"billing_mode"`
	ConnectAvailable  bool                                  `json:"connect_available"`
	Ledger            []repository.ResellerConnectLedgerRow `json:"ledger,omitempty"`
}

func (s *Server) handleResellerConnect(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	s.writeConnectStatus(w, r, principalFromContext(r.Context()).ResellerID, false)
}

func (s *Server) handleResellerConnectOnboard(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	s.startConnectOnboarding(w, r, principalFromContext(r.Context()).ResellerID, "reseller.connect.onboard")
}

func (s *Server) handleResellerConnectLogin(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	s.startConnectLogin(w, r, principalFromContext(r.Context()).ResellerID)
}

func (s *Server) handleResellerConnectLedger(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	s.writeConnectLedger(w, r, principalFromContext(r.Context()).ResellerID)
}

func (s *Server) handleAdminResellerConnect(w http.ResponseWriter, r *http.Request, id string, parts []string) bool {
	switch {
	case len(parts) == 2 && parts[1] == "connect" && r.Method == http.MethodGet:
		s.writeConnectStatus(w, r, id, true)
		return true
	case len(parts) == 3 && parts[1] == "connect" && parts[2] == "onboard" && r.Method == http.MethodPost:
		s.startConnectOnboarding(w, r, id, "admin.reseller.connect.onboard")
		return true
	case len(parts) == 3 && parts[1] == "connect" && parts[2] == "login" && r.Method == http.MethodPost:
		s.startConnectLogin(w, r, id)
		return true
	case len(parts) == 3 && parts[1] == "connect" && parts[2] == "ledger" && r.Method == http.MethodGet:
		s.writeConnectLedger(w, r, id)
		return true
	default:
		return false
	}
}

func (s *Server) writeConnectStatus(w http.ResponseWriter, r *http.Request, resellerID string, includeLedger bool) {
	if resellerID == "" || resellerID == repository.OperatorResellerID {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "reseller not found"})
		return
	}
	if _, err := s.store.Resellers().ByID(r.Context(), resellerID); err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "reseller not found"})
		return
	}
	view, err := s.connectStatus(r.Context(), resellerID, includeLedger)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "load Connect status failed"})
		return
	}
	writeJSON(w, http.StatusOK, view)
}

func (s *Server) connectStatus(ctx context.Context, resellerID string, includeLedger bool) (connectStatusView, error) {
	branding, err := s.store.Resellers().Branding(ctx, resellerID)
	if err != nil {
		return connectStatusView{}, err
	}
	view := connectStatusView{
		Enabled: s.stripeConnectEnabled(), ResellerID: resellerID, OnboardingStatus: "offline",
		ApplicationFeeBPS: branding.ApplicationFeeBPS, BillingMode: branding.BillingMode,
		ConnectAvailable: s.stripeConnectEnabled(),
	}
	account, err := s.store.Resellers().ConnectAccount(ctx, resellerID)
	if err != nil && !errors.Is(err, repository.ErrConnectAccountNotFound) {
		return connectStatusView{}, err
	}
	if err == nil {
		view.StripeAccountID = account.StripeAccountID
		view.OnboardingStatus = account.OnboardingStatus
		view.ChargesEnabled = account.ChargesEnabled
		view.PayoutsEnabled = account.PayoutsEnabled
		view.DetailsSubmitted = account.DetailsSubmitted
	}
	if includeLedger {
		ledger, ledgerErr := s.store.Resellers().ConnectLedger(ctx, resellerID)
		if ledgerErr != nil {
			return connectStatusView{}, ledgerErr
		}
		view.Ledger = ledger
	}
	return view, nil
}

func (s *Server) writeConnectLedger(w http.ResponseWriter, r *http.Request, resellerID string) {
	if _, err := s.store.Resellers().ByID(r.Context(), resellerID); err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "reseller not found"})
		return
	}
	rows, err := s.store.Resellers().ConnectLedger(r.Context(), resellerID)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "load Connect ledger failed"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ledger": rows})
}

func (s *Server) startConnectOnboarding(w http.ResponseWriter, r *http.Request, resellerID, action string) {
	if !s.stripeConnectEnabled() {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "Stripe Connect is disabled"})
		return
	}
	reseller, err := s.store.Resellers().ByID(r.Context(), resellerID)
	if err != nil || reseller.ID == repository.OperatorResellerID {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "reseller not found"})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	account, err := s.store.Resellers().ConnectAccount(ctx, resellerID)
	if errors.Is(err, repository.ErrConnectAccountNotFound) {
		accountID, createErr := s.stripe().CreateExpressAccount(ctx, resellerID, reseller.DisplayName)
		if createErr != nil {
			writeJSON(w, http.StatusBadGateway, map[string]string{"error": "Stripe could not complete the request"})
			return
		}
		account, err = s.store.Resellers().SaveConnectAccount(ctx, repository.ResellerConnectAccount{
			ResellerID: resellerID, StripeAccountID: accountID, OnboardingStatus: "pending",
		})
	}
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "save Connect account failed"})
		return
	}
	if live, retrieveErr := s.stripe().RetrieveAccount(ctx, account.StripeAccountID); retrieveErr == nil {
		account = s.applyConnectAccount(account, live)
		account, _ = s.store.Resellers().SaveConnectAccount(ctx, account)
	}
	refresh, ret := s.connectReturnURLs()
	url, err := s.stripe().CreateAccountLink(ctx, account.StripeAccountID, refresh, ret)
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": "Stripe could not complete the request"})
		return
	}
	p := principalFromContext(r.Context())
	_ = s.audit(r.Context(), &p.User, action, "reseller:"+resellerID, "success", `{"onboarding":true}`)
	writeJSON(w, http.StatusOK, map[string]any{"url": url, "stripe_account_id": account.StripeAccountID, "onboarding_status": account.OnboardingStatus})
}

func (s *Server) startConnectLogin(w http.ResponseWriter, r *http.Request, resellerID string) {
	if !s.stripeConnectEnabled() {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "Stripe Connect is disabled"})
		return
	}
	account, err := s.store.Resellers().ConnectAccount(r.Context(), resellerID)
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "reseller not found"})
		return
	}
	if !account.DetailsSubmitted {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "complete Stripe Connect onboarding first"})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	url, err := s.stripe().CreateLoginLink(ctx, account.StripeAccountID)
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": "Stripe could not complete the request"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"url": url})
}

func (s *Server) connectReturnURLs() (string, string) {
	base := strings.TrimRight(s.stripe().CancelURL, "/")
	if base == "" {
		base = strings.TrimRight(s.cfg.WebAuthnOrigin, "/")
	}
	return base + "/reseller", base + "/reseller"
}

func (s *Server) applyConnectAccount(current repository.ResellerConnectAccount, live *stripe.Account) repository.ResellerConnectAccount {
	current.ChargesEnabled = live.ChargesEnabled
	current.PayoutsEnabled = live.PayoutsEnabled
	current.DetailsSubmitted = live.DetailsSubmitted
	current.OnboardingStatus = billing.ConnectOnboardingStatus(live)
	return current
}

func (s *Server) tenantConnectRoute(ctx context.Context, tenantID int64) (string, repository.ResellerConnectAccount, repository.ResellerBranding, bool, error) {
	resellerID, err := s.store.Resellers().ResellerIDForTenant(ctx, tenantID)
	if err != nil {
		return "", repository.ResellerConnectAccount{}, repository.ResellerBranding{}, false, err
	}
	if resellerID == repository.OperatorResellerID {
		return resellerID, repository.ResellerConnectAccount{}, repository.ResellerBranding{}, false, nil
	}
	branding, err := s.store.Resellers().Branding(ctx, resellerID)
	if err != nil {
		return resellerID, repository.ResellerConnectAccount{}, repository.ResellerBranding{}, false, err
	}
	if !s.stripeConnectEnabled() {
		return resellerID, repository.ResellerConnectAccount{}, branding, false, nil
	}
	account, err := s.store.Resellers().ConnectAccount(ctx, resellerID)
	if errors.Is(err, repository.ErrConnectAccountNotFound) {
		return resellerID, repository.ResellerConnectAccount{}, branding, false, nil
	}
	if err != nil {
		return resellerID, repository.ResellerConnectAccount{}, branding, false, err
	}
	return resellerID, account, branding, account.Active(), nil
}

func (s *Server) handleStripeConnectWebhook(w http.ResponseWriter, r *http.Request) {
	if !s.stripeConnectEnabled() {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, s.cfg.MaxBodyBytes))
	if err != nil {
		s.countStripeWebhookFailure("connect_body")
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	event, err := verifyStripeEvent(body, r.Header.Get("Stripe-Signature"), s.stripe().ConnectWebhookSecret, time.Now())
	if err != nil || event.ID == "" || event.Data == nil {
		s.countStripeWebhookFailure("connect_verification")
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	accountID := strings.TrimSpace(event.Account)
	if accountID == "" {
		s.countStripeWebhookFailure("connect_account")
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	if err := s.processStripeConnectEvent(ctx, event, accountID); err != nil {
		s.countStripeWebhookFailure("connect_processing")
		slog.Warn("Stripe Connect webhook processing failed", "event_id", event.ID, "type", event.Type)
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) processStripeConnectEvent(ctx context.Context, event stripe.Event, accountID string) error {
	account, err := s.store.Resellers().ConnectAccountByStripeID(ctx, accountID)
	if errors.Is(err, repository.ErrConnectAccountNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	if account.StripeAccountID != accountID {
		return errors.New("connected account mismatch")
	}
	switch event.Type {
	case "account.updated":
		var payload stripe.Account
		if err := json.Unmarshal(event.Data.Raw, &payload); err != nil {
			return err
		}
		if payload.ID != "" && payload.ID != accountID {
			return errors.New("connected account mismatch")
		}
		live, err := s.stripe().RetrieveAccount(ctx, accountID)
		if err != nil {
			return err
		}
		if _, err = s.store.Resellers().SaveConnectAccount(ctx, s.applyConnectAccount(account, live)); err != nil {
			return err
		}
	case "checkout.session.completed", "invoice.paid", "invoice.payment_failed",
		"customer.subscription.created", "customer.subscription.updated", "customer.subscription.deleted":
		if err := s.processConnectBillingEvent(ctx, event, account); err != nil {
			return err
		}
	}
	_, err = s.store.Resellers().ClaimConnectEvent(ctx, accountID, event.ID, time.Now().Unix())
	return err
}

func (s *Server) processConnectBillingEvent(ctx context.Context, event stripe.Event, account repository.ResellerConnectAccount) error {
	customer, subscription, err := stripeEventReferences(event)
	if err != nil || customer == "" || subscription == "" {
		return err
	}
	store := s.store.Billing()
	id, err := store.ByStripeCustomerAccount(ctx, customer, account.StripeAccountID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	resellerID, err := s.store.Resellers().ResellerIDForTenant(ctx, id)
	if err != nil {
		return err
	}
	if resellerID != account.ResellerID {
		return nil
	}
	return s.store.Plans().WithCatalogTransaction(ctx, func(ctx context.Context) error {
		return s.store.WithDatabaseTransaction(ctx, id, func(ctx context.Context) error {
			if err := s.requireTenantMutation(ctx, id); err != nil {
				if errors.Is(err, repository.ErrTenantDeletionConflict) {
					return nil
				}
				return err
			}
			state, err := store.StripeState(ctx, id)
			if err != nil || state.CustomerID != customer || state.StripeAccountID != account.StripeAccountID {
				return err
			}
			bound := state.Provider == "stripe" && state.SubscriptionID == subscription
			if !bound && (state.CheckoutKey == "" || state.SubscriptionID == subscription) {
				return nil
			}
			sub, err := s.stripe().RetrieveSubscriptionOnAccount(ctx, account.StripeAccountID, subscription)
			if err != nil {
				return err
			}
			if sub.Customer == nil || sub.Customer.ID != customer {
				return nil
			}
			if !bound && sub.Metadata[billing.CheckoutMetadata] != state.CheckoutKey {
				return nil
			}
			if sub.Items != nil && !sub.Items.HasMore && len(sub.Items.Data) == 1 && sub.Items.Data[0].Price != nil {
				plan, planErr := s.store.Plans().ByStripePrice(ctx, sub.Items.Data[0].Price.ID)
				if planErr == nil {
					owner, ownerErr := s.store.Resellers().PlanByID(ctx, account.ResellerID, plan.ID)
					if ownerErr != nil || owner.ID != plan.ID {
						return nil
					}
				}
			}
			return s.applyStripeSubscription(ctx, state, sub, bound, time.Now())
		})
	})
}

func (s *Server) startConnectCheckout(ctx context.Context, user repository.User, tenantID, planID int64, account repository.ResellerConnectAccount, branding repository.ResellerBranding) (string, error) {
	store := s.store.Billing()
	var key string
	err := s.store.WithDatabaseTransaction(ctx, tenantID, func(ctx context.Context) error {
		if err := s.requireTenantMutation(ctx, tenantID); err != nil {
			return mailRequestError{http.StatusConflict, "customer deletion is in progress"}
		}
		state, err := store.StripeState(ctx, tenantID)
		if err != nil {
			return err
		}
		plan, err := s.store.Resellers().PlanByID(ctx, account.ResellerID, planID)
		if err != nil {
			return mailRequestError{http.StatusNotFound, "plan not found"}
		}
		if !plan.Active || plan.StripePriceID == "" {
			return mailRequestError{http.StatusConflict, "plan is unavailable for checkout"}
		}
		if err := s.stripe().ValidatePriceOnAccount(ctx, account.StripeAccountID, plan); err != nil {
			return err
		}
		now := time.Now()
		if state.CheckoutUntil > now.Unix() {
			if state.CheckoutPlan != planID {
				return mailRequestError{http.StatusConflict, "another checkout is pending"}
			}
			key = state.CheckoutKey
			return nil
		}
		if state.CustomerID != "" && state.StripeAccountID == account.StripeAccountID {
			open, err := s.stripe().HasOpenSubscriptionOnAccount(ctx, account.StripeAccountID, state.CustomerID)
			if err != nil {
				return err
			}
			if open {
				return mailRequestError{http.StatusConflict, "manage the existing subscription in the customer portal"}
			}
		}
		key = rand.Text()
		state.CheckoutKey, state.CheckoutPlan, state.CheckoutUntil = key, planID, now.Add(2*time.Hour).Unix()
		state.StripeAccountID = account.StripeAccountID
		if err := store.SaveStripeState(ctx, state); err != nil {
			return err
		}
		return s.recordStripeChange(ctx, tenantID, user.ID, user.Role, "billing.checkout.reserved", now, map[string]int64{
			"plan_id": planID, "expires_at": state.CheckoutUntil,
		})
	})
	if err != nil {
		return "", err
	}
	var destination string
	err = s.store.WithDatabaseTransaction(ctx, tenantID, func(ctx context.Context) error {
		state, err := store.StripeState(ctx, tenantID)
		if err != nil {
			return err
		}
		if state.CheckoutKey != key || state.CheckoutUntil <= time.Now().Unix() {
			return mailRequestError{http.StatusConflict, "checkout was superseded"}
		}
		plan, err := s.store.Resellers().PlanByID(ctx, account.ResellerID, state.CheckoutPlan)
		if err != nil {
			return err
		}
		if state.CustomerID == "" || state.StripeAccountID != account.StripeAccountID {
			state.CustomerID, err = s.stripe().CustomerOnAccount(ctx, account.StripeAccountID, key)
			if err != nil {
				return err
			}
			state.StripeAccountID = account.StripeAccountID
			if err := store.SaveStripeState(ctx, state); err != nil {
				return err
			}
			if err := s.recordStripeChange(ctx, tenantID, user.ID, user.Role, "billing.customer.linked", time.Now(), struct{}{}); err != nil {
				return err
			}
		}
		destination, err = s.stripe().CheckoutOnAccount(ctx, account.StripeAccountID, state, plan.StripePriceID, branding.ApplicationFeeBPS)
		return err
	})
	return destination, err
}
