package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strings"

	"github.com/emanuele/hostkit/backend/internal/mailconfig"
	"github.com/emanuele/hostkit/backend/internal/storage/repository"
)

var mailLocalPart = regexp.MustCompile(`^[a-z0-9_+%-]+(?:\.[a-z0-9_+%-]+)*$`)

type mailRequestError struct {
	code    int
	message string
}

func (e mailRequestError) Error() string { return e.message }

func (s *Server) handleMeMailcowMailboxes(w http.ResponseWriter, r *http.Request) {
	id, ok := s.requireMailcowFeature(w, r)
	if !ok {
		return
	}
	tenantID := *id
	user := principalFromContext(r.Context()).User
	if r.Method == http.MethodGet {
		items, err := s.store.MailcowMailboxes().ListByTenantID(r.Context(), tenantID)
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "list mailboxes failed"})
			return
		}
		resets, err := s.store.Drift().CredentialResets(r.Context(), tenantID, "mail")
		domains, domainErr := s.store.MailcowDomains().ListByTenantID(r.Context(), tenantID)
		if err != nil || domainErr != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "load mailbox credential status failed"})
			return
		}
		names := make(map[int64]string, len(domains))
		for _, domain := range domains {
			names[domain.ID] = domain.DomainName
		}
		for i := range items {
			items[i].CredentialsResetRequired = items[i].CredentialsResetRequired || resets["mailbox:"+items[i].LocalPart+"@"+names[items[i].MailcowDomainID]]
		}
		writeJSON(w, http.StatusOK, map[string]any{"mailboxes": items})
		return
	}
	var req struct {
		ID          int64  `json:"mailbox_id"`
		DomainID    int64  `json:"mailcow_domain_id"`
		LocalPart   string `json:"local_part"`
		DisplayName string `json:"display_name"`
		Password    string `json:"password"`
		QuotaMB     *int   `json:"quota_mb"`
		Active      *bool  `json:"active"`
	}
	switch r.Method {
	case http.MethodPost, http.MethodPatch:
		if err := decodeJSON(r, s.cfg.MaxBodyBytes, &req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
	case http.MethodDelete:
		id, err := mailQueryID(r, "mailbox_id")
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		req.ID = id
	default:
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	req.LocalPart = strings.ToLower(strings.TrimSpace(req.LocalPart))
	req.DisplayName = strings.TrimSpace(req.DisplayName)
	if r.Method == http.MethodPost &&
		(req.DomainID <= 0 || !mailLocalPart.MatchString(req.LocalPart) || len(req.LocalPart) > 64 || len(req.Password) < 8) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "valid domain ID, mailbox name and password of at least 8 characters are required"})
		return
	}
	if r.Method == http.MethodPatch && req.Password != "" && (len(req.Password) < 8 || len(req.Password) > 1024 || strings.ContainsRune(req.Password, 0)) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid mailbox password"})
		return
	}
	if (r.Method == http.MethodPost || (r.Method == http.MethodPatch && req.Password != "")) && mailconfig.Backend() == "docker-mailserver" &&
		(len(req.Password) > 72 || strings.ContainsRune(req.Password, 0) || strings.HasPrefix(req.LocalPart, "-")) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "DMS requires a password of at most 72 bytes without NUL and a mailbox name that does not start with a hyphen"})
		return
	}
	boxes := s.store.MailcowMailboxes()
	var item repository.MailcowMailbox
	var job repository.Job
	var auditAction string
	err := s.store.WithDatabaseTransaction(r.Context(), tenantID, func(ctx context.Context) error {
		var err error
		domainID := req.DomainID
		if r.Method != http.MethodPost {
			item, err = boxes.ByID(ctx, req.ID)
			if err != nil || item.TenantID != tenantID {
				return mailRequestError{http.StatusNotFound, "mailbox not found"}
			}
			domainID = item.MailcowDomainID
		}
		domain, err := s.store.MailcowDomains().ByID(ctx, domainID)
		if err != nil || domain.TenantID != tenantID {
			return mailRequestError{http.StatusNotFound, "mail domain not found"}
		}
		if !domain.MailcowActive {
			return mailRequestError{http.StatusConflict, "mail domain provisioning is pending"}
		}
		if err := s.requireMailOwnership(ctx, domain, false); err != nil {
			return err
		}
		var limits planLimits
		if r.Method != http.MethodDelete {
			limits, err = s.loadPlanLimits(ctx, tenantID)
			if err != nil {
				return err
			}
		}
		if r.Method == http.MethodPost {
			count, err := boxes.CountByTenantID(ctx, tenantID)
			if err != nil {
				return err
			}
			if count >= limits["max_mailboxes"] {
				return withQuota(http.StatusConflict, "tenant mailbox count limit reached", limits["max_mailboxes"], count)
			}
			existing, err := boxes.ListByDomainID(ctx, domain.ID)
			if err != nil {
				return err
			}
			if limit := min(domain.MaxMailboxes, limits.Get("mailcow_mailboxes")); len(existing) >= limit {
				return withQuota(http.StatusConflict, "mailbox count limit reached", int64(limit), int64(len(existing)))
			}
			for _, box := range existing {
				if box.LocalPart == req.LocalPart {
					return mailRequestError{http.StatusConflict, "mailbox already exists"}
				}
			}
			item = repository.MailcowMailbox{TenantID: tenantID, MailcowDomainID: domain.ID, LocalPart: req.LocalPart, Active: true}
		}
		if r.Method != http.MethodDelete {
			requested := item.QuotaMB
			if req.QuotaMB != nil {
				requested = *req.QuotaMB
			}
			item.QuotaMB, err = s.mailboxQuota(ctx, domain, item.ID, requested, limits)
			if err != nil {
				return err
			}
			if item.QuotaMB <= 0 {
				return mailRequestError{http.StatusConflict, "mailbox quota unavailable"}
			}
			if req.DisplayName != "" {
				item.DisplayName = req.DisplayName
			}
		}
		if isV1DryRun(ctx) {
			return nil
		}
		address := item.LocalPart + "@" + domain.DomainName
		if r.Method == http.MethodPatch && req.Password != "" {
			resets, err := s.store.Drift().CredentialResets(ctx, tenantID, "mail")
			if err != nil {
				return err
			}
			if !item.CredentialsResetRequired && !resets["mailbox:"+address] {
				return mailRequestError{http.StatusConflict, "mailbox does not require a password reset"}
			}
		}
		input := map[string]any{"domain": domain.DomainName, "domain_id": domain.ID}
		var action string
		switch r.Method {
		case http.MethodPost:
			item, err = boxes.Create(ctx, item)
			input["local_part"], input["password"] = req.LocalPart, req.Password
			action, auditAction = "mailcow_add_mailbox", "create"
		case http.MethodPatch:
			if req.Active != nil {
				item.Active = *req.Active
			}
			item, err = boxes.Update(ctx, item)
			input["mailbox"] = address
			action, auditAction = "mailcow_edit_mailbox", "update"
			if req.Password != "" {
				input["password"] = req.Password
				auditAction = "reset_password"
			}
		case http.MethodDelete:
			input["mailbox"] = address
			action, auditAction = "mailcow_delete_mailbox", "delete"
		}
		if err != nil {
			return err
		}
		input["mailbox_id"] = item.ID
		if r.Method != http.MethodDelete {
			input["name"], input["active"], input["quota_mb"] = item.DisplayName, item.Active, item.QuotaMB
		}
		job, err = s.enqueueAgentActionJob(ctx, user, action, &tenantID, input)
		return err
	})
	if err != nil {
		if writeV1QuotaViolation(w, err) {
			return
		}
		var failure mailRequestError
		if !errors.As(err, &failure) {
			failure = mailRequestError{http.StatusInternalServerError, "could not queue mailbox action"}
		}
		writeJSON(w, failure.code, map[string]string{"error": failure.message})
		return
	}
	if isV1DryRun(r.Context()) {
		writeJSON(w, 200, map[string]any{"mailbox": item})
		return
	}
	_ = s.audit(r.Context(), &user, "me.mailcow.mailbox."+auditAction, fmt.Sprintf("mailcow_mailbox:%d", item.ID), "success", fmt.Sprintf(`{"job_id":%d}`, job.ID))
	writeJSON(w, http.StatusAccepted, map[string]any{"mailbox": item, "job_id": job.ID})
}
