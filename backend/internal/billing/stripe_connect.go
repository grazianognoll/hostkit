package billing

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"strings"

	"github.com/emanuele/hostkit/backend/internal/storage/repository"
	stripe "github.com/stripe/stripe-go/v87"
)

func (s *Stripe) ConnectEnabled() bool {
	return s != nil && strings.TrimSpace(s.ConnectWebhookSecret) != ""
}

func (s *Stripe) CreateExpressAccount(ctx context.Context, resellerID, displayName string) (string, error) {
	p := &stripe.AccountCreateParams{
		Type: stripe.String("express"),
		Capabilities: &stripe.AccountCreateCapabilitiesParams{
			CardPayments: &stripe.AccountCreateCapabilitiesCardPaymentsParams{Requested: stripe.Bool(true)},
			Transfers:    &stripe.AccountCreateCapabilitiesTransfersParams{Requested: stripe.Bool(true)},
		},
		Metadata: map[string]string{"hostkit_reseller_id": resellerID},
	}
	if strings.TrimSpace(displayName) != "" {
		p.BusinessProfile = &stripe.AccountCreateBusinessProfileParams{Name: stripe.String(displayName)}
	}
	p.SetIdempotencyKey("hostkit-connect-account-" + resellerID)
	account, err := s.Client.V1Accounts.Create(ctx, p)
	if err != nil {
		return "", err
	}
	if account.ID == "" || !strings.HasPrefix(account.ID, "acct_") {
		return "", errors.New("Stripe returned no connected account ID")
	}
	return account.ID, nil
}

func (s *Stripe) RetrieveAccount(ctx context.Context, accountID string) (*stripe.Account, error) {
	account, err := s.Client.V1Accounts.GetByID(ctx, accountID, nil)
	if err != nil {
		return nil, err
	}
	if account.ID != accountID {
		return nil, errors.New("Stripe returned a different connected account")
	}
	return account, nil
}

func (s *Stripe) CreateAccountLink(ctx context.Context, accountID, refreshURL, returnURL string) (string, error) {
	p := &stripe.AccountLinkCreateParams{
		Account:    stripe.String(accountID),
		RefreshURL: stripe.String(refreshURL),
		ReturnURL:  stripe.String(returnURL),
		Type:       stripe.String(string(stripe.AccountLinkTypeAccountOnboarding)),
	}
	link, err := s.Client.V1AccountLinks.Create(ctx, p)
	if err != nil {
		return "", err
	}
	return hostedURL(link.URL)
}

func (s *Stripe) CreateLoginLink(ctx context.Context, accountID string) (string, error) {
	link, err := s.Client.V1LoginLinks.Create(ctx, &stripe.LoginLinkCreateParams{Account: stripe.String(accountID)})
	if err != nil {
		return "", err
	}
	return hostedURL(link.URL)
}

func (s *Stripe) CustomerOnAccount(ctx context.Context, accountID, key string) (string, error) {
	p := &stripe.CustomerCreateParams{}
	p.SetStripeAccount(accountID)
	p.SetIdempotencyKey("hostkit-connect-customer-" + accountID + "-" + key)
	customer, err := s.Client.V1Customers.Create(ctx, p)
	if err != nil {
		return "", err
	}
	if customer.ID == "" {
		return "", errors.New("Stripe returned no customer ID")
	}
	return customer.ID, nil
}

func (s *Stripe) CheckoutOnAccount(ctx context.Context, accountID string, b repository.StripeState, price string, feeBPS int64) (string, error) {
	p := &stripe.CheckoutSessionCreateParams{
		Customer:   stripe.String(b.CustomerID),
		Mode:       stripe.String("subscription"),
		SuccessURL: stripe.String(s.SuccessURL),
		CancelURL:  stripe.String(s.CancelURL),
		ExpiresAt:  stripe.Int64(b.CheckoutUntil),
		Metadata:   map[string]string{CheckoutMetadata: b.CheckoutKey, "hostkit_reseller_account": accountID},
		LineItems:  []*stripe.CheckoutSessionCreateLineItemParams{{Price: stripe.String(price), Quantity: stripe.Int64(1)}},
		SubscriptionData: &stripe.CheckoutSessionCreateSubscriptionDataParams{
			Metadata: map[string]string{CheckoutMetadata: b.CheckoutKey, "hostkit_reseller_account": accountID},
		},
	}
	if feeBPS > 0 {
		p.SubscriptionData.ApplicationFeePercent = stripe.Float64(float64(feeBPS) / 100)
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
	p.SetStripeAccount(accountID)
	p.SetIdempotencyKey("hostkit-connect-checkout-" + b.CheckoutKey)
	session, err := s.Client.V1CheckoutSessions.Create(ctx, p)
	if err != nil {
		return "", err
	}
	return hostedURL(session.URL)
}

func (s *Stripe) PortalOnAccount(ctx context.Context, accountID, customer, key string) (string, error) {
	p := &stripe.BillingPortalSessionCreateParams{Customer: stripe.String(customer), ReturnURL: stripe.String(s.CancelURL)}
	p.SetStripeAccount(accountID)
	p.SetIdempotencyKey("hostkit-connect-portal-" + key)
	session, err := s.Client.V1BillingPortalSessions.Create(ctx, p)
	if err != nil {
		return "", err
	}
	return hostedURL(session.URL)
}

func (s *Stripe) HasOpenSubscriptionOnAccount(ctx context.Context, accountID, customer string) (bool, error) {
	p := &stripe.SubscriptionListParams{Customer: stripe.String(customer), Status: stripe.String("all")}
	p.SetStripeAccount(accountID)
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

func (s *Stripe) RetrieveSubscriptionOnAccount(ctx context.Context, accountID, subscription string) (*stripe.Subscription, error) {
	p := &stripe.SubscriptionRetrieveParams{}
	p.SetStripeAccount(accountID)
	sub, err := s.Client.V1Subscriptions.Retrieve(ctx, subscription, p)
	if err != nil {
		return nil, err
	}
	if sub.ID != subscription {
		return nil, errors.New("Stripe returned a different subscription")
	}
	return sub, nil
}

func (s *Stripe) SyncPlanOnAccount(ctx context.Context, accountID string, plan repository.Plan, key string) (string, error) {
	hash := sha256.Sum256(fmt.Appendf(nil, "%s:%s:%q:%s:%s:%d", accountID, key, plan.Name, plan.Currency, plan.Interval, plan.PriceCents))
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
	p.SetStripeAccount(accountID)
	p.SetIdempotencyKey(productID)
	product, err := s.Client.V1Products.Create(ctx, p)
	if err != nil {
		var stripeErr *stripe.Error
		if !errors.As(err, &stripeErr) || stripeErr.Code != stripe.ErrorCodeResourceAlreadyExists {
			return "", err
		}
		retrieve := &stripe.ProductRetrieveParams{}
		retrieve.SetStripeAccount(accountID)
		product, err = s.Client.V1Products.Retrieve(ctx, productID, retrieve)
		if err != nil {
			return "", err
		}
	}
	if product.DefaultPrice == nil || product.DefaultPrice.ID == "" {
		return "", errors.New("Stripe returned no default price")
	}
	plan.StripePriceID = product.DefaultPrice.ID
	return plan.StripePriceID, s.ValidatePriceOnAccount(ctx, accountID, plan)
}

func (s *Stripe) ValidatePriceOnAccount(ctx context.Context, accountID string, plan repository.Plan) error {
	p := &stripe.PriceRetrieveParams{}
	p.SetStripeAccount(accountID)
	price, err := s.Client.V1Prices.Retrieve(ctx, plan.StripePriceID, p)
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

func ConnectOnboardingStatus(account *stripe.Account) string {
	if account == nil {
		return "pending"
	}
	if account.ChargesEnabled && account.DetailsSubmitted {
		return "complete"
	}
	if account.Requirements != nil && (account.Requirements.DisabledReason != "" || len(account.Requirements.CurrentlyDue) > 0 && account.DetailsSubmitted) {
		return "restricted"
	}
	return "pending"
}
