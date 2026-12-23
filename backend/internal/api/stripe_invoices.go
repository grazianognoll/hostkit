package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"time"

	"github.com/emanuele/hostkit/backend/internal/notify"
	"github.com/emanuele/hostkit/backend/internal/storage/repository"
	stripe "github.com/stripe/stripe-go/v87"
)

var stripeInvoiceID = regexp.MustCompile(`^in_[A-Za-z0-9]{1,120}$`)

func invoiceLink(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.User != nil || len(raw) > 4096 {
		return ""
	}
	switch u.Host {
	case "invoice.stripe.com", "pay.stripe.com", "billing.stripe.com":
		return raw
	default:
		return ""
	}
}

func cachedInvoice(tenant int64, invoice *stripe.Invoice) repository.StripeInvoice {
	item := repository.StripeInvoice{
		ID: invoice.ID, TenantID: tenant, Number: invoice.Number, Created: invoice.Created,
		PeriodStart: invoice.PeriodStart, PeriodEnd: invoice.PeriodEnd, Status: string(invoice.Status),
		Subtotal: invoice.Subtotal, Total: invoice.Total, Currency: string(invoice.Currency),
		HostedURL: invoiceLink(invoice.HostedInvoiceURL), PDF: invoiceLink(invoice.InvoicePDF),
	}
	for _, tax := range invoice.TotalTaxes {
		if tax != nil {
			item.Tax += tax.Amount
		}
	}
	for _, discount := range invoice.TotalDiscountAmounts {
		if discount != nil {
			item.Discount += discount.Amount
		}
	}
	return item
}

func (s *Server) syncInvoiceEvent(ctx context.Context, event stripe.Event) error {
	switch event.Type {
	case "invoice.created", "invoice.finalized", "invoice.paid", "invoice.payment_failed", "invoice.voided", "invoice.marked_uncollectible", "invoice.updated":
	default:
		return nil
	}
	var ref stripe.Invoice
	if err := json.Unmarshal(event.Data.Raw, &ref); err != nil {
		return err
	}
	if ref.Customer == nil || !stripeInvoiceID.MatchString(ref.ID) {
		return nil
	}
	store := s.store.Billing()
	tenant, err := store.ByStripeCustomer(ctx, ref.Customer.ID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	return s.store.WithDatabaseTransaction(ctx, tenant, func(ctx context.Context) error {
		if err := s.requireTenantMutation(ctx, tenant); err != nil {
			if errors.Is(err, repository.ErrTenantDeletionConflict) {
				return nil
			}
			return err
		}
		state, err := store.StripeState(ctx, tenant)
		if err != nil || state.CustomerID != ref.Customer.ID {
			return err
		}
		fresh, err := store.ClaimStripeEvent(ctx, "invoice:"+event.ID, time.Now().Unix())
		if err != nil || !fresh {
			return err
		}
		// Stripe invoices have no revision field. Read the current invoice while
		// holding the same tenant lock used by resync and customer binding.
		invoice, err := s.cfg.Stripe.Client.V1Invoices.Retrieve(ctx, ref.ID, nil)
		if err != nil {
			var upstream *stripe.Error
			if errors.As(err, &upstream) && upstream.Code == stripe.ErrorCodeResourceMissing {
				return nil
			}
			return err
		}
		if invoice.ID != ref.ID || invoice.Customer == nil || invoice.Customer.ID != state.CustomerID {
			return errors.New("Stripe invoice does not belong to customer")
		}
		item := cachedInvoice(tenant, invoice)
		if err := store.SaveStripeInvoice(ctx, state.CustomerID, time.Now().UnixNano(), item); err != nil {
			return err
		}
		if s.cfg.Notifications != nil && (event.Type == "invoice.paid" || event.Type == "invoice.payment_failed") {
			// Subscription events processed before the invoice cache existed already
			// queued their notification under the legacy key.
			legacy, err := store.StripeEventClaimed(ctx, event.ID)
			if err != nil || legacy {
				return err
			}
			switch event.Type {
			case "invoice.paid":
				if invoice.Status != stripe.InvoiceStatusPaid {
					return nil
				}
				return s.cfg.Notifications.EnqueueTenant(ctx, item.ID, notify.InvoicePaid, tenant, notify.Params{Link: item.HostedURL})
			case "invoice.payment_failed":
				if invoice.Status == stripe.InvoiceStatusOpen {
					return s.cfg.Notifications.EnqueueTenant(ctx, item.ID+":"+strconv.FormatInt(invoice.AttemptCount, 10), notify.PaymentFailed, tenant, notify.Params{Link: item.HostedURL})
				}
			}
		}
		return nil
	})
}

func billingOffset(r *http.Request) (int, error) {
	value := r.URL.Query().Get("offset")
	if value == "" {
		return 0, nil
	}
	offset, err := strconv.Atoi(value)
	if err != nil || offset < 0 || offset > 1_000_000 {
		return 0, mailRequestError{http.StatusBadRequest, "invalid offset"}
	}
	return offset, nil
}

func (s *Server) handleStripeInvoices(w http.ResponseWriter, r *http.Request) {
	if s.cfg.Stripe == nil && s.cfg.PaymentGateway == nil {
		http.NotFound(w, r)
		return
	}
	if r.Method != GET && r.Method != POST && r.Method != http.MethodHead {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	ctx := r.Context()
	w.Header().Set("Cache-Control", "no-store")
	user := principalFromContext(ctx).User
	var tenant int64
	if user.Role == repository.RoleClient {
		if user.TenantID == nil || *user.TenantID < 1 {
			writeJSON(w, http.StatusForbidden, map[string]string{"error": "tenant required"})
			return
		}
		tenant = *user.TenantID
	} else if user.Role != repository.RoleAdmin {
		w.WriteHeader(http.StatusForbidden)
		return
	} else if value := r.PathValue("tenant"); value != "" {
		var err error
		tenant, err = strconv.ParseInt(value, 10, 64)
		if err != nil || tenant < 1 {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid tenant ID"})
			return
		}
		if _, err := s.store.Tenants().ByID(ctx, tenant); writePlanError(w, err) {
			return
		}
	}
	if r.Method == http.MethodPost {
		if s.cfg.Stripe == nil {
			http.NotFound(w, r)
			return
		}
		_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(95 * time.Second))
		ctx, cancel := context.WithTimeout(ctx, 90*time.Second)
		defer cancel()
		count := 0
		err := s.store.WithDatabaseTransaction(ctx, tenant, func(ctx context.Context) error {
			if err := s.requireTenantMutation(ctx, tenant); err != nil {
				return err
			}
			state, err := s.store.Billing().StripeState(ctx, tenant)
			if err != nil {
				return err
			}
			if state.CustomerID == "" {
				return mailRequestError{http.StatusConflict, "no Stripe customer"}
			}
			params := &stripe.InvoiceListParams{Customer: stripe.String(state.CustomerID)}
			params.Limit = stripe.Int64(100)
			for invoice, err := range s.cfg.Stripe.Client.V1Invoices.List(ctx, params).All(ctx) {
				if err != nil {
					return err
				}
				if !stripeInvoiceID.MatchString(invoice.ID) || invoice.Customer == nil || invoice.Customer.ID != state.CustomerID {
					return errors.New("Stripe invoice does not belong to customer")
				}
				if err := s.store.Billing().SaveStripeInvoice(ctx, state.CustomerID, time.Now().UnixNano(), cachedInvoice(tenant, invoice)); err != nil {
					return err
				}
				count++
			}
			return s.auditStripe(ctx, tenant, user.ID, user.Role, "billing.invoices.resynced", "{}")
		})
		if !writeStripeError(w, err) {
			writeJSON(w, http.StatusOK, map[string]int{"synced": count})
		}
		return
	}
	offset, err := billingOffset(r)
	if writePlanError(w, err) {
		return
	}
	var items []repository.StripeInvoice
	if s.cfg.PaymentGateway != nil {
		items, err = s.gatewayInvoices(ctx, tenant)
	} else {
		items, err = s.store.Billing().StripeInvoices(ctx, tenant, offset, 51)
	}
	if writePlanError(w, err) {
		return
	}
	var next *int
	if len(items) > 50 {
		value := offset + 50
		next = &value
		items = items[:50]
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items, "next_offset": next})
}
