package api

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/emanuele/hostkit/backend/internal/billing"
	"github.com/emanuele/hostkit/backend/internal/storage/repository"
)

func (s *Server) hostedBillingEnabled() bool {
	return s.stripe() != nil || s.cfg.PaymentGateway != nil
}

func (s *Server) startGatewayCheckout(ctx context.Context, user repository.User, tenantID, planID int64) (string, error) {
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
		plan, err := s.store.Plans().ByID(ctx, planID)
		if err != nil {
			return err
		}
		if !plan.Active || plan.PriceCents < 1 {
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
		key = rand.Text()
		state.CheckoutKey, state.CheckoutPlan, state.CheckoutUntil = key, planID, now.Add(2*time.Hour).Unix()
		return store.SaveStripeState(ctx, state)
	})
	if err != nil {
		return "", err
	}
	plan, err := s.store.Plans().ByID(ctx, planID)
	if err != nil {
		return "", err
	}
	email, _ := s.store.Notifications().Contact(ctx, user.ID)
	invoice, err := s.cfg.PaymentGateway.Checkout(ctx, billing.CheckoutRequest{
		TenantID: tenantID, PlanID: plan.ID, PlanName: plan.Name, AmountCents: plan.PriceCents, Currency: plan.Currency,
		CustomerEmail: email, CustomerName: user.Username, IdempotencyKey: key,
	})
	if err != nil {
		return "", err
	}
	err = s.store.WithDatabaseTransaction(ctx, tenantID, func(ctx context.Context) error {
		state, err := store.StripeState(ctx, tenantID)
		if err != nil {
			return err
		}
		if state.CustomerID == "" {
			state.CustomerID = "pg-" + strconv.FormatInt(tenantID, 10)
		}
		state.SubscriptionID = invoice.ID
		state.Provider = "payment_gateway"
		state.Status = billing.MapGatewayStatus(invoice.Status)
		return store.SaveStripeState(ctx, state)
	})
	return invoice.PaymentURL, err
}

func (s *Server) handleGatewayWebhook(w http.ResponseWriter, r *http.Request) {
	if s.cfg.PaymentGateway == nil {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, s.cfg.MaxBodyBytes))
	if err != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	if err := billing.VerifyGatewaySignature(body, r.Header.Get("X-Neonix-Signature"), r.Header.Get("X-Neonix-Timestamp"), s.cfg.PaymentGateway.WebhookSecret, time.Now()); err != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	event, err := billing.ParseGatewayEvent(body)
	if err != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	if err := s.processGatewayEvent(ctx, event); err != nil {
		slog.Warn("payment gateway webhook processing failed", "event_id", event.ID, "error", err)
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) processGatewayEvent(ctx context.Context, event billing.GatewayEvent) error {
	invoice, err := s.cfg.PaymentGateway.Invoice(ctx, event.InvoiceID)
	if err != nil {
		return err
	}
	if invoice.ID == "" || invoice.ID != event.InvoiceID {
		return errors.New("payment gateway invoice mismatch")
	}
	tenantID, err := s.store.Billing().BySubscriptionID(ctx, invoice.ID)
	if err != nil {
		return err
	}
	if tenantID < 1 {
		return nil
	}
	state, err := s.store.Billing().StripeState(ctx, tenantID)
	if err != nil {
		return err
	}
	if state.SubscriptionID != "" && state.SubscriptionID != invoice.ID {
		return errors.New("payment gateway invoice is not bound to this tenant")
	}
	planID := state.CheckoutPlan
	if planID < 1 {
		planID = billing.MetadataInt(invoice.Metadata, "plan_id")
	}
	if planID > 0 {
		plan, planErr := s.store.Plans().ByID(ctx, planID)
		if planErr != nil {
			return planErr
		}
		if parseMoneyCents(invoice.Total) != plan.PriceCents {
			return errors.New("payment gateway invoice amount mismatch")
		}
	}
	if event.Event == "invoice.paid" && billing.MapGatewayStatus(invoice.Status) != "active" {
		return errors.New("payment gateway invoice is not paid")
	}
	if event.Status == "" {
		event.Status = invoice.Status
	}
	return s.store.Plans().WithCatalogTransaction(ctx, func(ctx context.Context) error {
		return s.store.WithDatabaseTransaction(ctx, tenantID, func(ctx context.Context) error {
			if err := s.requireTenantMutation(ctx, tenantID); err != nil {
				if errors.Is(err, repository.ErrTenantDeletionConflict) {
					return nil
				}
				return err
			}
			now := time.Now()
			fresh, err := s.store.Billing().ClaimGatewayEvent(ctx, event.ID, now.Unix())
			if err != nil || !fresh {
				return err
			}
			state, err := s.store.Billing().StripeState(ctx, tenantID)
			if err != nil {
				return err
			}
			previous := state
			state.Provider = "payment_gateway"
			state.SubscriptionID = invoice.ID
			if state.CustomerID == "" {
				state.CustomerID = "pg-" + strconv.FormatInt(tenantID, 10)
			}
			state.Status = billing.MapGatewayEvent(event.Event, invoice.Status)
			checkoutPlan := state.CheckoutPlan
			state.CheckoutKey, state.CheckoutPlan, state.CheckoutUntil = "", 0, 0
			updateStripeGrace(&state, previous, now, s.cfg.PaymentGateway.Grace)
			if checkoutPlan > 0 && (state.Status == "active" || state.Status == "trialing") {
				if err := s.store.Plans().Assign(ctx, tenantID, checkoutPlan); err != nil && !errors.Is(err, sql.ErrNoRows) {
					return err
				}
			}
			if err := s.store.Billing().SaveStripeState(ctx, state); err != nil {
				return err
			}
			if state.Status == "active" || state.Status == "trialing" {
				if err := s.activatePaidTenant(ctx, tenantID); err != nil {
					return err
				}
			}
			return s.reconcileStripeTenant(ctx, state, now)
		})
	})
}

func (s *Server) activatePaidTenant(ctx context.Context, tenantID int64) error {
	tenant, err := s.store.Tenants().ByID(ctx, tenantID)
	if err != nil {
		return err
	}
	if tenant.Status != "pending_payment" {
		return nil
	}
	return s.store.Tenants().ConfirmServiceStatus(ctx, tenantID, tenant.ServiceStatusJobID, "provisioning")
}

func (s *Server) gatewayInvoices(ctx context.Context, tenant int64) ([]repository.StripeInvoice, error) {
	items, err := s.cfg.PaymentGateway.Invoices(ctx, tenant)
	if err != nil {
		return nil, err
	}
	out := make([]repository.StripeInvoice, 0, len(items))
	for _, item := range items {
		cents := parseMoneyCents(item.Total)
		out = append(out, repository.StripeInvoice{
			ID: item.ID, TenantID: tenant, Number: item.ShortCode, Status: item.Status,
			Total: cents, Subtotal: cents, Currency: strings.ToLower(item.Currency),
			HostedURL: item.PaymentURL,
		})
	}
	return out, nil
}

func parseMoneyCents(value string) int64 {
	value = strings.TrimSpace(value)
	if value == "" {
		return 0
	}
	major, minor, ok := strings.Cut(value, ".")
	whole, _ := strconv.ParseInt(major, 10, 64)
	if !ok {
		return whole * 100
	}
	if len(minor) == 1 {
		minor += "0"
	}
	if len(minor) > 2 {
		minor = minor[:2]
	}
	frac, _ := strconv.ParseInt(minor, 10, 64)
	if whole < 0 {
		return whole*100 - frac
	}
	return whole*100 + frac
}
