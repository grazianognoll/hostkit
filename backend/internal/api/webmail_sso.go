package api

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/emanuele/hostkit/backend/internal/mailconfig"
	"github.com/emanuele/hostkit/backend/internal/storage/repository"
)

const webmailSSOTokenTTL = 60 * time.Second

type webmailLaunchResponse struct {
	SSO       bool   `json:"sso"`
	Method    string `json:"method"`
	Action    string `json:"action"`
	Token     string `json:"token,omitempty"`
	ExpiresAt string `json:"expires_at,omitempty"`
	Mailbox   string `json:"mailbox"`
	Hint      string `json:"hint,omitempty"`
}

func (s *Server) handleMeWebmailLaunch(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	tenantID, ok := s.requireMailcowFeature(w, r)
	if !ok {
		return
	}
	mailboxID, err := webmailMailboxID(r, s.cfg.MaxBodyBytes)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	launch, failure := s.issueWebmailLaunch(r, *tenantID, mailboxID)
	if failure != nil {
		writeJSON(w, failure.code, map[string]string{"error": failure.message})
		return
	}
	user := principalFromContext(r.Context()).User
	_ = s.audit(r.Context(), &user, "me.mailcow.webmail.launch", fmt.Sprintf("mailcow_mailbox:%d", mailboxID), "success",
		fmt.Sprintf(`{"sso":%t}`, launch.SSO))
	writeJSON(w, http.StatusOK, launch)
}

func (s *Server) handleWebmailSSORedeem(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	if !mailconfig.SSOConfigured() || mailconfig.Backend() != "docker-mailserver" {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "webmail SSO is not configured"})
		return
	}
	if !webmailRedeemAuthorized(r) {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
		return
	}
	var req struct {
		Token string `json:"token"`
	}
	if err := decodeJSON(r, s.cfg.MaxBodyBytes, &req); err != nil || strings.TrimSpace(req.Token) == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "token is required"})
		return
	}
	if !validWebmailSSOToken(req.Token) {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "invalid or expired token"})
		return
	}
	now := time.Now().UTC()
	_, _ = s.store.WebmailSSO().DeleteExpired(r.Context(), now)
	consumed, err := s.store.WebmailSSO().Consume(r.Context(), repository.TokenDigest(req.Token), now)
	if err != nil {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "invalid or expired token"})
		return
	}
	mailbox, domain, failure := s.ownedActiveMailbox(r, consumed.TenantID, consumed.MailboxID)
	if failure != nil {
		writeJSON(w, failure.code, map[string]string{"error": failure.message})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{
		"mailbox": mailbox.LocalPart + "@" + domain.DomainName,
	})
}

func (s *Server) issueWebmailLaunch(r *http.Request, tenantID, mailboxID int64) (webmailLaunchResponse, *mailRequestError) {
	mailbox, domain, failure := s.ownedActiveMailbox(r, tenantID, mailboxID)
	if failure != nil {
		return webmailLaunchResponse{}, failure
	}
	address := mailbox.LocalPart + "@" + domain.DomainName
	webmail, err := mailconfig.Webmail()
	if err != nil || webmail == "" {
		return webmailLaunchResponse{}, &mailRequestError{http.StatusConflict, "webmail is not configured"}
	}
	if mailconfig.Backend() != "docker-mailserver" || !mailconfig.SSOConfigured() {
		hint := "Sign in with this mailbox address and its password."
		if mailconfig.Backend() == "mailcow" {
			hint = "Mailcow does not provide a mailbox SSO API. Sign in to SOGo with this mailbox address and its password."
		} else {
			hint = "Roundcube SSO is not configured. Sign in with this mailbox address and its password."
		}
		return webmailLaunchResponse{
			SSO: false, Method: http.MethodGet, Action: mailconfig.PrefillLoginURL(address),
			Mailbox: address, Hint: hint,
		}, nil
	}
	token, err := newWebmailSSOToken()
	if err != nil {
		return webmailLaunchResponse{}, &mailRequestError{http.StatusInternalServerError, "could not create webmail session"}
	}
	expires := time.Now().UTC().Add(webmailSSOTokenTTL)
	user := principalFromContext(r.Context()).User
	_, _ = s.store.WebmailSSO().DeleteExpired(r.Context(), time.Now().UTC())
	if err := s.store.WebmailSSO().Create(r.Context(), repository.TokenDigest(token), repository.WebmailSSOToken{
		TenantID: tenantID, MailboxID: mailbox.ID, UserID: user.ID, ExpiresAt: expires,
	}); err != nil {
		return webmailLaunchResponse{}, &mailRequestError{http.StatusInternalServerError, "could not create webmail session"}
	}
	return webmailLaunchResponse{
		SSO: true, Method: http.MethodPost, Action: mailconfig.RoundcubeSSOURL(), Token: token,
		ExpiresAt: expires.Format(time.RFC3339), Mailbox: address,
	}, nil
}

func (s *Server) ownedActiveMailbox(r *http.Request, tenantID, mailboxID int64) (repository.MailcowMailbox, repository.MailcowDomain, *mailRequestError) {
	mailbox, err := s.store.MailcowMailboxes().ByID(r.Context(), mailboxID)
	if err != nil || mailbox.TenantID != tenantID {
		return mailbox, repository.MailcowDomain{}, &mailRequestError{http.StatusNotFound, "mailbox not found"}
	}
	if !mailbox.Active {
		return mailbox, repository.MailcowDomain{}, &mailRequestError{http.StatusConflict, "mailbox is inactive"}
	}
	domain, err := s.store.MailcowDomains().ByID(r.Context(), mailbox.MailcowDomainID)
	if err != nil || domain.TenantID != tenantID || !domain.MailcowActive {
		return mailbox, domain, &mailRequestError{http.StatusNotFound, "active mail domain not found"}
	}
	if err := s.requireMailOwnership(r.Context(), domain, false); err != nil {
		var failure mailRequestError
		if errors.As(err, &failure) {
			return mailbox, domain, &failure
		}
		return mailbox, domain, &mailRequestError{http.StatusInternalServerError, "cannot check domain ownership"}
	}
	return mailbox, domain, nil
}

func webmailMailboxID(r *http.Request, maxBody int64) (int64, error) {
	if id, err := mailQueryID(r, "mailbox_id"); err == nil {
		return id, nil
	}
	var req struct {
		MailboxID int64 `json:"mailbox_id"`
	}
	if err := decodeJSON(r, maxBody, &req); err != nil || req.MailboxID <= 0 {
		return 0, fmt.Errorf("mailbox_id is required")
	}
	return req.MailboxID, nil
}

func newWebmailSSOToken() (string, error) {
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}
	mac := hmac.New(sha256.New, []byte(mailconfig.SSOSecret()))
	_, _ = mac.Write(raw)
	return base64.RawURLEncoding.EncodeToString(raw) + "." + base64.RawURLEncoding.EncodeToString(mac.Sum(nil)), nil
}

func validWebmailSSOToken(token string) bool {
	payload, signature, ok := strings.Cut(token, ".")
	if !ok || payload == "" || signature == "" || strings.Contains(signature, ".") {
		return false
	}
	raw, err := base64.RawURLEncoding.DecodeString(payload)
	if err != nil || len(raw) != 32 {
		return false
	}
	got, err := base64.RawURLEncoding.DecodeString(signature)
	if err != nil {
		return false
	}
	mac := hmac.New(sha256.New, []byte(mailconfig.SSOSecret()))
	_, _ = mac.Write(raw)
	return hmac.Equal(got, mac.Sum(nil))
}

func webmailRedeemAuthorized(r *http.Request) bool {
	token := strings.TrimSpace(r.Header.Get("X-HostKit-Webmail-SSO"))
	if token == "" {
		return false
	}
	secret := mailconfig.SSOSecret()
	if secret == "" || token == "" {
		return false
	}
	tokenSum := sha256.Sum256([]byte(token))
	secretSum := sha256.Sum256([]byte(secret))
	return subtle.ConstantTimeCompare(tokenSum[:], secretSum[:]) == 1
}
