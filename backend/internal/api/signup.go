package api

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/emanuele/hostkit/backend/internal/auth"
	"github.com/emanuele/hostkit/backend/internal/notify"
	"github.com/emanuele/hostkit/backend/internal/panelsettings"
	"github.com/emanuele/hostkit/backend/internal/placement"
	"github.com/emanuele/hostkit/backend/internal/storage/repository"
)

func (s *Server) registerSignup(mux *routeMux) {
	mux.Handle("/api/signup/status", s.withBrowserOrigin(http.HandlerFunc(s.handleSignupStatus), GET), sessionOnly)
	mux.Handle("/api/signup", s.withAuthBrowserOrigin(http.HandlerFunc(s.handleSignup)), sessionOnly)
	mux.Handle("/api/signup/verify", s.withAuthBrowserOrigin(http.HandlerFunc(s.handleSignupVerify)), sessionOnly)
}

func (s *Server) handleSignupStatus(w http.ResponseWriter, r *http.Request) {
	required, _, _ := s.setupRequired(r.Context())
	enabled := s.signupEnabled(r.Context()) && !required
	plans := s.signupPlans(r)
	resellerID, connectActive := s.signupReseller(r)
	writeJSON(w, http.StatusOK, map[string]any{
		"enabled": enabled, "setup_required": required, "plans": plans,
		"require_stripe":         panelsettings.NormalizeBool(s.setting(panelsettings.SignupRequireStripe)) == "1",
		"allow_free":             panelsettings.NormalizeBool(firstNonEmpty(s.setting(panelsettings.SignupAllowFree), "1")) == "1",
		"default_plan":           s.setting(panelsettings.SignupDefaultPlan),
		"stripe_enabled":         s.stripe() != nil && resellerID == "",
		"stripe_connect_enabled": connectActive,
		"payment_gateway_origin": s.paymentGatewayOrigin(),
	})
}

func (s *Server) signupReseller(r *http.Request) (string, bool) {
	host := requestHostname(r.Host)
	if host == "" {
		return "", false
	}
	_, reseller, err := s.store.Resellers().BrandingByDomain(r.Context(), host)
	if err != nil || reseller.Status != "active" || reseller.ID == repository.OperatorResellerID {
		return "", false
	}
	account, err := s.store.Resellers().ConnectAccount(r.Context(), reseller.ID)
	return reseller.ID, err == nil && s.stripeConnectEnabled() && account.Active()
}

func (s *Server) paymentGatewayOrigin() string {
	if s.cfg.PaymentGateway == nil {
		return ""
	}
	u, err := url.Parse(s.cfg.PaymentGateway.BaseURL)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return ""
	}
	return u.Scheme + "://" + u.Host
}

func (s *Server) handleSignup(w http.ResponseWriter, r *http.Request) {
	if s.signupLimiter != nil && !s.signupLimiter.Allow("signup:"+s.clientIP(r), time.Now()) {
		writeJSON(w, http.StatusTooManyRequests, map[string]string{"error": "too many signup attempts"})
		return
	}
	if !s.allowAuthRequest(w, s.clientIP(r)) {
		return
	}
	required, _, err := s.setupRequired(r.Context())
	if err != nil || required || !s.signupEnabled(r.Context()) {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "signup is disabled"})
		return
	}
	var req struct {
		Name     string `json:"name"`
		Email    string `json:"email"`
		Password string `json:"password"`
		PlanID   int64  `json:"plan_id"`
	}
	if err := decodeJSON(r, s.cfg.MaxBodyBytes, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	name := strings.TrimSpace(req.Name)
	email := strings.ToLower(strings.TrimSpace(req.Email))
	if name == "" || !notify.ValidAddress(email) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "enter your name and a valid email"})
		return
	}
	if err := strongPassword(req.Password); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	plan, err := s.resolveSignupPlan(r, req.PlanID)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	paid := plan.PriceCents > 0 || plan.StripePriceID != ""
	requireStripe := panelsettings.NormalizeBool(s.setting(panelsettings.SignupRequireStripe)) == "1"
	allowFree := panelsettings.NormalizeBool(firstNonEmpty(s.setting(panelsettings.SignupAllowFree), "1")) == "1"
	resellerID, connectActive := s.signupReseller(r)
	hosted := s.hostedBillingEnabled()
	if resellerID != "" {
		hosted = connectActive
	}
	if paid && !hosted {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "paid plans require hosted checkout"})
		return
	}
	if paid && requireStripe && !hosted {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "hosted checkout is required"})
		return
	}
	if !paid && !allowFree {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "free plans are not available"})
		return
	}
	hash, err := auth.HashPassword(req.Password)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "hash password failed"})
		return
	}
	admin, err := s.store.Setup().PlatformAdmin(r.Context())
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "signup unavailable"})
		return
	}
	verifyEmail := s.cfg.Notifications != nil && s.cfg.Notifications.Enabled()
	userStatus := "active"
	tenantStatus := "provisioning"
	if paid {
		tenantStatus = "pending_payment"
	}
	if verifyEmail {
		userStatus = "pending_verification"
	}
	var tenant repository.Tenant
	var user repository.User
	var job repository.Job
	err = s.store.WithDatabaseTransaction(r.Context(), 0, func(ctx context.Context) error {
		var createErr error
		tenant, createErr = s.store.Tenants().Create(ctx, repository.Tenant{ClientName: name, Status: tenantStatus, ResellerID: resellerID})
		if createErr != nil {
			return createErr
		}
		if _, createErr = placement.PlaceTenant(ctx, s.store, tenant.ID, nil); createErr != nil {
			return createErr
		}
		user, createErr = s.store.Users().Create(ctx, repository.User{TenantID: &tenant.ID, Role: repository.RoleClient, Username: email, PasswordHash: hash, Status: userStatus})
		if createErr != nil {
			return createErr
		}
		job, createErr = s.enqueueAgentActionJob(ctx, admin, "create_linux_user", &tenant.ID, map[string]any{"tenant_linux_user": tenant.SystemID})
		if createErr != nil {
			return createErr
		}
		if resellerID != "" {
			if _, err := s.store.Resellers().Reserve(ctx, resellerID, tenant.ID, plan); err != nil {
				return err
			}
		}
		if !paid {
			if err := s.store.Plans().Assign(ctx, tenant.ID, plan.ID); err != nil {
				return err
			}
		}
		if err := s.store.Notifications().SetContact(ctx, user.ID, email); err != nil {
			return err
		}
		if s.cfg.Notifications != nil {
			return s.cfg.Notifications.EnqueueUser(ctx, "signup", notify.Welcome, user.ID, notify.Params{})
		}
		return nil
	})
	if err != nil {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "could not create the account"})
		return
	}
	_ = s.audit(r.Context(), &user, "signup.create", "tenant:"+strconv.FormatInt(tenant.ID, 10), "success", `{"plan_id":`+strconv.FormatInt(plan.ID, 10)+`}`)
	checkout := ""
	if paid && hosted {
		var checkoutErr error
		var raw string
		if resellerID != "" {
			_, account, branding, _, routeErr := s.tenantConnectRoute(r.Context(), tenant.ID)
			if routeErr != nil {
				checkoutErr = routeErr
			} else {
				raw, checkoutErr = s.startConnectCheckout(r.Context(), user, tenant.ID, plan.ID, account, branding)
			}
		} else if s.cfg.PaymentGateway != nil {
			raw, checkoutErr = s.startGatewayCheckout(r.Context(), user, tenant.ID, plan.ID)
		} else {
			raw, checkoutErr = s.startStripeCheckout(r.Context(), user, tenant.ID, plan.ID)
		}
		if checkoutErr != nil || !s.allowedCheckoutURL(raw) {
			writeJSON(w, http.StatusBadGateway, map[string]string{"error": "paid checkout could not start"})
			return
		}
		checkout = raw
	}
	if paid && checkout == "" {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "paid plans require completed checkout"})
		return
	}
	if verifyEmail {
		token, tokenErr := auth.NewToken(24)
		if tokenErr != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "verification token"})
			return
		}
		sum := sha256.Sum256([]byte(token))
		if err := s.store.Setup().SaveSignupVerification(r.Context(), user.ID, hex.EncodeToString(sum[:]), time.Now().Add(24*time.Hour).Unix()); err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "store verification"})
			return
		}
		writeJSON(w, http.StatusCreated, map[string]any{
			"verification_required": true,
			"checkout_url":          checkout,
			"tenant_id":             tenant.ID,
			"job_id":                job.ID,
		})
		return
	}
	if paid {
		writeJSON(w, http.StatusCreated, map[string]any{
			"checkout_url":     checkout,
			"payment_required": true,
			"tenant_id":        tenant.ID,
			"job_id":           job.ID,
		})
		return
	}
	sessionToken, err := auth.NewToken(32)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "session token"})
		return
	}
	csrfToken, err := auth.NewToken(24)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "csrf token"})
		return
	}
	session := repository.Session{
		UserID: user.ID, TokenID: sessionToken, CSRFToken: csrfToken,
		ExpiresAt: time.Now().UTC().Add(s.cfg.SessionTTL), LastSeenAt: time.Now().UTC(),
		RemoteAddr: s.clientIP(r), UserAgent: r.UserAgent(), ExpectedPasswordHash: user.PasswordHash,
	}
	if _, err := s.store.Sessions().Create(r.Context(), session); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "create session"})
		return
	}
	s.setSessionCookie(w, sessionToken, session.ExpiresAt)
	writeJSON(w, http.StatusCreated, map[string]any{
		"user":         map[string]any{"id": user.ID, "role": user.Role, "tenant_id": user.TenantID, "username": user.Username},
		"csrf_token":   csrfToken,
		"checkout_url": checkout,
		"job_id":       job.ID,
		"tenant_id":    tenant.ID,
	})
}

func (s *Server) handleSignupVerify(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Token string `json:"token"`
	}
	if err := decodeJSON(r, s.cfg.MaxBodyBytes, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	sum := sha256.Sum256([]byte(strings.TrimSpace(req.Token)))
	userID, err := s.store.Setup().ConsumeSignupVerification(r.Context(), hex.EncodeToString(sum[:]), time.Now().Unix())
	if err != nil {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "invalid or expired verification token"})
		return
	}
	user, err := s.store.Users().ByID(r.Context(), userID)
	if err != nil {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "invalid or expired verification token"})
		return
	}
	user.Status = "active"
	if _, err := s.store.Users().Update(r.Context(), user); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "activate account failed"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"verified": true})
}

func (s *Server) allowedCheckoutURL(raw string) bool {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" || u.User != nil {
		return false
	}
	host := strings.ToLower(u.Hostname())
	loopback := host == "localhost" || host == "127.0.0.1" || host == "::1" || net.ParseIP(host) != nil && net.ParseIP(host).IsLoopback()
	if u.Scheme != "https" && !(u.Scheme == "http" && loopback) {
		return false
	}
	if host == "checkout.stripe.com" {
		return true
	}
	if s.cfg.PaymentGateway != nil {
		if gw, err := url.Parse(s.cfg.PaymentGateway.BaseURL); err == nil && strings.EqualFold(gw.Hostname(), host) {
			return true
		}
	}
	return loopback
}

func (s *Server) signupPlans(r *http.Request) []repository.Plan {
	if resellerID, _ := s.signupReseller(r); resellerID != "" {
		catalog, err := s.store.Resellers().ListPlans(r.Context(), resellerID)
		if err != nil {
			return nil
		}
		out := make([]repository.Plan, 0)
		for _, plan := range catalog {
			if plan.Active {
				out = append(out, plan)
			}
		}
		return out
	}
	catalog, err := s.store.Plans().List(r.Context())
	if err != nil {
		return nil
	}
	catalog = s.operatorPlans(r.Context(), catalog)
	allowed := map[int64]bool{}
	for _, part := range strings.Split(s.setting(panelsettings.SignupPlans), ",") {
		id, err := strconv.ParseInt(strings.TrimSpace(part), 10, 64)
		if err == nil && id > 0 {
			allowed[id] = true
		}
	}
	out := make([]repository.Plan, 0)
	for _, plan := range catalog {
		if !plan.Active {
			continue
		}
		if len(allowed) > 0 && !allowed[plan.ID] {
			continue
		}
		out = append(out, plan)
	}
	return out
}

func (s *Server) resolveSignupPlan(r *http.Request, planID int64) (repository.Plan, error) {
	plans := s.signupPlans(r)
	if planID == 0 {
		if raw := s.setting(panelsettings.SignupDefaultPlan); raw != "" {
			planID, _ = strconv.ParseInt(raw, 10, 64)
		}
	}
	if planID == 0 && len(plans) > 0 {
		return plans[0], nil
	}
	for _, plan := range plans {
		if plan.ID == planID {
			return plan, nil
		}
	}
	return repository.Plan{}, errSignupPlan
}

var errSignupPlan = errString("choose an available hosting plan")

type errString string

func (e errString) Error() string { return string(e) }
