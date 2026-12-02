package api

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/emanuele/hostkit/backend/internal/storage/repository"
	stripe "github.com/stripe/stripe-go/v87"
)

var stripeCouponID = regexp.MustCompile(`^[A-Za-z0-9_-]{1,100}$`)
var stripePromoID = regexp.MustCompile(`^promo_[A-Za-z0-9]{1,120}$`)
var stripePromoCode = regexp.MustCompile(`^[A-Za-z0-9-]{1,100}$`)
var couponCurrency = regexp.MustCompile(`^[a-z]{3}$`)

type couponInput struct {
	Name           string   `json:"name"`
	PercentOff     float64  `json:"percent_off"`
	AmountOff      int64    `json:"amount_off"`
	Currency       string   `json:"currency"`
	Duration       string   `json:"duration"`
	Months         int64    `json:"months"`
	MaxRedemptions int64    `json:"max_redemptions"`
	ExpiresAt      int64    `json:"expires_at"`
	PlanIDs        []string `json:"plan_ids"`
}

func couponParams(in couponInput, now time.Time) (*stripe.CouponCreateParams, error) {
	in.Name = strings.TrimSpace(in.Name)
	in.Currency = strings.ToLower(in.Currency)
	if len(in.Name) > 40 || in.PercentOff < 0 || in.PercentOff > 100 || in.AmountOff < 0 ||
		(in.PercentOff > 0) == (in.AmountOff > 0) ||
		(in.AmountOff > 0 && !couponCurrency.MatchString(in.Currency)) || (in.AmountOff == 0 && in.Currency != "") ||
		!validRedemption(in.MaxRedemptions, in.ExpiresAt, now) || len(in.PlanIDs) > 50 {
		return nil, mailRequestError{http.StatusBadRequest, "invalid coupon terms"}
	}
	switch in.Duration {
	case "once", "forever":
		if in.Months != 0 {
			return nil, mailRequestError{http.StatusBadRequest, "months requires repeating duration"}
		}
	case "repeating":
		if in.Months < 1 {
			return nil, mailRequestError{http.StatusBadRequest, "repeating duration requires positive months"}
		}
	default:
		return nil, mailRequestError{http.StatusBadRequest, "invalid coupon duration"}
	}
	p := &stripe.CouponCreateParams{Duration: stripe.String(in.Duration)}
	if in.Name != "" {
		p.Name = stripe.String(in.Name)
	}
	if in.PercentOff > 0 {
		p.PercentOff = stripe.Float64(in.PercentOff)
	} else {
		p.AmountOff, p.Currency = stripe.Int64(in.AmountOff), stripe.String(in.Currency)
	}
	if in.Months > 0 {
		p.DurationInMonths = stripe.Int64(in.Months)
	}
	if in.MaxRedemptions > 0 {
		p.MaxRedemptions = stripe.Int64(in.MaxRedemptions)
	}
	if in.ExpiresAt > 0 {
		p.RedeemBy = stripe.Int64(in.ExpiresAt)
	}
	return p, nil
}

func validRedemption(max, expires int64, now time.Time) bool {
	return max >= 0 && (expires == 0 || (expires > now.Unix() && expires <= now.AddDate(5, 0, 0).Unix()))
}

func (s *Server) couponProducts(ctx context.Context, ids []string) ([]*string, error) {
	prices := make(map[string]bool)
	products := make(map[string]bool)
	var result []*string
	for _, id := range ids {
		planID, err := strconv.ParseInt(id, 10, 64)
		if err != nil || !validV1ID(id) {
			return nil, mailRequestError{http.StatusBadRequest, "invalid plan ID"}
		}
		plan, err := s.store.Plans().ByID(ctx, planID)
		if err != nil {
			return nil, err
		}
		if !plan.Active || plan.StripePriceID == "" {
			return nil, mailRequestError{http.StatusConflict, "plan has no active Stripe price"}
		}
		if prices[plan.StripePriceID] {
			continue
		}
		price, err := s.cfg.Stripe.Client.V1Prices.Retrieve(ctx, plan.StripePriceID, nil)
		if err != nil {
			return nil, err
		}
		if price.ID != plan.StripePriceID || !price.Active || price.Product == nil || price.Product.ID == "" {
			return nil, mailRequestError{http.StatusConflict, "Stripe price has no valid active product binding"}
		}
		prices[price.ID] = true
		if !products[price.Product.ID] {
			products[price.Product.ID] = true
			result = append(result, stripe.String(price.Product.ID))
		}
	}
	// Stripe scopes coupons to Products. Refuse a product that would widen the
	// selection to another Price, including inactive Prices on existing subscriptions.
	for _, product := range result {
		for _, active := range []bool{true, false} {
			for price, err := range s.cfg.Stripe.Client.V1Prices.List(ctx, &stripe.PriceListParams{Product: product, Active: stripe.Bool(active)}).All(ctx) {
				if err != nil {
					return nil, err
				}
				if !prices[price.ID] {
					return nil, mailRequestError{http.StatusConflict, "Stripe product contains an unselected price"}
				}
			}
		}
	}
	return result, nil
}

const couponFields = "name:string percent_off:number amount_off:integer currency:string !duration:string months:integer max_redemptions:integer expires_at:integer plan_ids:strings"
const promotionFields = "!coupon_id:string code:string expires_at:integer max_redemptions:integer"

func (s *Server) handleStripeOffers(w http.ResponseWriter, r *http.Request) {
	if s.cfg.Stripe == nil {
		http.NotFound(w, r)
		return
	}
	user := principalFromContext(r.Context()).User
	if user.Role != repository.RoleAdmin {
		w.WriteHeader(http.StatusForbidden)
		return
	}
	if r.Method != GET && r.Method != POST {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	promotions := strings.Contains(r.URL.Path, "/promotion-codes")
	if r.Method == http.MethodGet {
		after := r.URL.Query().Get("starting_after")
		if after != "" && !stripeCouponID.MatchString(after) {
			writeStripeError(w, mailRequestError{400, "invalid cursor"})
			return
		}
		page := stripe.ListParams{Limit: stripe.Int64(50)}
		if after != "" {
			page.StartingAfter = stripe.String(after)
		}
		var result any
		if promotions {
			list := s.cfg.Stripe.Client.V1PromotionCodes.List(ctx, &stripe.PromotionCodeListParams{ListParams: page})
			if writeStripeError(w, list.Err()) {
				return
			}
			result = map[string]any{"items": list.Data(), "has_more": list.Meta().HasMore}
		} else {
			list := s.cfg.Stripe.Client.V1Coupons.List(ctx, &stripe.CouponListParams{ListParams: page})
			if writeStripeError(w, list.Err()) {
				return
			}
			result = map[string]any{"items": list.Data(), "has_more": list.Meta().HasMore}
		}
		writeJSON(w, http.StatusOK, result)
		return
	}
	keys := r.Header.Values("Idempotency-Key")
	if len(keys) > 1 || (len(keys) == 1 && !v1IdempotencyKey.MatchString(keys[0])) {
		writeStripeError(w, mailRequestError{400, "invalid idempotency key"})
		return
	}
	key := r.Header.Get("Idempotency-Key")
	if key == "" {
		key = rand.Text()
	}
	key = fmt.Sprintf("hostkit-offer-%x", sha256.Sum256(fmt.Appendf(nil, "%d:%s:%s:%s", user.ID, r.Method, r.URL.Path, key)))
	switch {
	case strings.HasSuffix(r.URL.Path, "/apply-coupon"):
		id, err := s.applyStripeCoupon(ctx, r, key)
		if !writeStripeError(w, err) {
			writeJSON(w, http.StatusOK, map[string]string{"id": id})
		}
	case strings.HasSuffix(r.URL.Path, "/archive"):
		var in struct {
			ID      string `json:"id"`
			Confirm bool   `json:"confirm"`
		}
		if decodeJSON(r, s.cfg.MaxBodyBytes, &in) != nil || (!isV1(r) && !in.Confirm) || !stripeCouponID.MatchString(in.ID) || (promotions && !stripePromoID.MatchString(in.ID)) {
			writeStripeError(w, mailRequestError{400, "valid ID and confirmation required"})
			return
		}
		action := "billing.coupon.archived"
		if promotions {
			action = "billing.promotion_code.archived"
		}
		if writeStripeError(w, s.auditOffer(ctx, user, action, in.ID, "requested")) {
			return
		}
		var err error
		if promotions {
			p := &stripe.PromotionCodeUpdateParams{Active: stripe.Bool(false)}
			p.SetIdempotencyKey(key)
			_, err = s.cfg.Stripe.Client.V1PromotionCodes.Update(ctx, in.ID, p)
		} else {
			_, err = s.cfg.Stripe.Client.V1Coupons.Delete(ctx, in.ID, nil)
			var upstream *stripe.Error
			if errors.As(err, &upstream) && upstream.Code == stripe.ErrorCodeResourceMissing {
				err = nil
			}
		}
		s.finishStripeOffer(w, ctx, user, action, in.ID, err, map[string]any{"id": in.ID, "archived": true})
	case promotions:
		var in struct {
			Coupon  string `json:"coupon_id"`
			Code    string `json:"code"`
			Expires int64  `json:"expires_at"`
			Max     int64  `json:"max_redemptions"`
		}
		if decodeJSON(r, s.cfg.MaxBodyBytes, &in) != nil || !stripeCouponID.MatchString(in.Coupon) ||
			(in.Code != "" && !stripePromoCode.MatchString(in.Code)) || !validRedemption(in.Max, in.Expires, time.Now()) {
			writeStripeError(w, mailRequestError{400, "invalid promotion code terms"})
			return
		}
		p := &stripe.PromotionCodeCreateParams{Promotion: &stripe.PromotionCodeCreatePromotionParams{Type: stripe.String("coupon"), Coupon: stripe.String(in.Coupon)}}
		if in.Code != "" {
			p.Code = stripe.String(in.Code)
		}
		if in.Expires > 0 {
			p.ExpiresAt = stripe.Int64(in.Expires)
		}
		if in.Max > 0 {
			p.MaxRedemptions = stripe.Int64(in.Max)
		}
		p.SetIdempotencyKey(key)
		const action = "billing.promotion_code.created"
		if writeStripeError(w, s.auditOffer(ctx, user, action, in.Coupon, "requested")) {
			return
		}
		result, err := s.cfg.Stripe.Client.V1PromotionCodes.Create(ctx, p)
		id := ""
		if result != nil {
			id = result.ID
		}
		s.finishStripeOffer(w, ctx, user, action, id, err, result)
	default:
		var in couponInput
		if decodeJSON(r, s.cfg.MaxBodyBytes, &in) != nil {
			writeStripeError(w, mailRequestError{400, "invalid coupon request"})
			return
		}
		p, err := couponParams(in, time.Now())
		if writeStripeError(w, err) {
			return
		}
		products, err := s.couponProducts(ctx, in.PlanIDs)
		if writeStripeError(w, err) {
			return
		}
		if len(products) > 0 {
			p.AppliesTo = &stripe.CouponCreateAppliesToParams{Products: products}
		}
		p.SetIdempotencyKey(key)
		const action = "billing.coupon.created"
		if writeStripeError(w, s.auditOffer(ctx, user, action, "coupons", "requested")) {
			return
		}
		result, err := s.cfg.Stripe.Client.V1Coupons.Create(ctx, p)
		id := ""
		if result != nil {
			id = result.ID
		}
		s.finishStripeOffer(w, ctx, user, action, id, err, result)
	}
}

func (s *Server) auditOffer(ctx context.Context, user repository.User, action, target, result string) error {
	_, err := s.store.AuditLogs().Create(ctx, repository.AuditLog{
		ActorID: user.ID, ActorRole: user.Role, Action: action, Target: target, Result: result, Metadata: "{}",
	})
	return err
}

func (s *Server) finishStripeOffer(w http.ResponseWriter, ctx context.Context, user repository.User, action, id string, err error, result any) {
	if writeStripeError(w, err) || writeStripeError(w, s.auditOffer(ctx, user, action, id, "success")) {
		return
	}
	writeJSON(w, http.StatusOK, result)
}

func (s *Server) applyStripeCoupon(ctx context.Context, r *http.Request, key string) (string, error) {
	var in struct {
		Coupon  string `json:"coupon_id"`
		Confirm bool   `json:"confirm"`
	}
	tenant, err := strconv.ParseInt(r.PathValue("tenant"), 10, 64)
	if err != nil || tenant < 1 || decodeJSON(r, s.cfg.MaxBodyBytes, &in) != nil || (!isV1(r) && !in.Confirm) || !stripeCouponID.MatchString(in.Coupon) {
		return "", mailRequestError{400, "valid tenant, coupon and confirmation required"}
	}
	if _, err := s.store.Tenants().ByID(ctx, tenant); err != nil {
		return "", err
	}
	user := principalFromContext(ctx).User
	metadata, _ := json.Marshal(map[string]string{"coupon_id": in.Coupon})
	if err := s.auditStripe(ctx, tenant, user.ID, user.Role, "billing.coupon.apply_requested", string(metadata)); err != nil {
		return "", err
	}

	var subscription string
	err = s.store.WithDatabaseTransaction(ctx, tenant, func(ctx context.Context) error {
		if err := s.requireTenantMutation(ctx, tenant); err != nil {
			return err
		}
		state, err := s.store.Billing().StripeState(ctx, tenant)
		if err != nil {
			return err
		}
		if state.Provider != "stripe" || state.CustomerID == "" || state.SubscriptionID == "" {
			return mailRequestError{409, "tenant has no Stripe subscription"}
		}
		sub, err := s.ownedStripeSubscription(ctx, state.CustomerID, state.SubscriptionID, true)
		if err != nil {
			return err
		}
		if sub.Status == stripe.SubscriptionStatusCanceled || sub.Status == stripe.SubscriptionStatusIncompleteExpired {
			return mailRequestError{409, "subscription has ended"}
		}
		subscription = sub.ID
		p := &stripe.SubscriptionUpdateParams{}
		for _, d := range sub.Discounts {
			if d == nil || d.ID == "" {
				continue
			}
			if d.Source != nil && d.Source.Coupon != nil && d.Source.Coupon.ID == in.Coupon &&
				(d.End == 0 || d.End > time.Now().Unix()) {
				return nil
			}
			p.Discounts = append(p.Discounts, &stripe.SubscriptionUpdateDiscountParams{Discount: stripe.String(d.ID)})
		}
		params := &stripe.CouponRetrieveParams{}
		params.AddExpand("applies_to")
		params.AddExpand("currency_options")
		coupon, err := s.cfg.Stripe.Client.V1Coupons.Retrieve(ctx, in.Coupon, params)
		if err != nil {
			return err
		}
		if coupon.ID != in.Coupon || !coupon.Valid || coupon.Deleted {
			return mailRequestError{409, "coupon is unavailable"}
		}
		if coupon.AmountOff > 0 && coupon.Currency != sub.Currency && coupon.CurrencyOptions[string(sub.Currency)] == nil {
			return mailRequestError{409, "coupon currency does not match the subscription"}
		}
		if coupon.AppliesTo != nil && len(coupon.AppliesTo.Products) > 0 {
			if sub.Items == nil || !slices.ContainsFunc(sub.Items.Data, func(item *stripe.SubscriptionItem) bool {
				return item != nil && item.Price != nil && item.Price.Product != nil &&
					slices.Contains(coupon.AppliesTo.Products, item.Price.Product.ID)
			}) {
				return mailRequestError{409, "coupon does not apply to the subscription's products"}
			}
		}
		p.Discounts = append(p.Discounts, &stripe.SubscriptionUpdateDiscountParams{Coupon: stripe.String(in.Coupon)})
		p.SetIdempotencyKey(key)
		_, err = s.cfg.Stripe.Client.V1Subscriptions.Update(ctx, sub.ID, p)
		if err != nil {
			return err
		}
		return s.auditStripe(ctx, tenant, user.ID, user.Role, "billing.coupon.applied", string(metadata))
	})
	return subscription, err
}
