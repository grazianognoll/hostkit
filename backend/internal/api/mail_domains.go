package api

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"

	"github.com/emanuele/hostkit/backend/internal/storage/repository"
)

func clampMailLimit(requested, limit int) int {
	if requested <= 0 {
		return limit
	}
	return min(requested, limit)
}

func (s *Server) createMailDomain(w http.ResponseWriter, r *http.Request, tenantID int64, user repository.User, override bool) {
	var req struct {
		DomainName   string `json:"domain_name"`
		MaxMailboxes int    `json:"max_mailboxes"`
		MaxAliases   int    `json:"max_aliases"`
		QuotaMB      int    `json:"quota_mb"`
		DNSProvider  string `json:"dns_provider"`
		DNSToken     string `json:"dns_token"`
	}
	if err := decodeJSON(r, s.cfg.MaxBodyBytes, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	hostname, err := normalizeHostname(req.DomainName)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	if req.DNSProvider == "" {
		req.DNSProvider = "manual"
	}

	item := repository.MailcowDomain{
		TenantID: tenantID, DomainName: hostname,
		DNSProvider: req.DNSProvider, OwnershipOverride: override,
	}
	if err := s.setMailDNSSettings(&item, req.DNSProvider, req.DNSToken); err != nil {
		writeJSON(w, err.code, map[string]string{"error": err.message})
		return
	}
	repo := s.store.MailcowDomains()
	if err := s.requireMailOwnership(r.Context(), item, true); writeQuotaError(w, err, "cannot check domain ownership") {
		return
	}

	setAuditTenant(r.Context(), &tenantID)
	var job repository.Job
	conflict := errors.New("mail domain already reserved")
	err = s.store.WithDatabaseTransaction(r.Context(), tenantID, func(ctx context.Context) error {
		existing, err := repo.ByDomainName(ctx, hostname)
		switch {
		case err == nil:
			if existing.TenantID != tenantID || existing.MailcowActive || existing.OwnershipOverride != override {
				return conflict
			}
			// Allow a pending provision to be retried with its original settings.
			item = existing
		case errors.Is(err, sql.ErrNoRows):
			limits, loadErr := s.loadPlanLimits(ctx, tenantID)
			if loadErr != nil {
				return loadErr
			}
			item.MaxMailboxes = clampMailLimit(req.MaxMailboxes, limits.Get("mailcow_mailboxes"))
			item.MaxAliases = clampMailLimit(req.MaxAliases, limits.Get("mailcow_aliases"))
			item.QuotaMB = clampMailLimit(req.QuotaMB, limits.Get("mailcow_quota_mb"))
			if item.MaxMailboxes <= 0 || item.MaxAliases < 0 || item.QuotaMB <= 0 || limits.Get("mailcow_mailbox_quota_mb") <= 0 {
				return mailRequestError{http.StatusForbidden, "mail disabled by tenant limits"}
			}
			item, err = repo.Create(ctx, item)
			if err != nil {
				return err
			}
		default:
			return err
		}
		job, err = s.enqueueAgentActionJob(ctx, user, "mailcow_add_domain", &tenantID, map[string]any{
			"domain": item.DomainName, "domain_id": item.ID,
		})
		if err != nil {
			return err
		}
		rules, err := s.store.EmailForwardRules().ListByTenantID(ctx, tenantID)
		if err != nil {
			return err
		}
		for _, rule := range rules {
			_, host, _ := strings.Cut(rule.Source, "@")
			if !strings.EqualFold(host, item.DomainName) {
				continue
			}
			_, err = s.enqueueAgentActionJob(ctx, user, "mailcow_sync_aliases", &tenantID, map[string]any{
				"domain": item.DomainName, "domain_id": item.ID,
			})
			return err
		}
		return nil
	})
	if errors.Is(err, conflict) {
		writeJSON(w, http.StatusConflict, map[string]string{"error": conflict.Error()})
		return
	}
	if writeQuotaError(w, err, "could not queue mail domain") {
		return
	}
	action := "me.mailcow.domain.create"
	if override {
		action = "admin.mailcow.domain.override"
	}
	_ = s.audit(r.Context(), &user, action, fmt.Sprintf("mailcow_domain:%d", item.ID), "success", fmt.Sprintf(`{"job_id":%d}`, job.ID))
	writeJSON(w, http.StatusAccepted, map[string]any{"domain": withWebmail(item), "job_id": job.ID})
}

func (s *Server) handleAdminMailDomainOverride(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	id, err := mailQueryID(r, "tenant_id")
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "tenant_id is required"})
		return
	}
	tenant, err := s.store.Tenants().ByID(r.Context(), id)
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "tenant not found"})
		return
	}
	s.createMailDomain(w, r, tenant.ID, principalFromContext(r.Context()).User, true)
}

func mailTokenAAD(domain repository.MailcowDomain) []byte {
	return []byte(fmt.Sprintf("mail-dns-token:%d:%s", domain.TenantID, domain.DomainName))
}

func (s *Server) mailboxQuota(ctx context.Context, domain repository.MailcowDomain, excludeID int64, requested int, limits planLimits) (int, error) {
	boxes, err := s.store.MailcowMailboxes().ListByDomainID(ctx, domain.ID)
	if err != nil {
		return 0, err
	}
	limit := min(domain.QuotaMB, limits.Get("mailcow_quota_mb"))
	remaining := limit
	if remaining <= 0 {
		return 0, withQuota(http.StatusConflict, "mailbox quota unavailable", int64(limit), 0)
	}
	quotas := repository.PlanMailboxQuotas(boxes, remaining, limits.Get("mailcow_mailbox_quota_mb"))
	for id, quota := range quotas {
		if id == excludeID {
			continue
		}
		remaining -= quota
		if remaining <= 0 {
			return 0, withQuota(http.StatusConflict, "mailbox quota unavailable", int64(limit), int64(limit-remaining))
		}
	}
	return clampMailLimit(requested, min(remaining, limits.Get("mailcow_mailbox_quota_mb"))), nil
}

func (s *Server) setMailDNSSettings(domain *repository.MailcowDomain, provider, token string) *mailRequestError {
	if (provider != "manual" && provider != "cloudflare") || (provider == "manual" && token != "") ||
		len(token) > 512 || strings.ContainsAny(token, " \t\r\n") ||
		(provider == "cloudflare" && token == "" && os.Getenv("HOSTKIT_CLOUDFLARE_TOKEN") == "") {
		return &mailRequestError{http.StatusBadRequest, "choose manual DNS or Cloudflare with an API token"}
	}
	domain.DNSProvider = provider
	domain.DNSToken = ""
	if token != "" {
		var err error
		domain.DNSToken, err = s.cfg.JobSecrets.Seal([]byte(token), mailTokenAAD(*domain))
		if err != nil {
			return &mailRequestError{http.StatusInternalServerError, "cannot encrypt DNS token"}
		}
	}
	return nil
}

func (s *Server) updateMailDNSSettings(w http.ResponseWriter, r *http.Request, tenantID int64, user repository.User) {
	id, err := mailQueryID(r, "domain_id")
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	repo := s.store.MailcowDomains()
	item, err := repo.ByID(r.Context(), id)
	if err != nil || item.TenantID != tenantID {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "mail domain not found"})
		return
	}
	if err := s.requireMailOwnership(r.Context(), item, false); writeQuotaError(w, err, "cannot check domain ownership") {
		return
	}
	var req struct {
		Provider string `json:"dns_provider"`
		Token    string `json:"dns_token"`
	}
	if err := decodeJSON(r, s.cfg.MaxBodyBytes, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	if err := s.setMailDNSSettings(&item, req.Provider, req.Token); err != nil {
		writeJSON(w, err.code, map[string]string{"error": err.message})
		return
	}
	if err := repo.SetDNSSettings(r.Context(), item.ID, tenantID, item.DNSProvider, item.DNSToken); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "could not update DNS settings"})
		return
	}
	_ = s.audit(r.Context(), &user, "me.mailcow.dns.settings", fmt.Sprintf("mailcow_domain:%d", item.ID), "success", "{}")
	writeJSON(w, http.StatusOK, map[string]any{"domain": withWebmail(item)})
}

// requireMailOwnership checks persisted DNS ownership. Sensitive additions
// require a successful check within the last 24 hours and no recorded miss.
func (s *Server) requireMailOwnership(ctx context.Context, domain repository.MailcowDomain, fresh bool) error {
	verified, err := s.store.MailcowDomains().VerifiedOwnership(ctx, domain.TenantID, domain.DomainName, fresh)
	if err != nil {
		return err
	}
	if !verified {
		message := "mail domain ownership is no longer verified"
		if fresh {
			message = "verify this hostname in Sites & Domains within the last 24 hours"
		}
		return mailRequestError{http.StatusForbidden, message}
	}
	return nil
}

func (s *Server) checkForwardingSourceOwnership(ctx context.Context, tenantID int64, source string) error {
	_, hostname, _ := strings.Cut(source, "@")
	domain, err := s.store.MailcowDomains().ByDomainName(ctx, hostname)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if domain.TenantID != tenantID {
		return mailRequestError{http.StatusForbidden, "mail domain does not belong to tenant"}
	}
	return s.requireMailOwnership(ctx, domain, false)
}

func (s *Server) handleAdminMailDomainForceDelete(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodDelete {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	id, err := mailQueryID(r, "domain_id")
	if err != nil || r.URL.Query().Get("force") != "true" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "domain_id and force=true are required"})
		return
	}
	domain, err := s.store.MailcowDomains().ByID(r.Context(), id)
	if err != nil || !domain.MailcowActive {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "active mail domain not found"})
		return
	}
	user := principalFromContext(r.Context()).User
	setAuditTenant(r.Context(), &domain.TenantID)
	job, err := s.enqueueAgentActionJob(r.Context(), user, "mailcow_delete_domain", &domain.TenantID,
		map[string]any{"domain": domain.DomainName, "domain_id": domain.ID, "force": true})
	if writeQuotaError(w, err, "could not queue forced mail domain deletion") {
		return
	}
	_ = s.audit(r.Context(), &user, "admin.mailcow.domain.force_delete", fmt.Sprintf("mailcow_domain:%d", id), "success", fmt.Sprintf(`{"job_id":%d}`, job.ID))
	writeJSON(w, http.StatusAccepted, map[string]int64{"deleted_domain_id": id, "job_id": job.ID})
}
