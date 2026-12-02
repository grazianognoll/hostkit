package api

import (
	"context"
	"errors"
	"net/http"
	"time"

	stripe "github.com/stripe/stripe-go/v87"
)

type billingTaxID struct {
	Type   string `json:"type"`
	Value  string `json:"value"`
	Status string `json:"status"`
}

type billingDiscount struct {
	Name       string  `json:"name"`
	PercentOff float64 `json:"percent_off"`
	AmountOff  int64   `json:"amount_off"`
	Currency   string  `json:"currency"`
	EndsAt     int64   `json:"ends_at"`
}

func (s *Server) handleStripeDetails(w http.ResponseWriter, r *http.Request) {
	if s.cfg.Stripe == nil {
		http.NotFound(w, r)
		return
	}
	user := principalFromContext(r.Context()).User
	if user.TenantID == nil || principalFromContext(r.Context()).Session.Impersonate {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "direct tenant session required"})
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	taxIDs := []billingTaxID{}
	discounts := []billingDiscount{}
	err := s.store.WithDatabaseTransaction(ctx, *user.TenantID, func(ctx context.Context) error {
		state, err := s.store.Billing().StripeState(ctx, *user.TenantID)
		if err != nil || state.CustomerID == "" {
			return err
		}
		for id, err := range s.cfg.Stripe.Client.V1TaxIDs.List(ctx, &stripe.TaxIDListParams{Customer: stripe.String(state.CustomerID)}).All(ctx) {
			if err != nil {
				return err
			}
			if id.Customer != nil && id.Customer.ID != state.CustomerID {
				return errors.New("unexpected tax ID customer")
			}
			item := billingTaxID{Type: string(id.Type), Value: id.Value}
			if id.Verification != nil {
				item.Status = string(id.Verification.Status)
			}
			taxIDs = append(taxIDs, item)
		}
		if state.SubscriptionID == "" || state.Provider != "stripe" {
			return nil
		}
		sub, err := s.ownedStripeSubscription(ctx, state.CustomerID, state.SubscriptionID, true)
		if err != nil {
			return err
		}
		if sub.Status == stripe.SubscriptionStatusCanceled || sub.Status == stripe.SubscriptionStatusIncompleteExpired {
			return nil
		}
		for _, d := range sub.Discounts {
			if d == nil || d.Deleted || d.Source == nil || d.Source.Coupon == nil || (d.End > 0 && d.End <= time.Now().Unix()) {
				continue
			}
			c := d.Source.Coupon
			discounts = append(discounts, billingDiscount{c.Name, c.PercentOff, c.AmountOff, string(c.Currency), d.End})
		}
		return nil
	})
	if !writeStripeError(w, err) {
		writeJSON(w, http.StatusOK, map[string]any{"tax_ids": taxIDs, "discounts": discounts})
	}
}

func (s *Server) ownedStripeSubscription(ctx context.Context, customer, subscription string, expand bool) (*stripe.Subscription, error) {
	p := &stripe.SubscriptionRetrieveParams{}
	if expand {
		p.AddExpand("discounts.source.coupon")
	}
	sub, err := s.cfg.Stripe.Client.V1Subscriptions.Retrieve(ctx, subscription, p)
	if err != nil {
		return nil, err
	}
	if sub.ID != subscription || sub.Customer == nil || sub.Customer.ID != customer {
		return nil, mailRequestError{http.StatusConflict, "Stripe subscription could not be verified for this customer"}
	}
	return sub, nil
}
