package api

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"strings"

	"github.com/emanuele/hostkit/backend/internal/storage/repository"
)

type quotaViolation struct {
	mailRequestError
	limit, current int64
}

func (e quotaViolation) Unwrap() error { return e.mailRequestError }

func withQuota(status int, message string, limit, current int64) error {
	return quotaViolation{mailRequestError{status, message}, limit, current}
}

func writeV1QuotaViolation(w http.ResponseWriter, err error) bool {
	var quota quotaViolation
	if _, isV1 := w.(*v1Response); !isV1 || !errors.As(err, &quota) {
		return false
	}
	writeJSON(w, quota.code, map[string]any{"code": "quota_exceeded", "limit": quota.limit, "current": quota.current})
	return true
}

func writeQuotaError(w http.ResponseWriter, err error, fallback string) bool {
	if err == nil {
		return false
	}
	if writeV1QuotaViolation(w, err) {
		return true
	}
	var requestError mailRequestError
	if errors.As(err, &requestError) {
		writeJSON(w, requestError.code, map[string]string{"error": requestError.message})
	} else {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": fallback})
	}
	return true
}

type planLimits = repository.Limits

func (s *Server) loadPlanLimits(ctx context.Context, tenantID int64) (planLimits, error) {
	return repository.EffectiveLimits(ctx, s.store, tenantID)
}

// checkAliasLimit counts the aliases that would exist in the source domain
// after this write. Disabled aliases still occupy a Mailcow alias slot.
func (s *Server) checkAliasLimit(ctx context.Context, candidate repository.EmailForwardRule) error {
	_, hostname, _ := strings.Cut(candidate.Source, "@")
	if hostname == "" {
		return nil
	}
	limits, err := s.loadPlanLimits(ctx, candidate.TenantID)
	if err != nil {
		return err
	}
	limit := limits.Get("mailcow_aliases")
	domain, err := s.store.MailcowDomains().ByDomainName(ctx, hostname)
	switch {
	case err == nil:
		if domain.TenantID != candidate.TenantID {
			return mailRequestError{http.StatusForbidden, "mail domain does not belong to tenant"}
		}
		if err := s.requireMailOwnership(ctx, domain, false); err != nil {
			return err
		}
		limit = min(limit, domain.MaxAliases)
	case err != nil && !errors.Is(err, sql.ErrNoRows):
		return err
	}
	rules, err := s.store.EmailForwardRules().ListByTenantID(ctx, candidate.TenantID)
	if err != nil {
		return err
	}
	sources := map[string]struct{}{strings.ToLower(candidate.Source): {}}
	for _, rule := range rules {
		source := strings.ToLower(strings.TrimSpace(rule.Source))
		_, host, _ := strings.Cut(source, "@")
		if rule.ID != candidate.ID && host == hostname {
			sources[source] = struct{}{}
		}
	}
	if len(sources) > limit {
		return withQuota(http.StatusForbidden, "mail alias limit reached", int64(limit), int64(len(sources)-1))
	}
	return nil
}
