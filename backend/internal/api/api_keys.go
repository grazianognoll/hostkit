package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/emanuele/hostkit/backend/internal/apikeys"
	"github.com/emanuele/hostkit/backend/internal/auth"
	"github.com/emanuele/hostkit/backend/internal/storage/repository"
)

func bearerValue(header string) (string, bool) {
	scheme, value, _ := strings.Cut(strings.TrimSpace(header), " ")
	return strings.TrimSpace(value), strings.EqualFold(scheme, "Bearer")
}

func hasBearer(r *http.Request) bool {
	for _, header := range r.Header.Values("Authorization") {
		if _, ok := bearerValue(header); ok {
			return true
		}
	}
	return false
}

func keyError(w http.ResponseWriter, status int, code, message string) {
	writeJSON(w, status, map[string]string{"code": code, "error": message})
}

func (s *Server) withAPIKey(mux *routeMux) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !hasBearer(r) || (r.Method == POST && strings.HasPrefix(r.URL.Path, "/hooks/deploy/")) {
			mux.ServeHTTP(w, r)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		if _, err := r.Cookie(sessionCookieName); err == nil {
			keyError(w, 400, "ambiguous_credentials", "use either a session or a bearer key")
			return
		}
		invalid := func() {
			w.Header().Set("WWW-Authenticate", "Bearer")
			keyError(w, 401, "invalid_api_key", "invalid API key")
		}
		headers := r.Header.Values("Authorization")
		if len(headers) != 1 || len(s.cfg.APIKeys.Pepper) == 0 {
			invalid()
			return
		}
		token, _ := bearerValue(headers[0])
		prefix, secret, ok := apikeys.Parse(token)
		if !ok {
			invalid()
			return
		}
		ctx := r.Context()
		keys := s.store.APIKeys()
		digest := apikeys.Digest(s.cfg.APIKeys.Pepper, secret)
		// The dummy digest has the same size and lookup result shape as a real
		// digest. Fetch the rest of the key only after a successful comparison.
		fallback := apikeys.Digest(s.cfg.APIKeys.Pepper, nil)
		expected, err := keys.DigestByPrefix(ctx, prefix, fallback)
		if !apikeys.Match(expected, digest) || err != nil {
			invalid()
			return
		}
		key, err := keys.ByPrefix(ctx, prefix)
		if err != nil {
			invalid()
			return
		}

		// Downstream handlers have no need for the bearer credential or its header.
		r = r.Clone(ctx)
		r.Header.Del("Authorization")
		_, pattern := mux.Handler(r)
		policy := mux.policies[pattern]
		r.Pattern = ""
		if policy != nil {
			r.Pattern = pattern
		}
		ip := s.clientIP(r)
		user, err := s.store.Users().ByID(ctx, key.UserID)
		if err != nil {
			invalid()
			return
		}
		versioned := isV1(r) || r.URL.Path == "/mcp"
		now := time.Now().UTC()
		auditUser := user
		auditUser.TenantID = key.TenantID
		requestID := newRequestID()
		if isV1(r) {
			requestID = w.Header().Get("X-Request-ID")
		}
		info := &requestAudit{id: requestID, ip: ip, user: &auditUser, tenant: key.TenantID,
			viaMCP: r.URL.Path == "/mcp", apiKey: &repository.AuditAPIKey{ID: key.ID, Prefix: key.Prefix}}
		w.Header().Set("X-Request-ID", info.id)
		ctx = context.WithValue(ctx, requestAuditKey{}, info)
		r = r.WithContext(ctx)
		reject := func(reason string) {
			if s.keyRejectedAudit.Allow(fmt.Sprintf("%d:%s", key.ID, reason), now) {
				metadata, _ := json.Marshal(map[string]string{"reason": reason})
				s.auditKeyRequest(r, "api_key.rejected", "denied", string(metadata))
			}
		}
		if status := key.Status(now); status != "active" {
			reject(status)
			if versioned {
				w.Header().Set("WWW-Authenticate", "Bearer")
				keyError(w, 401, "key_"+status, "API key is "+status)
				return
			}
			invalid()
			return
		}
		tenantRateKey := fmt.Sprintf("user:%d", user.ID)
		resellerKey := key.ResellerID != nil && *key.ResellerID != ""
		admin := key.TenantID == nil && !resellerKey
		if user.Status != "active" || (admin && user.Role != repository.RoleAdmin) ||
			(resellerKey && user.Role != repository.RoleReseller) ||
			(!admin && !resellerKey && (user.Role != repository.RoleClient || user.TenantID == nil || key.TenantID == nil || *user.TenantID != *key.TenantID)) {
			reject("owner_ineligible")
			invalid()
			return
		}
		if !apikeys.AllowsIP(key.IPAllowlist, ip) {
			reject("ip_not_allowed")
			keyError(w, 403, "ip_not_allowed", "client IP is outside the API key allowlist")
			return
		}

		out := &auditResponse{ResponseWriter: w}
		defer func() {
			if recover() != nil {
				slog.Error("API key request handler panicked", "request_id", info.id)
				if out.status == 0 {
					out.WriteHeader(500)
				}
				out.status = 500
			}
			status := out.status
			if status == 0 {
				status = 200
			}
			s.auditKeyRequest(r, "http."+keyAuditMethod(r.Method), auditResult(status), fmt.Sprintf(`{"status":%d}`, status))
		}()

		resellerID, resellerStatus := "", ""
		if resellerKey {
			var resellerErr error
			resellerID, resellerStatus, resellerErr = s.resolveResellerPrincipal(r, user)
			if resellerErr != nil || resellerStatus != "active" || resellerID != *key.ResellerID {
				keyError(out, 403, "reseller_unavailable", "reseller unavailable")
				return
			}
			user.TenantID = nil
			tenantRateKey = "reseller:" + resellerID
		} else if !admin {
			tenantRateKey = fmt.Sprintf("tenant:%d", *key.TenantID)
			tenant, err := s.store.Tenants().ByID(ctx, *key.TenantID)
			if err != nil || repository.TenantDeleting(tenant.Status) || tenant.Status == "pending_payment" || (tenant.Status == "suspended" && !s.allowSuspendedBilling(r, tenant)) {
				keyError(out, 403, "tenant_unavailable", "account unavailable")
				return
			}
		} else {
			user.TenantID = nil
		}

		rate := max(1, min(key.RateLimit, s.cfg.APIKeys.MaxRate))
		allowed, remaining := s.keyLimiter.TakePerMinute(strconv.FormatInt(key.ID, 10), now, rate)
		if versioned {
			out.Header().Set("X-RateLimit-Limit", strconv.Itoa(rate))
			out.Header().Set("X-RateLimit-Remaining", strconv.Itoa(remaining))
			resetSeconds := (60*(rate-remaining) + rate - 1) / rate
			out.Header().Set("X-RateLimit-Reset", strconv.FormatInt(now.Unix()+int64(resetSeconds), 10))
		}
		if !allowed {
			out.Header().Set("Retry-After", strconv.Itoa((60+rate-1)/rate))
			keyError(out, 429, "rate_limited", "API key rate limit exceeded")
			return
		}
		if !s.apiLimiter.Allow(tenantRateKey, now) {
			out.Header().Set("Retry-After", "1")
			keyError(out, 429, "rate_limited", "account rate limit exceeded")
			return
		}
		var scope string
		if policy != nil {
			scope = policy(r)
		}
		// Both key classes can discover their own credential metadata.
		adminDiscovery := admin && scope == keyIdentityScope && r.URL.Path == "/api/v1/account"
		resellerScope := strings.HasPrefix(scope, "reseller:")
		if scope == "" || (!adminDiscovery && scope != mcpIdentityScope && ((resellerKey && !resellerScope && scope != keyIdentityScope) ||
			(!resellerKey && resellerScope) ||
			(!resellerKey && admin != strings.HasPrefix(scope, "admin:")))) {
			keyError(out, 403, "key_not_permitted", "API keys cannot access this operation")
			return
		}
		if scope != keyIdentityScope && scope != adminIdentityScope && scope != mcpIdentityScope && (!slices.Contains(key.Scopes, scope) || !s.keyScopeEntitled(ctx, user, scope)) {
			if isV1(r) {
				code := "scope_forbidden"
				if slices.Contains(key.Scopes, scope) {
					code = "feature_not_enabled"
				}
				writeJSON(out, 403, map[string]string{"code": code, "required_scope": scope})
				return
			}
			keyError(out, 403, "scope_forbidden", "API key lacks the required scope")
			return
		}
		if key.LastUsedAt == nil || !now.Before(key.LastUsedAt.Add(time.Minute)) {
			if err := keys.Touch(ctx, key.ID, ip, now); err != nil {
				slog.Warn("API key usage update failed", "api_key_id", key.ID)
			}
		}
		user.PasswordHash = ""
		ctx = context.WithValue(ctx, principalContextKey{}, Principal{User: user, APIKey: &key, ResellerID: resellerID, ResellerStatus: resellerStatus})
		mux.ServeHTTP(out, r.WithContext(ctx))
	})
}

func keyAuditMethod(method string) string {
	switch method {
	case GET, POST, PATCH, PUT, DELETE, http.MethodHead, http.MethodOptions:
		return method
	default:
		return "OTHER"
	}
}

func (s *Server) auditKeyRequest(r *http.Request, action, result, metadata string) {
	info := r.Context().Value(requestAuditKey{}).(*requestAudit)
	target := r.Pattern
	if target == "" {
		target = "unmatched"
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 3*time.Second)
	defer cancel()
	_ = s.audit(ctx, info.user, action, target, result, metadata)
}

func (s *Server) usableKeyScopes(ctx context.Context, principal Principal) []string {
	scopes := make([]string, 0, len(principal.APIKey.Scopes))
	for _, scope := range principal.APIKey.Scopes {
		if s.keyScopeEntitled(ctx, principal.User, scope) {
			scopes = append(scopes, scope)
		}
	}
	return scopes
}

func (s *Server) keyScopeEntitled(ctx context.Context, user repository.User, scope string) bool {
	if scope == apikeys.BackupsWrite && !s.cfg.BackupsEnabled {
		return false
	}
	_, err := apikeys.NormalizeScopesForRole([]string{scope}, user.Role == repository.RoleAdmin, user.Role == repository.RoleReseller, func(feature string) bool {
		return user.TenantID != nil && s.tenantHasFeature(ctx, *user.TenantID, feature)
	})
	return err == nil
}

func keyOwner(user repository.User) repository.APIKeyOwner {
	if user.Role == repository.RoleAdmin {
		return repository.APIKeyOwner{UserID: user.ID}
	}
	return repository.APIKeyOwner{TenantID: user.TenantID, UserID: user.ID}
}

func (s *Server) allowKeyManagement(w http.ResponseWriter, r *http.Request) (repository.User, bool) {
	p := principalFromContext(r.Context())
	if p.Session.Impersonate || p.User.Status != "active" || (p.User.Role == repository.RoleClient && p.User.TenantID == nil) {
		keyError(w, 403, "key_management_forbidden", "API key management requires a direct active account session")
		return repository.User{}, false
	}
	w.Header().Set("Cache-Control", "no-store")
	return p.User, true
}

type apiKeyView struct {
	repository.APIKey
	Status string `json:"status"`
}

func (s *Server) handleAPIKeys(w http.ResponseWriter, r *http.Request) {
	user, ok := s.allowKeyManagement(w, r)
	if !ok {
		return
	}
	switch {
	case r.Method == GET:
		owner := keyOwner(user)
		owner.Global = r.URL.Path == "/api/admin/api-keys"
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
			"available_scopes": apikeys.AvailableScopes(user.Role == repository.RoleAdmin, func(scope string) bool {
				return s.keyScopeEntitled(r.Context(), user, scope)
			}),
		})
	case r.Method == POST && r.URL.Path == "/api/me/api-keys":
		s.createAPIKey(w, r, user)
	default:
		w.WriteHeader(http.StatusMethodNotAllowed)
	}
}

func (s *Server) createAPIKey(w http.ResponseWriter, r *http.Request, user repository.User) {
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
	ctx := r.Context()
	owner := keyOwner(user)
	scopes, err := apikeys.NormalizeScopes(input.Scopes, user.Role == repository.RoleAdmin, func(feature string) bool {
		return owner.TenantID != nil && s.tenantHasFeature(ctx, *owner.TenantID, feature)
	})
	if err != nil || (slices.Contains(scopes, apikeys.BackupsWrite) && !s.cfg.BackupsEnabled) {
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

	ip := s.clientIP(r)
	if !s.keyStepUpIP.Allow(ip, now) || !s.keyStepUp.Allow(strconv.FormatInt(user.ID, 10), now) {
		w.Header().Set("Retry-After", "60")
		keyError(w, 429, "rate_limited", "wait before trying API key creation again")
		return
	}
	if valid, _ := auth.VerifyPassword(user.PasswordHash, input.CurrentPassword); input.CurrentPassword == "" || !valid {
		_ = s.audit(ctx, &user, "api_key.create", "api_keys", "denied", `{"reason":"step_up_failed"}`)
		keyError(w, 403, "invalid_current_password", "current password is required")
		return
	}
	token, prefix, secret := apikeys.Generate()
	draft := repository.APIKey{
		TenantID: owner.TenantID, UserID: user.ID, Name: input.Name, Prefix: prefix,
		SecretHash: apikeys.Digest(cfg.Pepper, secret), Scopes: scopes, ExpiresAt: expiry, IPAllowlist: cidrs,
		RateLimit: rate, CreatedByIP: ip,
	}
	var key repository.APIKey
	var tenantID int64
	if owner.TenantID != nil {
		tenantID = *owner.TenantID
	}
	sessionToken := principalFromContext(ctx).Session.TokenID
	setAuditTenant(ctx, owner.TenantID)
	err = s.store.WithDatabaseTransaction(ctx, tenantID, func(ctx context.Context) error {
		var err error
		key, err = s.store.APIKeys().Create(ctx, draft, user.PasswordHash, sessionToken, cfg.MaxActive)
		if err != nil {
			return err
		}
		return s.audit(ctx, &user, "api_key.create", fmt.Sprintf("api_key:%d", key.ID), "success",
			fmt.Sprintf(`{"prefix":%q}`, key.Prefix))
	})
	switch {
	case errors.Is(err, repository.ErrAPIKeyLimit):
		keyError(w, 409, "key_limit_reached", "active API key limit reached")
	case errors.Is(err, sql.ErrNoRows):
		keyError(w, 403, "key_management_forbidden", "account credentials or status changed")
	case err != nil:
		keyError(w, 500, "key_creation_failed", "could not create API key")
	default:
		writeJSON(w, 201, map[string]any{"item": apiKeyView{key, "active"}, "secret": token})
	}
}

func (s *Server) handleRevokeAPIKey(w http.ResponseWriter, r *http.Request) {
	if r.Method != DELETE {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	user, ok := s.allowKeyManagement(w, r)
	if !ok {
		return
	}
	id, err := strconv.ParseInt(r.PathValue("key"), 10, 64)
	if err != nil || id < 1 {
		keyError(w, 400, "invalid_key_id", "invalid API key ID")
		return
	}
	owner := keyOwner(user)
	owner.Global = strings.HasPrefix(r.URL.Path, "/api/admin/")
	s.revokeAPIKeys(w, r, user, owner, id)
}

func (s *Server) handleRevokeAllAPIKeys(w http.ResponseWriter, r *http.Request) {
	if r.Method != POST {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	user, ok := s.allowKeyManagement(w, r)
	if !ok {
		return
	}
	owner := keyOwner(user)
	if raw := r.PathValue("tenant"); raw != "" {
		tenantID, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || tenantID < 1 {
			keyError(w, 400, "invalid_tenant_id", "invalid tenant ID")
			return
		}
		owner.TenantID = &tenantID
	}
	s.revokeAPIKeys(w, r, user, owner, 0)
}

func (s *Server) revokeAPIKeys(w http.ResponseWriter, r *http.Request, user repository.User, owner repository.APIKeyOwner, id int64) {
	ctx := r.Context()
	count, err := s.store.APIKeys().Revoke(ctx, owner, id, user.ID)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			keyError(w, 404, "tenant_not_found", "tenant not found")
			return
		}
		keyError(w, 500, "key_revocation_failed", "could not revoke API keys")
		return
	}
	setAuditTenant(ctx, owner.TenantID)
	action, target := "api_key.revoke", fmt.Sprintf("api_key:%d", id)
	if id == 0 {
		action, target = "api_key.revoke_all", "api_keys"
	}
	_ = s.audit(ctx, &user, action, target, "success", fmt.Sprintf(`{"revoked":%d}`, count))
	w.WriteHeader(http.StatusNoContent)
}
