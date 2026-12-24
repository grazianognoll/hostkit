package billing

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/emanuele/hostkit/backend/internal/storage/repository"
	stripe "github.com/stripe/stripe-go/v87"
)

const CheckoutMetadata = "hostkit_checkout"

var ErrPriceMismatch = errors.New("Stripe price does not match the fixed recurring plan")

type StripeConfig struct {
	SecretKey, WebhookSecret, ConnectWebhookSecret, PublishableKey, SuccessURL, CancelURL string
	Grace                                                                                 time.Duration
	AutomaticTax, AllowPromotionCodes                                                     bool
	TaxRateIDs                                                                            []string
}

type Stripe struct {
	Client *stripe.Client
	StripeConfig
}

var taxRateID = regexp.MustCompile(`^txr_[A-Za-z0-9]{1,120}$`)

func NewStripe(cfg StripeConfig) (*Stripe, error) {
	if strings.TrimSpace(cfg.SecretKey) == "" || strings.TrimSpace(cfg.WebhookSecret) == "" {
		return nil, errors.New("Stripe secret key and webhook secret are required")
	}
	if cfg.PublishableKey != "" && !strings.HasPrefix(cfg.PublishableKey, "pk_") {
		return nil, errors.New("invalid Stripe publishable key")
	}
	if cfg.AutomaticTax && len(cfg.TaxRateIDs) > 0 {
		return nil, errors.New("automatic tax and manual tax rates are mutually exclusive")
	}
	for _, id := range cfg.TaxRateIDs {
		if !taxRateID.MatchString(id) {
			return nil, errors.New("invalid Stripe tax rate ID")
		}
	}
	if cfg.Grace == 0 {
		cfg.Grace = 7 * 24 * time.Hour
	}
	if cfg.Grace < time.Second {
		return nil, errors.New("invalid Stripe grace period")
	}
	for _, raw := range []string{cfg.SuccessURL, cfg.CancelURL} {
		u, err := url.Parse(raw)
		if err != nil || u.Hostname() == "" || u.User != nil || (u.Scheme != "https" && (u.Scheme != "http" || !localBillingHost(u.Hostname()))) {
			return nil, errors.New("Stripe return URLs must use HTTPS or loopback HTTP")
		}
	}
	backend := stripe.GetBackendWithConfig(stripe.APIBackend, &stripe.BackendConfig{
		HTTPClient:        &http.Client{Timeout: 8 * time.Second},
		MaxNetworkRetries: stripe.Int64(1),
		LeveledLogger:     &stripe.LeveledLogger{Level: stripe.LevelNull},
	})
	return &Stripe{stripe.NewClient(cfg.SecretKey, stripe.WithBackends(&stripe.Backends{API: backend})), cfg}, nil
}

func localBillingHost(host string) bool {
	return host == "localhost" || host == "127.0.0.1" || host == "::1"
}

func RecurringInterval(interval string) string {
	switch interval {
	case "monthly":
		return "month"
	case "yearly":
		return "year"
	default:
		return ""
	}
}

func (s *Stripe) Customer(ctx context.Context, key string) (string, error) {
	p := &stripe.CustomerCreateParams{}
	p.SetIdempotencyKey("hostkit-customer-" + key)
	customer, err := s.Client.V1Customers.Create(ctx, p)
	if err != nil {
		return "", err
	}
	if customer.ID == "" {
		return "", errors.New("Stripe returned no customer ID")
	}
	return customer.ID, nil
}

func (s *Stripe) Checkout(ctx context.Context, b repository.StripeState, price string) (string, error) {
	p := &stripe.CheckoutSessionCreateParams{
		Customer:         stripe.String(b.CustomerID),
		Mode:             stripe.String("subscription"),
		SuccessURL:       stripe.String(s.SuccessURL),
		CancelURL:        stripe.String(s.CancelURL),
		ExpiresAt:        stripe.Int64(b.CheckoutUntil),
		Metadata:         map[string]string{CheckoutMetadata: b.CheckoutKey},
		LineItems:        []*stripe.CheckoutSessionCreateLineItemParams{{Price: stripe.String(price), Quantity: stripe.Int64(1)}},
		SubscriptionData: &stripe.CheckoutSessionCreateSubscriptionDataParams{Metadata: map[string]string{CheckoutMetadata: b.CheckoutKey}},
	}
	p.BillingAddressCollection = stripe.String("required")
	p.TaxIDCollection = &stripe.CheckoutSessionCreateTaxIDCollectionParams{Enabled: stripe.Bool(true)}
	p.CustomerUpdate = &stripe.CheckoutSessionCreateCustomerUpdateParams{Address: stripe.String("auto"), Name: stripe.String("auto")}
	p.AllowPromotionCodes = stripe.Bool(s.AllowPromotionCodes)
	if s.AutomaticTax {
		p.AutomaticTax = &stripe.CheckoutSessionCreateAutomaticTaxParams{Enabled: stripe.Bool(true)}
	}
	for _, rate := range s.TaxRateIDs {
		p.LineItems[0].TaxRates = append(p.LineItems[0].TaxRates, stripe.String(rate))
	}
	p.SetIdempotencyKey("hostkit-checkout-" + b.CheckoutKey)
	session, err := s.Client.V1CheckoutSessions.Create(ctx, p)
	if err != nil {
		return "", err
	}
	return hostedURL(session.URL)
}

func (s *Stripe) Portal(ctx context.Context, customer, key string) (string, error) {
	p := &stripe.BillingPortalSessionCreateParams{Customer: stripe.String(customer), ReturnURL: stripe.String(s.CancelURL)}
	p.SetIdempotencyKey("hostkit-portal-" + key)
	session, err := s.Client.V1BillingPortalSessions.Create(ctx, p)
	if err != nil {
		return "", err
	}
	return hostedURL(session.URL)
}

func hostedURL(raw string) (string, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil {
		return "", errors.New("Stripe returned an invalid hosted URL")
	}
	return raw, nil
}

func (s *Stripe) HasOpenSubscription(ctx context.Context, customer string) (bool, error) {
	p := &stripe.SubscriptionListParams{Customer: stripe.String(customer), Status: stripe.String("all")}
	for sub, err := range s.Client.V1Subscriptions.List(ctx, p).All(ctx) {
		if err != nil {
			return false, err
		}
		if sub.Status != stripe.SubscriptionStatusCanceled && sub.Status != stripe.SubscriptionStatusIncompleteExpired {
			return true, nil
		}
	}
	return false, nil
}

func (s *Stripe) ValidatePrice(ctx context.Context, plan repository.Plan) error {
	price, err := s.Client.V1Prices.Retrieve(ctx, plan.StripePriceID, nil)
	if err != nil {
		return err
	}
	if price.ID != plan.StripePriceID || !price.Active || price.Recurring == nil ||
		string(price.Recurring.Interval) != RecurringInterval(plan.Interval) || price.Recurring.IntervalCount != 1 ||
		price.Recurring.UsageType != stripe.PriceRecurringUsageTypeLicensed || price.UnitAmount != plan.PriceCents ||
		string(price.Currency) != strings.ToLower(plan.Currency) || price.BillingScheme != stripe.PriceBillingSchemePerUnit ||
		price.CustomUnitAmount != nil || price.TransformQuantity != nil {
		return ErrPriceMismatch
	}
	return nil
}

func (s *Stripe) SyncPlan(ctx context.Context, plan repository.Plan, key string) (string, error) {
	// An explicit product ID allows recovery even after Stripe prunes idempotency keys.
	hash := sha256.Sum256(fmt.Appendf(nil, "%s:%q:%s:%s:%d", key, plan.Name, plan.Currency, plan.Interval, plan.PriceCents))
	productID := fmt.Sprintf("hostkit_%x", hash[:])
	p := &stripe.ProductCreateParams{
		ID:   stripe.String(productID),
		Name: stripe.String(plan.Name),
		DefaultPriceData: &stripe.ProductCreateDefaultPriceDataParams{
			Currency:   stripe.String(strings.ToLower(plan.Currency)),
			UnitAmount: stripe.Int64(plan.PriceCents),
			Recurring:  &stripe.ProductCreateDefaultPriceDataRecurringParams{Interval: stripe.String(RecurringInterval(plan.Interval))},
		},
	}
	p.SetIdempotencyKey(productID)
	product, err := s.Client.V1Products.Create(ctx, p)
	if err != nil {
		var stripeErr *stripe.Error
		if !errors.As(err, &stripeErr) || stripeErr.Code != stripe.ErrorCodeResourceAlreadyExists {
			return "", err
		}
		product, err = s.Client.V1Products.Retrieve(ctx, productID, nil)
		if err != nil {
			return "", err
		}
	}
	if product.DefaultPrice == nil || product.DefaultPrice.ID == "" {
		return "", errors.New("Stripe returned no default price")
	}
	plan.StripePriceID = product.DefaultPrice.ID
	return plan.StripePriceID, s.ValidatePrice(ctx, plan)
}

// CancelTenantSubscription verifies the customer association before changing billing.
func (s *Stripe) CancelTenantSubscription(ctx context.Context, state repository.StripeState, atPeriodEnd bool) error {
	if state.CustomerID == "" {
		return errors.New("Stripe subscription customer is missing")
	}
	if state.CheckoutKey != "" {
		params := &stripe.CheckoutSessionListParams{Customer: stripe.String(state.CustomerID), Status: stripe.String("open")}
		for session, err := range s.Client.V1CheckoutSessions.List(ctx, params).All(ctx) {
			if err != nil {
				return err
			}
			if session.Customer == nil || session.Customer.ID != state.CustomerID || session.Mode != stripe.CheckoutSessionModeSubscription {
				continue
			}
			// Older HostKit sessions carried the key on their subscription
			// only. Their exact reserved expiration identifies the checkout.
			key := session.Metadata[CheckoutMetadata]
			if key != state.CheckoutKey && (key != "" || session.ExpiresAt != state.CheckoutUntil) {
				continue
			}
			if _, err = s.Client.V1CheckoutSessions.Expire(ctx, session.ID, nil); err != nil {
				return err
			}
		}
		paramsSub := &stripe.SubscriptionListParams{Customer: stripe.String(state.CustomerID), Status: stripe.String("all")}
		for sub, err := range s.Client.V1Subscriptions.List(ctx, paramsSub).All(ctx) {
			if err != nil {
				return err
			}
			if sub.ID != state.SubscriptionID && sub.Metadata[CheckoutMetadata] == state.CheckoutKey {
				if err := s.cancelOwnedSubscription(ctx, state.CustomerID, sub, atPeriodEnd); err != nil {
					return err
				}
			}
		}
	}
	if state.SubscriptionID == "" {
		return nil
	}
	sub, err := s.Client.V1Subscriptions.Retrieve(ctx, state.SubscriptionID, nil)
	if err != nil {
		return err
	}
	if sub.ID != state.SubscriptionID {
		return errors.New("Stripe returned a different subscription")
	}
	return s.cancelOwnedSubscription(ctx, state.CustomerID, sub, atPeriodEnd)
}

func (s *Stripe) cancelOwnedSubscription(ctx context.Context, customer string, sub *stripe.Subscription, atPeriodEnd bool) error {
	if sub.Customer == nil || sub.Customer.ID != customer {
		return errors.New("Stripe subscription does not match the tenant customer")
	}
	if sub.Status == stripe.SubscriptionStatusCanceled || sub.Status == stripe.SubscriptionStatusIncompleteExpired {
		return nil
	}
	if atPeriodEnd {
		if sub.CancelAtPeriodEnd {
			return nil
		}
		_, err := s.Client.V1Subscriptions.Update(ctx, sub.ID, &stripe.SubscriptionUpdateParams{CancelAtPeriodEnd: stripe.Bool(true)})
		return err
	}
	_, err := s.Client.V1Subscriptions.Cancel(ctx, sub.ID, nil)
	return err
}
