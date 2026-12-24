package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/emanuele/hostkit/backend/internal/apikeys"
	"github.com/emanuele/hostkit/backend/internal/auth"
	"github.com/emanuele/hostkit/backend/internal/storage/repository"
)

func (s *Server) registerResellerPhase2(mux *routeMux) {
	reseller := func(handler http.HandlerFunc) http.Handler {
		return s.withAuth(s.withCSRF(s.requireRoles(s.requireActiveReseller(handler), repository.RoleReseller)))
	}
	mux.HandleFunc("GET /api/public/branding", s.handlePublicBranding, sessionOnly)
	mux.Handle("/api/reseller/branding", reseller(s.handleResellerBranding), sessionOnly)
	mux.Handle("/api/reseller/usage", reseller(s.handleResellerUsage), sessionOnly)
	mux.Handle("/api/reseller/api-keys", reseller(s.handleResellerAPIKeys), sessionOnly)
	mux.Handle("/api/reseller/api-keys/", reseller(s.handleResellerAPIKeyByID), sessionOnly)
}

func (s *Server) handlePublicBranding(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	if preview := strings.TrimSpace(r.URL.Query().Get("reseller")); preview != "" {
		if branding, ok := s.previewBranding(r, preview); ok {
			writeJSON(w, http.StatusOK, branding)
			return
		}
	}
	host := requestHostname(r.Host)
	if host != "" {
		item, reseller, err := s.store.Resellers().BrandingByDomain(r.Context(), host)
		if err == nil && reseller.Status == "active" && reseller.ID != repository.OperatorResellerID {
			writeJSON(w, http.StatusOK, publicFromBranding(item))
			return
		}
	}
	writeJSON(w, http.StatusOK, defaultPublicBranding())
}

func (s *Server) previewBranding(r *http.Request, resellerID string) (publicBranding, bool) {
	cookie, err := r.Cookie(sessionCookieName)
	if err != nil || cookie.Value == "" {
		return publicBranding{}, false
	}
	session, err := s.store.Sessions().ByTokenID(r.Context(), cookie.Value)
	if err != nil || session.ExpiresAt.Before(time.Now().UTC()) {
		return publicBranding{}, false
	}
	user, err := s.store.Users().ByID(r.Context(), session.UserID)
	if err != nil || user.Status != "active" {
		return publicBranding{}, false
	}
	switch user.Role {
	case repository.RoleAdmin:
	case repository.RoleReseller:
		id, status, err := s.resolveResellerPrincipal(r, user)
		if err != nil || status != "active" || id != resellerID {
			return publicBranding{}, false
		}
	default:
		return publicBranding{}, false
	}
	item, err := s.store.Resellers().Branding(r.Context(), resellerID)
	if err != nil {
		return publicBranding{}, false
	}
	return publicFromBranding(item), true
}

func publicFromBranding(item repository.ResellerBranding) publicBranding {
	out := defaultPublicBranding()
	out.ResellerID = item.ResellerID
	out.CustomDomain = item.CustomDomain
	if item.BrandName != "" {
		out.BrandName = item.BrandName
	}
	if item.LogoURL != "" {
		out.LogoURL = item.LogoURL
	}
	if item.PrimaryColor != "" {
		out.PrimaryColor = item.PrimaryColor
	}
	out.SupportEmail = item.SupportEmail
	out.SupportURL = item.SupportURL
	return out
}

func (s *Server) handleResellerBranding(w http.ResponseWriter, r *http.Request) {
	p := principalFromContext(r.Context())
	switch r.Method {
	case http.MethodGet:
		item, err := s.store.Resellers().Branding(r.Context(), p.ResellerID)
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "load branding failed"})
			return
		}
		writeJSON(w, http.StatusOK, item)
	case http.MethodPut:
		s.saveResellerBranding(w, r, p, p.ResellerID, "reseller.branding.update")
	default:
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
	}
}

func (s *Server) saveResellerBranding(w http.ResponseWriter, r *http.Request, p Principal, resellerID, action string) {
	if _, err := s.store.Resellers().ByID(r.Context(), resellerID); err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "reseller not found"})
		return
	}
	var req struct {
		CustomDomain string `json:"custom_domain"`
		BrandName    string `json:"brand_name"`
		LogoURL      string `json:"logo_url"`
		PrimaryColor string `json:"primary_color"`
		SupportEmail string `json:"support_email"`
		SupportURL   string `json:"support_url"`
	}
	if err := decodeJSON(r, s.cfg.MaxBodyBytes, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	domain, err := normalizeCustomDomain(req.CustomDomain)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid custom domain"})
		return
	}
	name, err := validateBrandName(req.BrandName)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	logo, err := validateHTTPSURL(req.LogoURL)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "logo_url must be an https URL"})
		return
	}
	color, err := validatePrimaryColor(req.PrimaryColor)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	email, err := validateSupportEmail(req.SupportEmail)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	support, err := validateHTTPSURL(req.SupportURL)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "support_url must be an https URL"})
		return
	}
	if domain != "" {
		existing, owner, lookupErr := s.store.Resellers().BrandingByDomain(r.Context(), domain)
		if lookupErr == nil && owner.ID != resellerID {
			writeJSON(w, http.StatusConflict, map[string]string{"error": "custom domain is already assigned"})
			return
		}
		_ = existing
	}
	saved, err := s.store.Resellers().SaveBranding(r.Context(), repository.ResellerBranding{
		ResellerID: resellerID, CustomDomain: domain, BrandName: name, LogoURL: logo,
		PrimaryColor: color, SupportEmail: email, SupportURL: support,
	})
	if err != nil {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "save branding failed"})
		return
	}
	_ = s.audit(r.Context(), &p.User, action, "reseller:"+resellerID, "success", fmt.Sprintf(`{"custom_domain":%q}`, saved.CustomDomain))
	writeJSON(w, http.StatusOK, saved)
}

func (s *Server) handleResellerUsage(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	p := principalFromContext(r.Context())
	s.writeResellerUsage(w, r, p.ResellerID)
}

func (s *Server) writeResellerUsage(w http.ResponseWriter, r *http.Request, resellerID string) {
	if _, err := s.store.Resellers().ByID(r.Context(), resellerID); err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "reseller not found"})
		return
	}
	usage, err := s.store.Resellers().CommercialUsage(r.Context(), resellerID)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "load usage failed"})
		return
	}
	writeJSON(w, http.StatusOK, usage)
}

func (s *Server) saveResellerBilling(w http.ResponseWriter, r *http.Request, resellerID string) {
	p := principalFromContext(r.Context())
	if _, err := s.store.Resellers().ByID(r.Context(), resellerID); err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "reseller not found"})
		return
	}
	var req struct {
		BillingMode               string `json:"billing_mode"`
		WholesaleCurrency         string `json:"wholesale_currency"`
		WholesaleMonthlyCents     int64  `json:"wholesale_monthly_cents"`
		BillingExternalCustomerID string `json:"billing_external_customer_id"`
		ApplicationFeeBPS         int64  `json:"application_fee_bps"`
	}
	if err := decodeJSON(r, s.cfg.MaxBodyBytes, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	mode, err := validateBillingMode(req.BillingMode)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	currency, err := validateWholesaleCurrency(req.WholesaleCurrency)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	if req.WholesaleMonthlyCents < 0 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "wholesale_monthly_cents must be zero or greater"})
		return
	}
	if req.ApplicationFeeBPS < 0 || req.ApplicationFeeBPS > 10000 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "application_fee_bps must be between 0 and 10000"})
		return
	}
	external := strings.TrimSpace(req.BillingExternalCustomerID)
	if len(external) > 120 || strings.ContainsFunc(external, unicode.IsControl) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid billing_external_customer_id"})
		return
	}
	saved, err := s.store.Resellers().SaveBilling(r.Context(), repository.ResellerBranding{
		ResellerID: resellerID, BillingMode: mode, WholesaleCurrency: currency,
		WholesaleMonthlyCents: req.WholesaleMonthlyCents, BillingExternalCustomerID: external,
		ApplicationFeeBPS: req.ApplicationFeeBPS,
	})
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "save billing failed"})
		return
	}
	_ = s.audit(r.Context(), &p.User, "admin.reseller.billing.update", "reseller:"+resellerID, "success", fmt.Sprintf(`{"billing_mode":%q}`, saved.BillingMode))
	writeJSON(w, http.StatusOK, saved)
}

func (s *Server) recordResellerUsageSnapshot(w http.ResponseWriter, r *http.Request, resellerID string) {
	p := principalFromContext(r.Context())
	usage, err := s.store.Resellers().CommercialUsage(r.Context(), resellerID)
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "reseller not found"})
		return
	}
	payload, _ := json.Marshal(usage)
	start, _ := time.Parse(time.RFC3339, usage.PeriodStart)
	end, _ := time.Parse(time.RFC3339, usage.PeriodEnd)
	createdBy := p.User.ID
	saved, err := s.store.Resellers().SaveUsageSnapshot(r.Context(), repository.ResellerUsageSnapshot{
		ResellerID: resellerID, PeriodStart: start, PeriodEnd: end, PayloadJSON: string(payload), CreatedBy: &createdBy,
	})
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "record snapshot failed"})
		return
	}
	_ = s.audit(r.Context(), &p.User, "admin.reseller.usage.snapshot", "reseller:"+resellerID, "success", fmt.Sprintf(`{"snapshot_id":%d}`, saved.ID))
	writeJSON(w, http.StatusCreated, saved)
}

func (s *Server) listResellerUsageSnapshots(w http.ResponseWriter, r *http.Request, resellerID string) {
	if _, err := s.store.Resellers().ByID(r.Context(), resellerID); err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "reseller not found"})
		return
	}
	items, err := s.store.Resellers().ListUsageSnapshots(r.Context(), resellerID)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "list snapshots failed"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"snapshots": items})
}

func (s *Server) handleResellerAPIKeys(w http.ResponseWriter, r *http.Request) {
	p := principalFromContext(r.Context())
	if p.Session.Impersonate || p.User.Status != "active" {
		keyError(w, 403, "key_management_forbidden", "API key management requires a direct active account session")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	switch r.Method {
	case http.MethodGet:
		owner := repository.APIKeyOwner{ResellerID: &p.ResellerID, UserID: p.User.ID}
		items, err := s.store.APIKeys().List(r.Context(), owner)
		if err != nil {
			keyError(w, 500, "key_list_failed", "could not list API keys")
			return
		}
		now := time.Now().UTC()
		views := make([]apiKeyView, 0, len(items))
		for _, key := range items {
			views = append(views, apiKeyView{key, key.Status(now)})
		}
		writeJSON(w, 200, map[string]any{
			"items": views, "enabled": len(s.cfg.APIKeys.Pepper) != 0,
			"max_rate_per_minute": s.cfg.APIKeys.MaxRate,
			"allow_non_expiring":  s.cfg.APIKeys.AllowNonExpiring,
			"available_scopes": apikeys.AvailableScopesForRole(false, true, func(scope string) bool {
				return s.keyScopeEntitled(r.Context(), p.User, scope)
			}),
		})
	case http.MethodPost:
		s.createResellerAPIKey(w, r, p)
	default:
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
	}
}

func (s *Server) createResellerAPIKey(w http.ResponseWriter, r *http.Request, p Principal) {
	cfg := s.cfg.APIKeys
	if len(cfg.Pepper) == 0 {
		keyError(w, 503, "keys_disabled", "API key creation is unavailable")
		return
	}
	var input struct {
		Name            string          `json:"name"`
		Scopes          []string        `json:"scopes"`
		Expires         json.RawMessage `json:"expires_in_days"`
		IPAllowlist     []string        `json:"ip_allowlist"`
		RateLimit       *int            `json:"rate_limit_per_minute"`
		CurrentPassword string          `json:"current_password"`
	}
	if decodeJSON(r, s.cfg.MaxBodyBytes, &input) != nil {
		keyError(w, 400, "invalid_key_input", "invalid API key input")
		return
	}
	input.Name = strings.TrimSpace(input.Name)
	if input.Name == "" || len(input.Name) > 100 || strings.Contains(input.Name, "hk_live_") || strings.ContainsFunc(input.Name, unicode.IsControl) {
		keyError(w, 400, "invalid_key_name", "provide a name of up to 100 bytes without control characters or credentials")
		return
	}
	scopes, err := apikeys.NormalizeScopesForRole(input.Scopes, false, true, func(string) bool { return true })
	if err != nil {
		keyError(w, 403, "scope_forbidden", "requested scope is unavailable to this account")
		return
	}
	cidrs, err := apikeys.NormalizeCIDRs(input.IPAllowlist)
	if err != nil {
		keyError(w, 400, "invalid_cidr", err.Error())
		return
	}
	now := time.Now().UTC()
	days := 90
	var expiry *time.Time
	if string(input.Expires) == `"never"` && cfg.AllowNonExpiring {
		expiry = nil
	} else {
		if len(input.Expires) != 0 {
			if json.Unmarshal(input.Expires, &days) != nil || string(input.Expires) == "null" || days < 1 || days > 365 {
				keyError(w, 400, "invalid_expiry", "expiry must be between 1 and 365 days")
				return
			}
		}
		expiry = ptr(now.AddDate(0, 0, days))
	}
	rate := apikeys.DefaultRate
	if input.RateLimit != nil {
		rate = *input.RateLimit
	}
	if rate < 1 || rate > cfg.MaxRate {
		keyError(w, 400, "invalid_rate_limit", "rate limit is outside the allowed range")
		return
	}
	user, err := s.store.Users().ByID(r.Context(), p.User.ID)
	if err != nil {
		keyError(w, 403, "key_management_forbidden", "account credentials or status changed")
		return
	}
	if valid, _ := auth.VerifyPassword(user.PasswordHash, input.CurrentPassword); input.CurrentPassword == "" || !valid {
		_ = s.audit(r.Context(), &user, "api_key.create", "api_keys", "denied", `{"reason":"step_up_failed"}`)
		keyError(w, 403, "invalid_current_password", "current password is required")
		return
	}
	token, prefix, secret := apikeys.Generate()
	resellerID := p.ResellerID
	draft := repository.APIKey{
		ResellerID: &resellerID, UserID: user.ID, Name: input.Name, Prefix: prefix,
		SecretHash: apikeys.Digest(cfg.Pepper, secret), Scopes: scopes, ExpiresAt: expiry, IPAllowlist: cidrs,
		RateLimit: rate, CreatedByIP: s.clientIP(r),
	}
	key, err := s.store.APIKeys().Create(r.Context(), draft, user.PasswordHash, p.Session.TokenID, cfg.MaxActive)
	switch {
	case errors.Is(err, repository.ErrAPIKeyLimit):
		keyError(w, 409, "key_limit_reached", "active API key limit reached")
	case err != nil:
		keyError(w, 500, "key_creation_failed", "could not create API key")
	default:
		_ = s.audit(r.Context(), &user, "api_key.create", fmt.Sprintf("api_key:%d", key.ID), "success", fmt.Sprintf(`{"prefix":%q,"reseller_id":%q}`, key.Prefix, resellerID))
		writeJSON(w, 201, map[string]any{"item": apiKeyView{key, "active"}, "secret": token})
	}
}

func (s *Server) handleResellerAPIKeyByID(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodDelete {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	p := principalFromContext(r.Context())
	id, err := strconv.ParseInt(strings.Trim(strings.TrimPrefix(r.URL.Path, "/api/reseller/api-keys/"), "/"), 10, 64)
	if err != nil || id < 1 {
		keyError(w, 404, "key_not_found", "API key not found")
		return
	}
	owner := repository.APIKeyOwner{ResellerID: &p.ResellerID, UserID: p.User.ID}
	count, err := s.store.APIKeys().Revoke(r.Context(), owner, id, p.User.ID)
	if err != nil {
		keyError(w, 500, "key_revocation_failed", "could not revoke API keys")
		return
	}
	if count == 0 {
		keyError(w, 404, "key_not_found", "API key not found")
		return
	}
	_ = s.audit(r.Context(), &p.User, "api_key.revoke", fmt.Sprintf("api_key:%d", id), "success", fmt.Sprintf(`{"revoked":%d}`, count))
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleAdminResellerPhase2(w http.ResponseWriter, r *http.Request, id string, parts []string) bool {
	switch {
	case len(parts) == 2 && parts[1] == "branding" && r.Method == http.MethodGet:
		if _, err := s.store.Resellers().ByID(r.Context(), id); err != nil {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "reseller not found"})
			return true
		}
		item, err := s.store.Resellers().Branding(r.Context(), id)
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "load branding failed"})
			return true
		}
		writeJSON(w, http.StatusOK, item)
		return true
	case len(parts) == 2 && parts[1] == "branding" && r.Method == http.MethodPut:
		s.saveResellerBranding(w, r, principalFromContext(r.Context()), id, "admin.reseller.branding.update")
		return true
	case len(parts) == 2 && parts[1] == "billing" && r.Method == http.MethodPut:
		s.saveResellerBilling(w, r, id)
		return true
	case len(parts) == 2 && parts[1] == "usage" && r.Method == http.MethodGet:
		s.writeResellerUsage(w, r, id)
		return true
	case len(parts) == 3 && parts[1] == "usage" && parts[2] == "snapshots" && r.Method == http.MethodGet:
		s.listResellerUsageSnapshots(w, r, id)
		return true
	case len(parts) == 3 && parts[1] == "usage" && parts[2] == "snapshots" && r.Method == http.MethodPost:
		s.recordResellerUsageSnapshot(w, r, id)
		return true
	case s.handleAdminResellerConnect(w, r, id, parts):
		return true
	default:
		return false
	}
}
